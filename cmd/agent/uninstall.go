package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/asdl/agent/internal/client"
	"github.com/asdl/agent/internal/dashboard"
	"github.com/asdl/agent/internal/logstream"
	"github.com/asdl/agent/internal/uninstall"
	"github.com/asdl/agent/pkg/models"
)

// selfUninstall is the Hub's agent_uninstall job: the agent takes itself off this machine while it runs. The
// Hub must hear that it worked before anything is removed, because the tunnel goes too, and stopping the
// service comes last, because that ends this process.
type selfUninstall struct {
	configPath     string
	sys            *uninstall.System
	stopBackground func()
	stopTunnel     func()
	exit           func(int)
	root           bool

	mu    sync.Mutex
	begun bool
	done  chan struct{} // closed when everything is removed
}

func newSelfUninstall(configPath string, stopBackground func()) *selfUninstall {
	return &selfUninstall{configPath: configPath, sys: uninstall.This(), stopBackground: stopBackground,
		stopTunnel: func() {}, exit: os.Exit, root: os.Geteuid() == 0, done: make(chan struct{})}
}

// wait lets an uninstall that has begun finish, and reports whether there was one. A signal that arrives
// meanwhile must not leave half an agent behind.
func (u *selfUninstall) wait() bool {
	u.mu.Lock()
	begun := u.begun
	u.mu.Unlock()
	if begun {
		<-u.done
	}
	return begun
}

func (u *selfUninstall) plan(job *models.Job) (*uninstall.Plan, error) {
	if !u.root {
		return nil, errors.New("this agent doesn't run as root, so it can't uninstall itself")
	}
	slug, err := u.sys.SlugOf(u.configPath)
	if err != nil {
		return nil, err
	}
	key := uninstall.SSHKey{}
	for _, e := range job.Environment {
		if v, ok := strings.CutPrefix(e, "ASDL_SSH_PUBLIC_KEY="); ok {
			key.PublicKey = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(e, "ASDL_SSH_USER="); ok {
			key.User = v
		}
	}
	return u.sys.Plan(slug, &key)
}

var errJobOver = errors.New("the Hub says this job is over")

func (u *selfUninstall) run(ctx context.Context, job *models.Job, cli *client.Client, history *dashboard.RingBuffer) {
	result := &models.JobResult{JobID: job.ID, Status: "completed"}
	finished := func() {
		history.Push(dashboard.JobEntry{ID: job.ID, Type: job.Type, Status: result.Status,
			CreatedAt: job.CreatedAt, EndedAt: time.Now(), ExitCode: result.ExitCode})
	}
	plan, err := u.plan(job)
	if err != nil {
		log.Printf("Can't uninstall: %v", err)
		result.Status, result.Logs, result.ExitCode = "failed", err.Error(), 1
		finished()
		if err := reportResult(ctx, cli, result); err != nil {
			log.Printf("⚠️ Gave up reporting job %s (%s): %v", job.ID, result.Status, err)
		}
		return
	}
	result.Logs = plan.Describe()

	// The Hub gives up on this job after a while and may keep the node, so it has to want it to the end.
	wanted, over := context.WithCancelCause(ctx)
	defer over(nil)
	live := logstream.New(job.ID, cli.SendJobLogs, func() { over(errJobOver) })
	fmt.Fprint(live, result.Logs)
	slots.drain(wanted, 1, maxJobTime) // 1: this job
	live.Close()
	if err = context.Cause(wanted); err == nil {
		err = reportUninstall(wanted, cli, result)
	}
	if err != nil {
		log.Printf("⚠️ Not uninstalling: %v. To do it by hand: sudo asdl-agent uninstall", err)
		result.Status, result.ExitCode = "failed", 1
		finished()
		slots.resume()
		return
	}

	u.mu.Lock()
	u.begun = true
	u.mu.Unlock()
	finished()
	log.Println("The Hub knows; uninstalling this agent")
	u.stopBackground()
	// An update that is under way would put the program back
	for range 60 {
		if updateMu.TryLock() {
			break // and never unlock it
		}
		time.Sleep(500 * time.Millisecond)
	}
	u.stopTunnel()
	if err := plan.Remove(func(s string) { log.Println(s) }); err != nil {
		log.Printf("⚠️ Not everything could be removed:\n%v", err)
	}
	log.Printf("Uninstalled. %s", plan.Stays())
	close(u.done)
	if err := plan.StopOwnService(); err != nil {
		log.Printf("⚠️ Could not stop the service: %v", err)
	}
	time.Sleep(stopWait)
	u.exit(0) // no signal came: there is nothing left to run for
}

// stopWait is how long the service manager has to stop this process before it ends by itself.
var stopWait = 30 * time.Second

// uninstallReportFor is short: by then the Hub has given up on the agent and told someone so. A Hub that hears
// of it only later may have kept the node.
const uninstallReportFor = time.Minute

// reportUninstall tells the Hub that this agent is about to go. Only a clear yes counts.
func reportUninstall(ctx context.Context, cli *client.Client, result *models.JobResult) error {
	deadline := time.Now().Add(uninstallReportFor)
	for {
		// It accepts a late result even for a job it cancelled, so ask first
		if errors.Is(cli.SendJobLogs(result.JobID, 0, ""), logstream.ErrEnded) {
			return errJobOver
		}
		err := cli.CompleteJob(result)
		if err == nil {
			return nil
		}
		var refused *client.StatusError
		if errors.As(err, &refused) && !refused.Retryable() || time.Now().After(deadline) {
			return err
		}
		log.Printf("Could not tell the Hub about the uninstall yet: %v", err)
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(reportFirstWait):
		}
	}
}
