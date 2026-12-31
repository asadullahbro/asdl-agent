package macos

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Setup makes the agent's own environment, and that of every job, fit to find docker and WireGuard's tools.
func Setup() {
	os.Setenv("PATH", withToolDirs(os.Getenv("PATH"), toolDirs))
	if os.Getenv("HOME") == "" {
		os.Setenv("HOME", "/var/root")
	}
	FindDocker()
}

// LinkDataDir gives the Hub's jobs a data folder Docker can see.
func LinkDataDir() {
	if err := linkDataDir(hubDir, sharedDir); err != nil {
		log.Printf("⚠️ Could not set up %s: %v", hubDir, err)
	}
}

var dockerMu sync.Mutex
var dockerFound string // the DOCKER_HOST set here; one from outside is left alone

// FindDocker points docker commands at the running Docker, which can start or change long after the agent.
func FindDocker() {
	dockerMu.Lock()
	defer dockerMu.Unlock()
	if h := os.Getenv("DOCKER_HOST"); h != "" && h != dockerFound {
		return
	}
	want := ""
	if s := findSocket("/var/run/docker.sock", "/Users"); s != "" {
		want = "unix://" + s
	}
	if want == dockerFound {
		return
	}
	dockerFound = want
	if want == "" {
		os.Unsetenv("DOCKER_HOST")
		return
	}
	os.Setenv("DOCKER_HOST", want)
	log.Printf("Using Docker at %s", want)
}

var tunnelMu sync.Mutex

// EnsureTunnel starts the tunnel that carries vpnIP if it isn't up: after a reboot nothing else does.
func EnsureTunnel(ctx context.Context, vpnIP string) error {
	tunnelMu.Lock()
	defer tunnelMu.Unlock()
	if vpnIP == "" || InterfaceWith(vpnIP) != "" {
		return nil
	}
	conf := TunnelConfig(vpnIP, ConfigDirs)
	if conf == "" {
		return fmt.Errorf("no WireGuard config here has the address %s", vpnIP)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_ = wgQuick(ctx, "down", conf).Run() // clears what a tunnel that died left behind
	if out, err := wgQuick(ctx, "up", conf).CombinedOutput(); err != nil {
		return fmt.Errorf("could not start the WireGuard tunnel: %v: %s", err, strings.TrimSpace(string(out)))
	}
	log.Printf("Started the WireGuard tunnel (%s)", conf)
	return nil
}

// wgQuick runs in a session of its own, or launchd would stop the tunnel together with the agent.
func wgQuick(ctx context.Context, action, conf string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "wg-quick", action, conf)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.WaitDelay = 5 * time.Second // the tunnel's own processes may keep the output open
	return cmd
}

// Translated reports whether this is the Intel agent running on Apple Silicon.
func Translated() bool {
	n, err := syscall.SysctlUint32("sysctl.proc_translated")
	return err == nil && n == 1
}
