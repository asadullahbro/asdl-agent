package uninstall

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// stopPoll is how often StopService looks whether launchd is done.
var stopPoll = time.Second

// StopService stops the agent, for when something other than the agent itself uninstalls it.
func (p *Plan) StopService() error {
	s, name := p.sys, p.sys.service(p.slug)
	if s.mac() {
		loaded := func() bool { _, err := s.Run("launchctl", "print", "system/"+name); return err == nil }
		if !loaded() {
			return nil
		}
		_, err := s.Run("launchctl", "bootout", "system/"+name)
		for range 30 {
			if !loaded() {
				return nil // whatever bootout said: it also fails when the agent takes a moment to stop
			}
			time.Sleep(stopPoll)
		}
		return fmt.Errorf("the agent did not stop: %w", errors.Join(err, errors.New("launchd still runs "+name)))
	}
	state, err := s.Run("systemctl", "show", "-p", "ActiveState", name)
	if err != nil {
		return err
	}
	if state == "ActiveState=inactive" || state == "ActiveState=failed" {
		return nil
	}
	_, err = s.Run("systemctl", "stop", name)
	return err
}

// StopOwnService stops the service this program runs in, which ends this program. Do it last, after Remove.
func (p *Plan) StopOwnService() error {
	name := p.sys.service(p.slug)
	var err error
	if p.sys.mac() {
		_, err = p.sys.Run("launchctl", "bootout", "system/"+name)
	} else {
		// systemd would wait for this program, which waits for systemctl
		_, err = p.sys.Run("systemctl", "stop", "--no-block", name)
	}
	return err
}

// Remove removes what the plan lists and tells say about each thing. What is gone already is fine, and one
// failure doesn't stop the rest; all of them are in the error. The service must be stopped, or be the caller.
func (p *Plan) Remove(say func(string)) error {
	r := &removal{Plan: p, say: say, errs: append([]error(nil), p.problems...)}
	s := p.sys

	// The service first: from here on nothing starts the agent again, whatever happens to this program.
	unit := s.serviceFile(p.slug)
	if s.mac() {
		r.remove(unit)
	} else {
		if s.exists(unit) {
			r.run("systemctl", "disable", s.service(p.slug))
		}
		r.remove(wants + filepath.Base(unit))
		if r.remove(unit) {
			r.run("systemctl", "daemon-reload")
		}
		_, _ = s.Run("systemctl", "reset-failed", s.service(p.slug)) // older agents end with an error; it fails if there is none
	}

	if p.keys != "" {
		n, err := removeKey(p.keys, p.key)
		if err != nil {
			r.fail(fmt.Errorf("the Hub's SSH key is still in %s: %w", authorizedKeys(p.keys), err))
		} else if n > 0 {
			say("Removed the Hub's SSH key from " + authorizedKeys(p.keys))
		}
	}

	r.link()
	r.remove(program(p.slug))
	r.removeAll(p.workDir())
	if s.mac() {
		r.remove("/var/log/asdl-agent-" + p.slug + ".log")
		r.remove("/var/log/asdl-agent-" + p.slug + ".err")
	}
	r.removeAll(s.configDir(p.slug))
	r.tunnel() // last: whoever does this may be logged in through it
	return errors.Join(r.errs...)
}

type removal struct {
	*Plan
	say  func(string)
	errs []error
}

func (r *removal) fail(err error) { r.errs = append(r.errs, err) }

func (r *removal) run(name string, args ...string) {
	if _, err := r.sys.Run(name, args...); err != nil {
		r.fail(err)
	}
}

// remove reports whether path was there and is gone now.
func (r *removal) remove(path string) bool {
	err := os.Remove(r.sys.at(path))
	if err == nil {
		r.say("Removed " + path)
		return true
	}
	if !errors.Is(err, os.ErrNotExist) {
		r.fail(err)
	}
	return false
}

// removeAll is for the agent's two folders only. If one is a link, only the link goes.
func (r *removal) removeAll(path string) {
	if !r.sys.exists(path) {
		return
	}
	if err := os.RemoveAll(r.sys.at(path)); err != nil {
		r.fail(err)
		return
	}
	r.say("Removed " + path)
}

func (r *removal) link() {
	switch r.linkTo {
	case linkStays:
	case linkGoes:
		r.remove(cliPath)
	default:
		// Beside it and then over it, so the command is never missing
		path := r.sys.at(cliPath)
		tmp := path + ".tmp"
		os.Remove(tmp)
		err := os.Symlink(r.sys.at(r.linkTo), tmp)
		if err == nil {
			err = os.Rename(tmp, path)
		}
		if err != nil {
			r.fail(err)
			return
		}
		r.say(cliPath + " now runs " + r.linkTo)
	}
}

func (r *removal) tunnel() {
	if r.Plan.tunnel == "" {
		return
	}
	s := r.sys
	s.StopHelper(r.Plan.tunnel)
	if s.mac() {
		// wg-quick's tunnel, on Macs added long ago, ends when its socket goes
		name := wgDir + "/" + r.iface + ".name"
		if data, err := os.ReadFile(s.at(name)); err == nil {
			if real := strings.TrimSpace(string(data)); macTunnel.MatchString(real) {
				r.remove(wgDir + "/" + real + ".sock")
			}
			r.remove(name)
		}
	} else {
		// Nodes added long ago run it with wg-quick, which needs the config to take it down
		quick := "wg-quick@" + r.iface
		_, active := s.Run("systemctl", "is-active", quick)
		_, enabled := s.Run("systemctl", "is-enabled", quick)
		if active == nil || enabled == nil {
			r.run("systemctl", "disable", "--now", quick)
		}
		r.remove(wants + quick + ".service") // still there if wg-quick itself was uninstalled
	}
	r.remove(r.Plan.tunnel)
	r.remove(runDir + "/" + r.iface + ".json")
	if !s.mac() {
		r.removeInterface()
	}
}

// removeInterface ends a tunnel in the kernel, which outlives the agent. Never another kind of interface: the
// name comes from a file.
func (r *removal) removeInterface() {
	dev := "/sys/class/net/" + r.iface
	if !r.sys.exists(dev) {
		return
	}
	about, _ := os.ReadFile(r.sys.at(dev + "/uevent"))
	if !strings.Contains(string(about), "DEVTYPE=wireguard\n") && !r.sys.exists(dev+"/tun_flags") {
		r.fail(fmt.Errorf("%s is not a WireGuard interface, so it stays", r.iface))
		return
	}
	if _, err := r.sys.Run("ip", "link", "delete", "dev", r.iface); err != nil {
		if r.sys.exists(dev) {
			r.fail(err)
		}
		return
	}
	r.say("Removed the network interface " + r.iface)
}
