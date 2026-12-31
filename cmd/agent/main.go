package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/asdl/agent/internal/arch"
	"github.com/asdl/agent/internal/cli"
	"github.com/asdl/agent/internal/client"
	"github.com/asdl/agent/internal/config"
	"github.com/asdl/agent/internal/dashboard"
	"github.com/asdl/agent/internal/failover"
	"github.com/asdl/agent/internal/logstream"
	"github.com/asdl/agent/internal/macos"
	"github.com/asdl/agent/internal/mesh"
	"github.com/asdl/agent/internal/monitor"
	"github.com/asdl/agent/internal/nodestate"
	"github.com/asdl/agent/internal/runner"
	"github.com/asdl/agent/internal/updates"
	"github.com/asdl/agent/pkg/models"
)

var Version = "dev"

// maxJobTime is the longest a single job may run before the agent stops it.
const maxJobTime = 2 * time.Hour

func main() {
	// asdl-agent <command> is the command line; flags (as the service runs
	// it), no arguments or "run" start the agent.
	if len(os.Args) > 1 && os.Args[1] == arch.ShimCommand {
		os.Exit(arch.RunShim(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	macos.Setup()
	if cli.IsCommand(os.Args[1:]) {
		os.Exit(cli.Run(os.Args[1:], Version))
	}
	if len(os.Args) > 1 && os.Args[1] == "run" {
		os.Args = append(os.Args[:1], os.Args[2:]...)
	}
	go linkCLI()
	macos.LinkDataDir()

	configPath := flag.String("config", config.DefaultConfigPath, "Path to config file")
	hubURL := flag.String("hub-url", "", "Hub URL (overrides config)")
	vpnIP := flag.String("vpn-ip", "", "VPN IP (overrides config)")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		// A config that exists but can't be read (usually: not root) must
		// not lead to enrolling this node again.
		if errors.Is(err, os.ErrPermission) {
			log.Fatalf("Can't read %s: the agent runs as root (it's the asdl-agent-* service). For commands, run `asdl-agent help`.", *configPath)
		}
		log.Printf("Config load failed: %v", err)
		cfg = &config.Config{}
	}

	// Earlier versions saved the node ID the Hub gave them. The Hub identifies
	// this node by its mesh address and keeps the ID itself, so take it out.
	if removed, err := config.RemoveNodeID(*configPath); err != nil {
		log.Printf("⚠️ Could not remove the old node_id from %s: %v", *configPath, err)
	} else if removed {
		log.Printf("Removed the node_id saved in %s: the Hub keeps node IDs now", *configPath)
	}

	if *hubURL != "" {
		cfg.HubURL = *hubURL
	}
	if *vpnIP != "" {
		cfg.VPNIP = *vpnIP
	}

	if !cfg.IsEnrolled() {
		log.Fatalf("%s doesn't connect this machine to a Hub. Add it with the command under Settings → Node enrollment on the Hub.", *configPath)
	}

	log.Printf("Starting ASDL Agent %s", Version)
	log.Printf("Hub URL: %s", cfg.HubURL)
	log.Printf("VPN IP: %s", cfg.VPNIP)
	log.Printf("Work Dir: %s", cfg.WorkDir)

	hubWgIP := deriveHubIP(cfg.VPNIP)
	mon := monitor.NewMonitor(hubWgIP)
	rnr := runner.NewRunner(cfg.WorkDir)
	cli := client.NewClient(cfg.HubURL, cfg.VPNIP)

	// Initialize job history and dashboard
	jobHistory := dashboard.NewRingBuffer(20)
	upd := updates.Load(updates.StatePath(*configPath), Version)
	conn := &nodestate.Connection{VPNIP: cfg.VPNIP}
	dash := dashboard.New(mon, jobHistory, upd, cfg.HubURL, cfg.VPNIP, Version, cfg.Dashboard.Port)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Heartbeats and updates: an uninstall ends these before the agent itself
	background, stopBackground := context.WithCancel(ctx)
	defer stopBackground()
	bye := newSelfUninstall(*configPath, stopBackground)

	dash.SetNodeState(conn, func() (time.Time, error) { return mesh.LastHandshake(cfg.VPNIP) })
	dash.SetActions(dashboard.Actions{
		CheckForUpdate: func() { go selfUpdate(background, upd, false) },
		InstallUpdate:  func() { go selfUpdate(background, upd, true) },
		SetMaintenance: func(on bool) (*models.MaintenanceResult, error) {
			res, err := cli.SetMaintenance(on)
			if err == nil {
				conn.MaintenanceSet(on, res)
			}
			return res, err
		},
	})
	go dash.Start()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigChan
		log.Println("Received shutdown signal")
		if bye.wait() { // the uninstall ends with this signal; the tunnel to the Hub is gone
			os.Exit(0)
		}
		// Tell the Hub this is on purpose, so the outage isn't held against the node.
		if err := cli.GoingAway(3 * time.Second); err != nil {
			log.Printf("Could not tell the Hub this agent is stopping: %v", err)
		}
		cancel()
	}()

	stopTunnel := func() {}
	if cfg.Tunnel != "" {
		stopTunnel = sync.OnceFunc(mesh.Keep(cfg.Tunnel))
	}
	bye.stopTunnel = stopTunnel
	err = run(ctx, background, cfg, mon, rnr, cli, jobHistory, upd, conn, bye)
	if bye.wait() {
		os.Exit(0)
	}
	stopTunnel()
	if err != nil {
		log.Fatalf("Agent failed: %v", err)
	}

	log.Println("Agent stopped")
}

// run works for the Hub until ctx ends. Heartbeats and updates end with background, which an uninstall stops first.
func run(ctx, background context.Context, cfg *config.Config,
	mon *monitor.Monitor, rnr *runner.Runner, cli *client.Client,
	jobHistory *dashboard.RingBuffer, upd *updates.State, conn *nodestate.Connection, bye *selfUninstall) error {

	// Get system info and register
	info, err := mon.GetSystemInfo()
	if err != nil {
		return err
	}
	info.VPNIP = cfg.VPNIP
	info.Version = Version

	// Keep trying here: the tunnel may still be coming up, and it would go down with the agent.
	for wait := 2 * time.Second; ; wait = min(wait*2, 30*time.Second) {
		err := cli.Register(info)
		if err == nil {
			break
		}
		conn.HeartbeatFailed(err)
		log.Printf("Could not register with the Hub yet (%v); trying again in %s", err, wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
	log.Printf("Registered with hub")

	// Heartbeats run on their own goroutine. Jobs run inline in the loop below
	// and a deploy can take minutes (image pulls); if heartbeats shared the
	// loop the Hub would see the node go silent mid-deploy, mark it offline
	// and fail its apps over.
	go heartbeatLoop(background, cfg.Interval, mon, cli, conn)

	jobTicker := time.NewTicker(5 * time.Second)
	defer jobTicker.Stop()

	// Check for updates every 5 minutes
	updateTicker := time.NewTicker(5 * time.Minute)
	defer updateTicker.Stop()

	// Also check immediately on startup
	go selfUpdate(background, upd, false)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case <-updateTicker.C:
			go selfUpdate(background, upd, false)

		case <-jobTicker.C:
			// Claim jobs until the Hub has none this node may start now. The Hub decides how many run at once
			// (the node's parallel jobs setting, its free memory, never two for one app); maxParallelJobs is
			// only this agent's own ceiling.
			for slots.tryStart() {
				job, err := cli.ClaimJob()
				if err != nil || job == nil {
					slots.done()
					if err != nil {
						log.Printf("Failed to claim job: %v", err)
					}
					break
				}
				go func(job *models.Job) {
					defer slots.done()
					runJob(ctx, job, rnr, cli, jobHistory, upd, bye)
				}(job)
			}
		}
	}
}

// runJob runs one claimed job and reports its result to the Hub.
func runJob(ctx context.Context, job *models.Job, rnr *runner.Runner, cli *client.Client,
	jobHistory *dashboard.RingBuffer, upd *updates.State, bye *selfUninstall) {
	log.Printf("Claimed job: %s (%s)", job.ID, job.Type)
	// Not job.Command: that only tells agents from before this job type to fail.
	if job.Type == "agent_uninstall" {
		bye.run(ctx, job, cli, jobHistory)
		return
	}
	// The Hub can update the agent even with automatic updates off.
	if job.Type == "agent_update" {
		upd.Started("latest", updates.SourceHub)
	}

	// Output goes to the Hub while the job runs, so the dashboard can show it live; the full logs still go up
	// with the result. A job stops when the Hub says it is over (cancelled, or marked failed), or after
	// maxJobTime, so one that never ends can't hold its slot for good.
	endedCtx, hubEnded := context.WithCancelCause(ctx)
	jobCtx, stopTimer := context.WithTimeoutCause(endedCtx, maxJobTime, fmt.Errorf("took longer than %s", maxJobTime))
	live := logstream.New(job.ID, cli.SendJobLogs, func() {
		hubEnded(errors.New("the Hub says this job is over")) // nobody is waiting for it
	})

	var result *models.JobResult
	switch job.Type {
	case "failover_start", "migrate_start":
		result = failover.Execute(jobCtx, job, live)
	default:
		var err error
		result, err = rnr.Execute(jobCtx, job, live)
		if err != nil {
			log.Printf("Job execution failed: %v", err)
			result = &models.JobResult{
				JobID:    job.ID,
				Status:   "failed",
				Logs:     err.Error(),
				ExitCode: -1,
			}
		}
	}

	live.Close()
	stopTimer()
	hubEnded(nil)

	jobHistory.Push(dashboard.JobEntry{
		ID:        job.ID,
		Type:      job.Type,
		Status:    result.Status,
		CreatedAt: job.CreatedAt,
		EndedAt:   time.Now(),
		ExitCode:  result.ExitCode,
	})

	if err := reportResult(ctx, cli, result); err != nil {
		log.Printf("⚠️ Gave up reporting job %s (%s): %v", job.ID, result.Status, err)
	} else {
		log.Printf("Job %s completed with status: %s", job.ID, result.Status)
	}

	if job.Type == "agent_update" && result.Status != "completed" {
		upd.Failed("the update sent by the Hub failed; see the job's logs in the Hub")
	}
	// Self-restart after a successful agent update. The Hub runs an update alone, but wait for anything
	// else anyway: a restart would cut it off and its result would never reach the Hub.
	if job.Type == "agent_update" && result.Status == "completed" {
		log.Println("🔄 Agent update complete, restarting process...")
		slots.drain(ctx, 1, maxJobTime) // 1: this job
		time.Sleep(1 * time.Second)
		if err := syscall.Exec(os.Args[0], os.Args, os.Environ()); err != nil {
			log.Printf("⚠️ Self-restart failed: %v", err)
			slots.resume()
		}
	}
}

// reportRetryFor is how long the agent keeps trying to report a job's result. The Hub can be away for a minute
// or two (it restarts to update, or the network drops); a result that never arrives leaves the Hub believing
// the job is still running until it gives up on it, and then it may start the app a second time elsewhere.
const reportRetryFor = 15 * time.Minute

// reportFirstWait is the pause before the first retry; it doubles each time, up to a minute.
var reportFirstWait = 2 * time.Second

// reportResult sends a job's result to the Hub, retrying with backoff while the Hub can't be reached or
// answers with a server error. A refusal (the job is gone, or isn't this node's) is final.
func reportResult(ctx context.Context, cli *client.Client, result *models.JobResult) error {
	deadline := time.Now().Add(reportRetryFor)
	wait := reportFirstWait
	for {
		err := cli.CompleteJob(result)
		if err == nil {
			return nil
		}
		var refused *client.StatusError
		if errors.As(err, &refused) && !refused.Retryable() {
			return err
		}
		if time.Now().Add(wait).After(deadline) {
			return err
		}
		log.Printf("Could not report job %s yet (%v); trying again in %s", result.JobID, err, wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, time.Minute)
	}
}

func heartbeatLoop(ctx context.Context, interval time.Duration,
	mon *monitor.Monitor, cli *client.Client, conn *nodestate.Connection) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sendHeartbeat(ctx, mon, cli, conn)
		}
	}
}

func sendHeartbeat(ctx context.Context, mon *monitor.Monitor, cli *client.Client, conn *nodestate.Connection) {
	macos.FindDocker()
	heartbeat, err := mon.GetHeartbeat()
	if err != nil {
		log.Printf("Failed to get heartbeat: %v", err)
		return
	}
	heartbeat.AgentVersion = Version
	heartbeat.Architecture = arch.Native()
	if containers, err := nodestate.Containers(ctx); err == nil {
		heartbeat.Containers = containers
	} else {
		log.Printf("Could not list containers: %v", err)
	}
	reply, err := cli.SendHeartbeat(heartbeat)
	if err != nil {
		conn.HeartbeatFailed(err)
		log.Printf("Heartbeat failed: %v", err)
		return
	}
	if ctx.Err() != nil {
		return // stopping or uninstalling: don't write to the tunnel's config now
	}
	conn.HeartbeatOK(reply)
	if reply != nil && reply.WireGuardEndpoint != "" {
		if old, err := nodestate.SyncWireGuardEndpoint(ctx, conn.VPNIP, reply.WireGuardEndpoint); err != nil {
			log.Printf("WireGuard endpoint: %v", err)
		} else if old != "" {
			log.Printf("WireGuard endpoint moved from %s to %s, as the Hub asked", old, reply.WireGuardEndpoint)
		}
	}
	log.Printf("Heartbeat sent: CPU=%.1f%%, Mem=%dMB/%dMB",
		heartbeat.CPUPercent,
		heartbeat.MemoryUsed/1024/1024,
		heartbeat.MemoryTotal/1024/1024)
}

var updateMu sync.Mutex

// selfUpdate checks for a new release and installs it when automatic updates
// are on, or when force is set (someone pressed "Install now" on the node).
func selfUpdate(ctx context.Context, upd *updates.State, force bool) {
	// One check or install at a time: they share a download path.
	if !updateMu.TryLock() {
		return
	}
	defer updateMu.Unlock()
	if ctx.Err() != nil {
		return // the agent is being uninstalled
	}
	latest, err := getLatestVersion()
	upd.Checked(latest, err)
	if err != nil {
		log.Printf("⚠️ Version check failed: %v", err)
		return
	}

	if !upd.Available() {
		log.Printf("✅ Agent is up to date (%s)", Version)
		return
	}
	if !upd.AutoUpdate() && !force {
		log.Printf("ℹ️ %s is available (running %s); automatic updates are off", latest, Version)
		return
	}

	log.Printf("🔄 New version available: %s (current: %s), updating...", latest, Version)
	upd.Started(latest, updates.SourceAuto)
	updated := false
	defer func() {
		if !updated {
			upd.Failed("the update to " + latest + " failed; still running " + Version + " (see the agent's logs)")
		}
	}()

	binary := updates.Asset(runtime.GOOS, arch.Native())
	checksumCmd := "sha256sum"

	if runtime.GOOS == "darwin" {
		checksumCmd = "shasum -a 256" // part of macOS
	} else {
		// Linux - try to install coreutils if missing
		if _, err := exec.LookPath("sha256sum"); err != nil {
			log.Println("📦 Installing coreutils for sha256sum...")
			if _, err := exec.LookPath("apt-get"); err == nil {
				exec.Command("apt-get", "update", "-qq").Run()
				exec.Command("apt-get", "install", "-y", "-qq", "coreutils").Run()
			} else if _, err := exec.LookPath("yum"); err == nil {
				exec.Command("yum", "install", "-y", "-q", "coreutils").Run()
			} else if _, err := exec.LookPath("apk"); err == nil {
				exec.Command("apk", "add", "--no-cache", "coreutils").Run()
			} else {
				log.Println("⚠️ No package manager found, checksum will be skipped")
				checksumCmd = ""
			}
		}
	}

	url := fmt.Sprintf("https://github.com/asadullahbro/asdl-agent/releases/latest/download/%s", binary)
	checksumURL := "https://github.com/asadullahbro/asdl-agent/releases/latest/download/checksums.txt"

	// Download
	if out, err := exec.CommandContext(ctx, "curl", "-fsSL", url, "-o", "/tmp/asdl-agent-new").CombinedOutput(); err != nil {
		log.Printf("⚠️ Download failed: %v\n%s", err, out)
		return
	}

	// Verify checksum
	if checksumCmd != "" {
		expected, err := exec.CommandContext(ctx, "sh", "-c",
			fmt.Sprintf(`curl -fsSL %s | awk '$2 == "%s" {print $1}'`, checksumURL, binary)).Output()
		if err != nil {
			log.Printf("⚠️ Checksum fetch failed: %v", err)
			// Continue anyway
		} else {
			actual, err := exec.CommandContext(ctx, "sh", "-c", fmt.Sprintf("%s /tmp/asdl-agent-new | awk '{print $1}'", checksumCmd)).Output()
			if err != nil {
				log.Printf("⚠️ Checksum compute failed: %v", err)
				// Continue anyway
			} else if strings.TrimSpace(string(expected)) != strings.TrimSpace(string(actual)) {
				log.Printf("❌ Checksum mismatch, aborting update")
				os.Remove("/tmp/asdl-agent-new")
				return
			} else {
				log.Println("✅ Checksum verified")
			}
		}
	} else {
		log.Println("⚠️ Skipping checksum verification (no tool available)")
	}

	// Replace binary
	if out, err := exec.CommandContext(ctx, "sh", "-c",
		"chmod +x /tmp/asdl-agent-new && sudo mv /tmp/asdl-agent-new "+os.Args[0]).CombinedOutput(); err != nil {
		log.Printf("⚠️ Binary replace failed: %v\n%s", err, out)
		return
	}

	log.Printf("✅ Updated to %s, restarting once running jobs finish...", latest)
	// A restart cuts off running jobs and loses their results; claim nothing new and let them finish first.
	slots.drain(ctx, 0, maxJobTime)
	if ctx.Err() != nil { // the agent stops or is being uninstalled: don't start it again
		slots.resume()
		return
	}
	time.Sleep(1 * time.Second)
	if err := syscall.Exec(os.Args[0], os.Args, os.Environ()); err != nil {
		log.Printf("⚠️ Restart after update failed: %v", err)
		slots.resume()
		return
	}
	updated = true
}

func getLatestVersion() (string, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get("https://api.github.com/repos/asadullahbro/asdl-agent/releases/latest")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub returned %d", resp.StatusCode)
	}
	var release struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return "", err
	}

	return release.TagName, nil
}

func deriveHubIP(vpnIP string) string {
	parts := strings.Split(vpnIP, ".")
	if len(parts) != 4 {
		return "10.100.0.1"
	}
	// Replace last octet with 1
	parts[3] = "1"
	return strings.Join(parts, ".")
}

// cliPath is where the asdl-agent command lives for people on this machine.
const cliPath = "/usr/local/bin/asdl-agent"

// linkCLI makes sure cliPath runs this agent's binary (the service runs a
// per-Hub copy such as asdl-agent-<hub>), so the command line stays in step
// with the agent through updates.
func linkCLI() {
	if runtime.GOOS == "windows" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return
	}
	if cur, err := filepath.EvalSymlinks(cliPath); err == nil && cur == exe {
		return
	}
	fi, err := os.Lstat(cliPath)
	switch {
	case os.IsNotExist(err), err == nil && fi.Mode()&os.ModeSymlink != 0:
		tmp := cliPath + ".tmp"
		os.Remove(tmp)
		if err := os.Symlink(exe, tmp); err == nil {
			err = os.Rename(tmp, cliPath)
			if err != nil {
				log.Printf("⚠️ Could not link %s: %v", cliPath, err)
			}
		}
	case err == nil:
		// A plain copy from an older install: replace it with this version.
		data, err := os.ReadFile(exe)
		if err != nil {
			return
		}
		tmp := cliPath + ".tmp"
		if err := os.WriteFile(tmp, data, 0o755); err != nil {
			log.Printf("⚠️ Could not update %s: %v", cliPath, err)
			return
		}
		if err := os.Rename(tmp, cliPath); err != nil {
			log.Printf("⚠️ Could not update %s: %v", cliPath, err)
		}
	}
}
