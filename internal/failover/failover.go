package failover

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/asdl/agent/internal/arch"
	"github.com/asdl/agent/pkg/models"
)

const (
	sshKey      = "/etc/asdl/asdl_transfer"
	sshTimeout  = "10"
	buildTmpDir = "/tmp/asdl-builds"
)

// live, if not nil, also receives the job's output as it is produced.
func Execute(ctx context.Context, job *models.Job, live io.Writer) *models.JobResult {
	if live == nil {
		live = io.Discard
	}
	var logBuf bytes.Buffer
	started := time.Now()

	header := fmt.Sprintf("=== %s started at %s ===\n\n", job.Type, started.Format(time.RFC3339))
	logBuf.WriteString(header)
	io.WriteString(live, header)

	write := func(format string, args ...any) {
		msg := fmt.Sprintf(format+"\n", args...)
		logBuf.WriteString(msg)
		io.WriteString(live, msg)
		log.Print(msg)
	}

	var found arch.Outcome // what the pull learned about the image's architecture
	errorCode := ""
	exit := func(code int) *models.JobResult {
		status := "completed"
		if code != 0 {
			status = "failed"
		}
		return &models.JobResult{
			JobID:          job.ID,
			Status:         status,
			Logs:           logBuf.String(),
			ExitCode:       code,
			Duration:       time.Since(started).Milliseconds(),
			ErrorCode:      errorCode,
			ImageArch:      found.ImageArch,
			ImagePlatforms: found.ImagePlatforms,
		}
	}

	p := job.Payload
	if p == nil {
		write("❌ No payload found on job")
		return exit(1)
	}

	imageName := models.ImageRef(p.Image)

	write("📦 Project: %s", p.ContainerName)
	write("🏷️  Image: %s", imageName)
	write("📡 Type: %s", job.Type)
	write("🖥️  Source node: %s", p.SourceNodeIP)
	write("")

	// Remove existing container
	runCmd(ctx, &logBuf, "docker", "rm", "-f", p.ContainerName)

	// Check local image timestamp
	imageReady := checkLocalImage(ctx, imageName, p.LastDeployed, &logBuf, write)

	if !imageReady {
		// Method 0: pull from the registry the image came from
		write("📥 Pulling %s...", imageName)
		dk := arch.CLI{}
		found = arch.Pull(ctx, dk, arch.DefaultEmulation(dk), arch.Native(), []string{imageName}, p.AllowEmulation, io.MultiWriter(&logBuf, live))
		switch {
		case found.ErrorCode != "":
			errorCode = found.ErrorCode
			write("❌ %s", found.Error)
			return exit(1)
		case found.PullErr != nil:
			write("⚠️  docker pull failed: %v", found.PullErr)
		default:
			write("✅ Image pulled")
			imageReady = true
		}
	}

	if !imageReady {
		// Method 1: SSH transfer
		write("📥 Attempting SSH image transfer from %s...", p.SourceNodeIP)
		if transferred := sshTransfer(ctx, p.SourceNodeIP, imageName, &logBuf, write); transferred {
			imageReady = true
		} else {
			// Method 2: GitHub fallback
			write("⚠️  SSH transfer failed, building from GitHub...")
			if err := buildFromGitHub(ctx, live, imageName, p.Repository, &logBuf, write); err != nil {
				write("❌ GitHub build failed: %v", err)
				return exit(1)
			}
			imageReady = true
		}
	}

	if !imageReady {
		write("❌ No image source available")
		return exit(1)
	}

	// The image must run on this node: check before the container exists, so a wrong one never crash-loops.
	if found.ImageArch == "" {
		dk := arch.CLI{}
		found.ImageArch = arch.ImageArch(ctx, dk, imageName)
		if found.ImagePlatforms == nil {
			found.ImagePlatforms = arch.ImagePlatforms(ctx, dk, imageName)
		}
	}
	platform := ""
	switch arch.Decide(arch.Native(), found.ImageArch, p.AllowEmulation) {
	case arch.Refuse:
		errorCode = arch.ErrorCodeMismatch
		write("❌ %s", arch.MismatchMessage(found.ImageArch, arch.Native()))
		runCmd(ctx, &logBuf, "docker", "rm", "-f", p.ContainerName)
		return exit(1)
	case arch.Emulate:
		dk := arch.CLI{}
		if err := arch.DefaultEmulation(dk).Ensure(ctx, found.ImageArch); err != nil {
			errorCode = arch.ErrorCodeMismatch
			write("❌ %v", err)
			return exit(1)
		}
		platform = "linux/" + found.ImageArch
		write("⚠️  %s is linux/%s and this node is %s: it runs emulated (slow)", imageName, found.ImageArch, arch.Native())
	}

	// Build docker run args
	args := []string{"run", "-d", "--name", p.ContainerName, "--restart", "unless-stopped"}
	for _, port := range p.Ports {
		args = append(args, "-p", port)
	}
	for _, vol := range p.Volumes {
		args = append(args, "-v", vol)
	}
	for _, env := range p.EnvVars {
		args = append(args, "-e", fmt.Sprintf("%s=%s", env.Key, env.Value))
	}
	if platform != "" {
		args = append(args, "--platform", platform)
	}
	args = append(args, imageName)

	write("🚀 Starting container %s...", p.ContainerName)
	if out, err := runCmdOutput(ctx, "docker", args...); err != nil {
		write("❌ Failed to start container: %v\n%s", err, out)
		return exit(1)
	}

	// Wait and verify
	time.Sleep(5 * time.Second)
	for i := 0; i < 6; i++ {
		out, _ := runCmdOutput(ctx, "docker", "ps", "--filter", "name="+p.ContainerName, "--format", "{{.Status}}")
		if strings.Contains(out, "Up") {
			write("✅ Container is running")
			logs, _ := runCmdOutput(ctx, "docker", "logs", p.ContainerName, "--tail", "20")
			write("\n📋 Container logs:\n%s", logs)
			return exit(0)
		}
		if i < 5 {
			write("⏳ Waiting for container... (%d/6)", i+1)
			time.Sleep(5 * time.Second)
		}
	}

	logs, _ := runCmdOutput(ctx, "docker", "logs", p.ContainerName, "--tail", "50")
	write("❌ Container failed to start\n%s", logs)
	return exit(1)
}

func checkLocalImage(ctx context.Context, imageName string, lastDeployed time.Time, buf *bytes.Buffer, write func(string, ...any)) bool {
	out, err := runCmdOutput(ctx, "docker", "image", "inspect", imageName, "--format", "{{.Created}}")
	if err != nil || strings.TrimSpace(out) == "" {
		write("📦 No local image found")
		return false
	}

	localTS, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(out))
	if err != nil {
		write("⚠️  Could not parse local image timestamp: %v", err)
		return false
	}

	if !localTS.Before(lastDeployed) {
		write("✅ Local image is up to date (built: %s)", localTS.Format(time.RFC3339))
		return true
	}

	write("⚠️  Local image is outdated (built: %s, expected >= %s)", localTS.Format(time.RFC3339), lastDeployed.Format(time.RFC3339))
	return false
}

func sshTransfer(ctx context.Context, sourceIP, imageName string, buf *bytes.Buffer, write func(string, ...any)) bool {
	sshArgs := []string{
		"-i", sshKey,
		"-o", "ConnectTimeout=" + sshTimeout,
		"-o", "StrictHostKeyChecking=no",
		"-o", "PasswordAuthentication=no",
		"-o", "BatchMode=yes",
		sourceIP,
		"docker save " + imageName,
	}

	sshCmd := exec.CommandContext(ctx, "ssh", sshArgs...)
	sshOut, err := sshCmd.Output()
	if err != nil {
		write("⚠️  SSH transfer failed: %v", err)
		return false
	}

	loadCmd := exec.CommandContext(ctx, "docker", "load")
	loadCmd.Stdin = bytes.NewReader(sshOut)
	loadOut, err := loadCmd.CombinedOutput()
	if err != nil {
		write("⚠️  docker load failed: %v\n%s", err, string(loadOut))
		return false
	}

	write("✅ Image transferred via SSH")
	buf.Write(loadOut)
	return true
}

func buildFromGitHub(ctx context.Context, live io.Writer, imageName, repoURL string, buf *bytes.Buffer, write func(string, ...any)) error {
	if err := os.MkdirAll(buildTmpDir, 0755); err != nil {
		return fmt.Errorf("failed to create build dir: %w", err)
	}

	// derive dir name from repo URL
	parts := strings.Split(strings.TrimSuffix(repoURL, ".git"), "/")
	projectDir := buildTmpDir + "/" + parts[len(parts)-1]

	os.RemoveAll(projectDir)

	write("📥 Cloning %s...", repoURL)
	if out, err := runCmdOutput(ctx, "git", "clone", repoURL, projectDir); err != nil {
		return fmt.Errorf("clone failed: %w\n%s", err, out)
	}

	write("🔨 Building Docker image...")
	if out, err := runCmdStream(ctx, live, "docker", "build", "-t", imageName, projectDir); err != nil {
		os.RemoveAll(projectDir)
		return fmt.Errorf("build failed: %w\n%s", err, out)
	}

	os.RemoveAll(projectDir)
	write("✅ Image built from GitHub")
	return nil
}

func runCmd(ctx context.Context, buf *bytes.Buffer, name string, args ...string) {
	out, _ := runCmdOutput(ctx, name, args...)
	if out != "" {
		buf.WriteString(out + "\n")
	}
}

func runCmdOutput(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// runCmdStream is runCmdOutput that also copies the output to `live` as it
// arrives, for the slow steps (pulls and builds) people want to watch.
func runCmdStream(ctx context.Context, live io.Writer, name string, args ...string) (string, error) {
	var buf bytes.Buffer
	w := io.MultiWriter(&buf, live)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = w
	cmd.Stderr = w // the same writer, so exec uses one pipe and keeps the order
	err := cmd.Run()
	return buf.String(), err
}
