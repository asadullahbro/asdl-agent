//go:build linux || darwin

package mesh

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Keep runs the tunnel of the config at path in a helper process and starts it again whenever it ends, until
// stop is called. When the agent replaces itself with a new version (exec), the helper stays its child: the new
// agent carries on with it, unless the update brought a newer WireGuard.
func Keep(path string) (stop func()) {
	var mu sync.Mutex
	var current *os.Process
	stopping, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		if p := inherited(path); p != nil {
			mu.Lock()
			current = p
			mu.Unlock()
			_, _ = p.Wait()
		}
		for {
			cmd := exec.Command(os.Args[0], "tunnel", "run", path)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			mu.Lock()
			select {
			case <-stopping:
				mu.Unlock()
				return
			default:
			}
			err := cmd.Start()
			if err == nil {
				current = cmd.Process
			}
			mu.Unlock()
			if err == nil {
				err = cmd.Wait()
			}
			select {
			case <-stopping:
				return
			case <-time.After(time.Second):
				log.Printf("⚠️ The tunnel ended (%v), starting it again", err)
			}
		}
	}()
	return func() {
		mu.Lock()
		close(stopping)
		if current != nil {
			_ = current.Signal(syscall.SIGTERM)
		}
		mu.Unlock()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}

// helperOf is what runDir says about the helper that runs the tunnel of the config at path; ok is false if none does.
func helperOf(path string) (r running, ok bool) {
	data, err := os.ReadFile(filepath.Join(runDir, strings.TrimSuffix(filepath.Base(path), ".conf")+".json"))
	if err != nil || json.Unmarshal(data, &r) != nil {
		return r, false
	}
	return r, r.PID > 1 && runsTunnel(r.PID, path)
}

// StopHelper ends the helper that an agent left behind when it was killed, if there is one. An agent that is
// still running would start it again.
func StopHelper(path string) {
	r, ok := helperOf(path)
	if !ok {
		return
	}
	_ = syscall.Kill(r.PID, syscall.SIGTERM)
	for range 50 {
		if !runsTunnel(r.PID, path) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = syscall.Kill(r.PID, syscall.SIGKILL)
}

// inherited is the helper the previous version of this agent started, nil if there is none to carry on with.
func inherited(path string) *os.Process {
	r, ok := helperOf(path)
	if !ok {
		return nil
	}
	p, err := os.FindProcess(r.PID)
	if err != nil {
		return nil
	}
	var status syscall.WaitStatus
	pid, err := syscall.Wait4(r.PID, &status, syscall.WNOHANG, nil)
	if err == nil && pid == 0 && r.Version == tunnelVersion(r.BuiltIn) {
		return p
	}
	if err == nil && pid == 0 {
		log.Printf("Restarting the tunnel to update its WireGuard")
	}
	// Out of date, or not this process's child: an agent that was killed left it
	_ = p.Signal(syscall.SIGTERM)
	for range 50 {
		_, _ = syscall.Wait4(r.PID, &status, syscall.WNOHANG, nil)
		if !runsTunnel(r.PID, path) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = p.Kill()
	return nil
}

// runsTunnel guards against a process number that belongs to another program by now.
func runsTunnel(pid int, path string) bool {
	out, err := exec.Command("ps", "-ww", "-o", "command=", "-p", fmt.Sprint(pid)).Output()
	return err == nil && strings.Contains(string(out), " tunnel run "+path)
}
