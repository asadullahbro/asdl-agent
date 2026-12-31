package runner

import (
    "bytes"
    "context"
    "fmt"
    "io"
    "os"
    "os/exec"
    "path/filepath"
    "runtime"
    "sync"
    "time"

    "github.com/asdl/agent/internal/arch"
    "github.com/asdl/agent/pkg/models"
)

type Runner struct {
    workDir string
    jobs    map[string]*runningJob
    mu      sync.RWMutex
}

type runningJob struct {
    cmd     *exec.Cmd
    cancel  context.CancelFunc
    started time.Time
    logs    *bytes.Buffer
}

func NewRunner(workDir string) *Runner {
    // Create work directory if it doesn't exist
    if err := os.MkdirAll(workDir, 0755); err != nil {
        // Log but continue
    }

    return &Runner{
        workDir: workDir,
        jobs:    make(map[string]*runningJob),
    }
}
func (r *Runner) buildCommandFromPayload(job *models.Job) string {
    if job.Command != "" {
        return job.Command
    }

    if job.Payload == nil {
        return ""
    }

    p := job.Payload

    ports := ""
    for _, port := range p.Ports {
        ports += fmt.Sprintf("-p %s ", port)
    }

    volumes := ""
    for _, vol := range p.Volumes {
        volumes += fmt.Sprintf("-v %s ", vol)
    }

    envVars := ""
    for _, env := range p.EnvVars {
        envVars += fmt.Sprintf("-e %s='%s' ", env.Key, env.Value)
    }

    switch job.Type {

    case "migrate_stop", "failover_stop":
        return fmt.Sprintf(`set -e
echo "🛑 Stopping container: %s"
docker stop %s 2>/dev/null || true
docker rm %s 2>/dev/null || true
echo "✅ Container stopped"`,
            p.ContainerName,
            p.ContainerName,
            p.ContainerName,
        )

    case "migrate_start", "failover_start":
        return fmt.Sprintf(`set -e
echo "🚀 Starting container: %s"
echo "🏷️  Image: %s"
docker stop %s 2>/dev/null || true
docker rm %s 2>/dev/null || true
docker run -d \
    --name %s \
    --restart unless-stopped \
    %s %s %s \
    %s
echo "✅ Container started"
docker ps --filter "name=%s"`,
            p.ContainerName,
            p.Image,
            p.ContainerName,
            p.ContainerName,
            p.ContainerName,
            ports,
            volumes,
            envVars,
            models.ImageRef(p.Image),
            p.ContainerName,
        )

    case "image_pull":
        return fmt.Sprintf(`set -e
echo "📥 Pulling image: %s"
docker pull %s
echo "✅ Image pulled successfully"`,
            p.Image,
            models.ImageRef(p.Repository),
        )

    default:
        return ""
    }
}

// live, if not nil, also receives the job's output as it is produced.
func (r *Runner) Execute(ctx context.Context, job *models.Job, live io.Writer) (*models.JobResult, error) {
    if live == nil {
        live = io.Discard
    }
    jobDir := fmt.Sprintf("%s/%s", r.workDir, job.ID)
    if err := os.MkdirAll(jobDir, 0755); err != nil {
        return nil, fmt.Errorf("failed to create work dir: %w", err)
    }
    defer os.RemoveAll(jobDir)

    // Build command FIRST
    command := r.buildCommandFromPayload(job)
    if command == "" {
        return &models.JobResult{
            JobID:    job.ID,
            Status:   "failed",
            Logs:     fmt.Sprintf("no command or payload for job type: %s", job.Type),
            ExitCode: -1,
        }, nil
    }

    // Now safe to log it
    var logBuffer bytes.Buffer
    logBuffer.WriteString(fmt.Sprintf("=== Job %s started at %s ===\n", job.ID, time.Now().Format(time.RFC3339)))
    logBuffer.WriteString(fmt.Sprintf("Type: %s\n", job.Type))
    logBuffer.WriteString(fmt.Sprintf("Command: %s\n", command))
    logBuffer.WriteString(fmt.Sprintf("Working Dir: %s\n", job.WorkingDir))
    logBuffer.WriteString("====================================\n\n")
    // The live view skips the command line: it can carry environment values
    fmt.Fprintf(live, "=== Job %s started at %s ===\nType: %s\n\n", job.ID, time.Now().Format(time.RFC3339), job.Type)

    cmd := exec.CommandContext(ctx, "sh", "-c", command)
    cmd.Dir = jobDir
    // Cancelling the job must stop what the shell started too (a `docker logs -f`
    // is a child of sh), not just sh, or the job never ends
    killWithChildren(cmd)

    // Set environment variables
    env := os.Environ()
    for _, e := range job.Environment {
        env = append(env, e)
    }
    // A deploy's script pulls and starts the image itself; its `docker` is the agent's shim, which refuses
    // an image of the wrong architecture between the two (see package arch).
    stateFile := filepath.Join(jobDir, "arch.json")
    if job.Type == "deploy" && runtime.GOOS != "windows" {
        allow := arch.AllowedByEnv(job.Environment) || (job.Payload != nil && job.Payload.AllowEmulation)
        if shimEnv, ok := arch.InstallShim(filepath.Join(jobDir, "shim"), stateFile, allow); ok {
            env = append(env, shimEnv...)
        } else {
            stateFile = ""
        }
    } else {
        stateFile = ""
    }
    cmd.Env = env

    // Capture output
    stdout, err := cmd.StdoutPipe()
    if err != nil {
        return nil, err
    }
    stderr, err := cmd.StderrPipe()
    if err != nil {
        return nil, err
    }

    // Start command
    started := time.Now()
    if err := cmd.Start(); err != nil {
        return &models.JobResult{
            JobID:    job.ID,
            Status:   "failed",
            Logs:     fmt.Sprintf("Failed to start: %v", err),
            ExitCode: -1,
            Duration: time.Since(started).Milliseconds(),
        }, nil
    }

    // Store running job
    _, cancel := context.WithCancel(context.Background())
    r.mu.Lock()
    r.jobs[job.ID] = &runningJob{
        cmd:     cmd,
        cancel:  cancel,
        started: started,
        logs:    &logBuffer,
    }
    r.mu.Unlock()
    defer func() {
        r.mu.Lock()
        delete(r.jobs, job.ID)
        r.mu.Unlock()
        cancel()
    }()

    // Read stdout/stderr
    var stdoutBuf, stderrBuf bytes.Buffer
    wg := sync.WaitGroup{}
    wg.Add(2)
    go func() {
        defer wg.Done()
        io.Copy(io.MultiWriter(&logBuffer, &stdoutBuf, live), stdout)
    }()
    go func() {
        defer wg.Done()
        io.Copy(io.MultiWriter(&logBuffer, &stderrBuf, live), stderr)
    }()

    // Wait for completion
    err = cmd.Wait()
    wg.Wait()

    duration := time.Since(started).Milliseconds()

    // Determine result
    status := "completed"
    exitCode := 0
    if err != nil {
        status = "failed"
        if exitError, ok := err.(*exec.ExitError); ok {
            exitCode = exitError.ExitCode()
        } else if err != context.Canceled {
            exitCode = -1
        }
    }

    if ctx.Err() != nil {
        logBuffer.WriteString(fmt.Sprintf("\nStopped: %v\n", context.Cause(ctx)))
    }

    // Add summary
    logBuffer.WriteString(fmt.Sprintf("\n====================================\n"))
    logBuffer.WriteString(fmt.Sprintf("Completed at: %s\n", time.Now().Format(time.RFC3339)))
    logBuffer.WriteString(fmt.Sprintf("Exit Code: %d\n", exitCode))
    logBuffer.WriteString(fmt.Sprintf("Duration: %dms\n", duration))

    if stdoutBuf.Len() > 0 {
        logBuffer.WriteString(fmt.Sprintf("\nSTDOUT:\n%s\n", stdoutBuf.String()))
    }
    if stderrBuf.Len() > 0 {
        logBuffer.WriteString(fmt.Sprintf("\nSTDERR:\n%s\n", stderrBuf.String()))
    }

    result := &models.JobResult{
        JobID:    job.ID,
        Status:   status,
        Logs:     logBuffer.String(),
        ExitCode: exitCode,
        Duration: duration,
    }
    if stateFile != "" {
        applyArchState(result, arch.ReadState(stateFile))
    }
    return result, nil
}

// applyArchState puts what the docker shim found into the job's result.
func applyArchState(result *models.JobResult, st arch.State) {
    if st.First != nil {
        result.ImageArch = st.First.ImageArch
        result.ImagePlatforms = st.First.ImagePlatforms
    }
    if st.ErrorCode != "" {
        result.ErrorCode = st.ErrorCode
        result.Status = "failed"
        if result.ExitCode == 0 {
            result.ExitCode = 1
        }
    }
}

func (r *Runner) GetJobStatus(jobID string) *models.JobResult {
    r.mu.RLock()
    defer r.mu.RUnlock()

    job, exists := r.jobs[jobID]
    if !exists {
        return nil
    }

    return &models.JobResult{
        JobID:    jobID,
        Status:   "running",
        Duration: time.Since(job.started).Milliseconds(),
    }
}

func (r *Runner) KillJob(jobID string) error {
    r.mu.RLock()
    defer r.mu.RUnlock()

    job, exists := r.jobs[jobID]
    if !exists {
        return fmt.Errorf("job %s not found", jobID)
    }

    if job.cancel != nil {
        job.cancel()
    }
    return job.cmd.Process.Kill()
}