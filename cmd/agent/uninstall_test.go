//go:build linux || darwin

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asdl/agent/internal/client"
	"github.com/asdl/agent/internal/dashboard"
	"github.com/asdl/agent/internal/uninstall"
	"github.com/asdl/agent/pkg/models"
)

// events is what happened, in order.
type events struct {
	mu   sync.Mutex
	list []string
}

func (e *events) add(s string) { e.mu.Lock(); e.list = append(e.list, s); e.mu.Unlock() }
func (e *events) String() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.list, " | ")
}

// uninstallJob runs an agent_uninstall job on a pretend machine, for a Hub that answers with the given codes.
func uninstallJob(t *testing.T, root bool, logsCode, completeCode int) (ev *events, u *selfUninstall, confLeft bool) {
	defer func(a, b time.Duration) { stopWait, reportFirstWait = a, b }(stopWait, reportFirstWait)
	stopWait, reportFirstWait = 0, time.Millisecond
	oldSlots := slots
	slots = &jobSlots{}
	defer func() { slots = oldSlots }()
	updateMu = sync.Mutex{}
	defer func() { updateMu = sync.Mutex{} }()

	ev = &events{}
	dir := t.TempDir()
	conf := filepath.Join(dir, "etc/asdl/hub-x/agent.conf")
	os.MkdirAll(filepath.Dir(conf), 0755)
	os.WriteFile(conf, []byte("vpn_ip: 10.77.0.2\n"), 0600)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/complete") {
			var res models.JobResult
			json.NewDecoder(r.Body).Decode(&res)
			_, err := os.Stat(conf)
			ev.add("reported " + res.Status + map[bool]string{true: " before", false: " after"}[err == nil] + " removing")
			w.WriteHeader(completeCode)
			return
		}
		w.WriteHeader(logsCode)
	}))
	defer hub.Close()

	u = newSelfUninstall("/etc/asdl/hub-x/agent.conf", func() { ev.add("background stopped") })
	u.root = root
	u.stopTunnel = func() { ev.add("tunnel stopped") }
	u.exit = func(int) { ev.add("exit") }
	u.sys = &uninstall.System{OS: "linux", Root: dir, StopHelper: func(string) {},
		HomeOf: func(string) (string, error) { return dir, nil },
		Run: func(name string, args ...string) (string, error) {
			if args[0] == "stop" {
				if _, err := os.Stat(conf); err == nil {
					ev.add("stopped too early")
				}
				ev.add(name + " " + strings.Join(args, " "))
			}
			return "", nil
		}}
	slots.tryStart()
	runJob(context.Background(), &models.Job{ID: "j1", Type: "agent_uninstall", Command: "exit 1",
		Environment: []string{"ASDL_SSH_PUBLIC_KEY=ssh-rsa AAAAkey", "ASDL_SSH_USER=ada"}},
		nil, client.NewClient(hub.URL, "10.77.0.2"), dashboard.NewRingBuffer(5), nil, u)
	slots.done()
	_, err := os.Stat(conf)
	if err == nil && !slots.tryStart() {
		t.Error("it stays, but takes no more jobs")
	}
	return ev, u, err == nil
}

func TestUninstallJob(t *testing.T) {
	ev, u, left := uninstallJob(t, true, 200, 200)
	if left {
		t.Error("the settings are still there")
	}
	want := "reported completed before removing | background stopped | tunnel stopped | systemctl stop --no-block asdl-agent-hub-x | exit"
	if ev.String() != want {
		t.Errorf("got  %s\nwant %s", ev, want)
	}
	if !u.wait() {
		t.Error("a signal would start the usual goodbye to the Hub")
	}
}

// The Hub cancelled the job, or doesn't know it: nothing may be removed.
func TestUninstallJob_NotWanted(t *testing.T) {
	for name, codes := range map[string][2]int{"cancelled": {409, 200}, "refused": {200, 403}} {
		t.Run(name, func(t *testing.T) {
			ev, u, left := uninstallJob(t, true, codes[0], codes[1])
			if !left || strings.Contains(ev.String(), "stop") || u.wait() {
				t.Errorf("it uninstalled anyway: %s", ev)
			}
			if name == "cancelled" && ev.String() != "" {
				t.Errorf("it reported a job the Hub had cancelled: %s", ev)
			}
		})
	}
}

func TestUninstallJob_NotRoot(t *testing.T) {
	if ev, _, left := uninstallJob(t, false, 200, 200); !left || ev.String() != "reported failed before removing" {
		t.Errorf("%s", ev)
	}
}
