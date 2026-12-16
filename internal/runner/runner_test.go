//go:build !windows

package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"syscall"
	"strings"
	"testing"
	"time"

	"github.com/asdl/agent/internal/arch"
	"github.com/asdl/agent/pkg/models"
)

// Cancelling a job must stop what its shell started, not only the shell: a
// `docker logs -f` is a child of sh, and a job that never ends blocks every
// job queued behind it.
func TestCancelStopsTheWholeJob(t *testing.T) {
	r := NewRunner(t.TempDir())
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	ctx, cancel := context.WithCancelCause(context.Background())
	done := make(chan *models.JobResult, 1)
	go func() {
		cmd := "sleep 300 & echo $! > " + pidFile + "; wait"
		res, err := r.Execute(ctx, &models.Job{ID: "j1", Type: "command", Command: cmd}, nil)
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	var pid int
	for i := 0; i < 50 && pid == 0; i++ {
		time.Sleep(100 * time.Millisecond)
		if b, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
	}
	if pid == 0 {
		t.Fatal("the job's child never started")
	}
	cancel(errors.New("the Hub says this job is over"))

	select {
	case res := <-done:
		if res.Status != "failed" || !strings.Contains(res.Logs, "the Hub says this job is over") {
			t.Fatalf("result: %s / %s", res.Status, res.Logs)
		}
	case <-time.After(5 * time.Second):
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("Execute did not return after the job was cancelled")
	}
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Kill(pid, 0); err == nil {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("the child process %d survived the cancel", pid)
	}
}

// A deploy job whose image is of another architecture must fail with
// arch_mismatch before `docker run` is reached, and report the image's arch.
func TestDeployRefusesWrongArchImage(t *testing.T) {
	bin := t.TempDir()
	other := "arm64"
	if runtime.GOARCH == "arm64" {
		other = "amd64"
	}
	ran := filepath.Join(t.TempDir(), "ran")
	fake := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"pull) echo pulled; exit 0;;\n" +
		"image) echo " + other + "; exit 0;;\n" +
		"buildx) echo '{\"manifests\":[{\"platform\":{\"architecture\":\"" + other + "\",\"os\":\"linux\"}},{\"platform\":{\"architecture\":\"unknown\",\"os\":\"unknown\"}}]}'; exit 0;;\n" +
		"run) touch " + ran + "; exit 0;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	r := NewRunner(t.TempDir())
	job := &models.Job{ID: "d1", Type: "deploy", Command: "set -e\ndocker pull img:1\ndocker run -d img:1\n"}
	res, err := r.Execute(context.Background(), job, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "failed" || res.ErrorCode != "arch_mismatch" || res.ImageArch != other {
		t.Fatalf("%+v", res)
	}
	if want := []string{"linux/" + other}; !reflect.DeepEqual(res.ImagePlatforms, want) {
		t.Errorf("platforms %v", res.ImagePlatforms)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("docker run was reached")
	}

	// a native image goes through, with the arch reported
	fake2 := strings.Replace(fake, "echo "+other+"; exit 0;;\nbuildx", "echo "+runtime.GOARCH+"; exit 0;;\nbuildx", 1)
	os.WriteFile(filepath.Join(bin, "docker"), []byte(fake2), 0755)
	res, _ = r.Execute(context.Background(), &models.Job{ID: "d2", Type: "deploy", Command: job.Command}, nil)
	if res.Status != "completed" || res.ErrorCode != "" || res.ImageArch != runtime.GOARCH {
		t.Fatalf("native: %+v", res)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Error("docker run was not reached for a native image")
	}
}

// The shim a deploy job's PATH has is this binary run with __docker-shim; in a
// test that is the test binary, so it has to answer like the agent does.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == arch.ShimCommand {
		os.Exit(arch.RunShim(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}
