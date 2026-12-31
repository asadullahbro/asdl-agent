//go:build linux || darwin

package uninstall

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	slug  = "hub-example-com"
	iface = "asdl-hub-exampl"
	blob  = "AAAAB3NzaC1yc2EAAAADAQABAAABAQ"
)

// machine is a folder with agents installed in it, and a stand-in for systemctl, launchctl and ip.
type machine struct {
	*System
	t     *testing.T
	home  string
	calls []string
	units map[string]bool // running services
	fail  string          // a command that fails
}

func newMachine(t *testing.T, goos string) *machine {
	m := &machine{t: t, home: t.TempDir(), units: map[string]bool{}}
	m.System = &System{OS: goos, Root: t.TempDir(), StopHelper: func(string) {}}
	m.HomeOf = func(u string) (string, error) {
		if u != "ada" {
			return "", errors.New("unknown user " + u)
		}
		return m.home, nil
	}
	m.Run = func(name string, args ...string) (string, error) {
		call := name + " " + strings.Join(args, " ")
		m.calls = append(m.calls, call)
		unit := args[len(args)-1]
		if m.fail != "" && strings.HasPrefix(call, m.fail) {
			return "", errors.New(call + " failed")
		}
		switch {
		case strings.HasPrefix(call, "systemctl show"):
			if m.units[unit] {
				return "ActiveState=active", nil
			}
			return "ActiveState=inactive", nil
		case strings.HasPrefix(call, "systemctl is-"), strings.HasPrefix(call, "launchctl print"):
			if !m.units[unit] {
				return "", errors.New("no")
			}
		case strings.HasPrefix(call, "systemctl stop"), strings.HasPrefix(call, "systemctl disable --now"), strings.HasPrefix(call, "launchctl bootout"):
			delete(m.units, unit)
		case strings.HasPrefix(call, "ip link delete"):
			return "", os.RemoveAll(m.at("/sys/class/net/" + unit))
		}
		return "", nil
	}
	return m
}

func (m *machine) write(path, text string, mode os.FileMode) {
	m.t.Helper()
	p := m.at(path)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), mode); err != nil {
		m.t.Fatal(err)
	}
}

func wgConf(ip string) string {
	key := strings.Repeat("A", 42) + "E="
	return "[Interface]\nPrivateKey = " + key + "\nAddress = " + ip + "/24\n\n[Peer]\nPublicKey = " + key +
		"\nEndpoint = hub.example.com:51820\nAllowedIPs = 10.77.0.0/24\n"
}

// install puts an agent on the machine the way the Hub's installer does.
func (m *machine) install(slug, iface, ip string, tunnelLine bool) {
	wg := "/etc/wireguard/"
	if m.mac() {
		wg = "/usr/local/etc/wireguard/"
	}
	conf := "hub_url: http://10.77.0.1:8080\nvpn_ip: " + ip + "\nwork_dir: /tmp/asdl-" + slug + "\ninterval: 30s\n"
	if tunnelLine {
		conf += "tunnel: " + wg + iface + ".conf\n"
	}
	m.write(m.configDir(slug)+"/agent.conf", conf, 0600)
	m.write(m.configDir(slug)+"/agent-state.json", "{}", 0644)
	m.write(m.configDir(slug)+"/hub-ssh-key", "ada\nssh-rsa "+blob+"\n", 0600)
	m.write(wg+iface+".conf", wgConf(ip), 0600)
	m.write(m.serviceFile(slug), "x", 0644)
	m.write(program(slug), "program of "+slug, 0755)
	m.write("/tmp/asdl-"+slug+"/job/script", "x", 0644)
	m.write(runDir+"/"+iface+".json", "{}", 0644)
	if m.mac() {
		m.write("/var/log/asdl-agent-"+slug+".log", "x", 0644)
		m.write("/var/log/asdl-agent-"+slug+".err", "x", 0644)
		m.units["system/"+m.service(slug)] = true
	} else {
		m.write(wants+"asdl-agent-"+slug+".service", "x", 0644)
		m.write("/sys/class/net/"+iface+"/uevent", "DEVTYPE=wireguard\nINTERFACE="+iface+"\n", 0644)
		m.units[m.service(slug)] = true
	}
}

func (m *machine) link(slug string) {
	if err := os.Symlink(m.at(program(slug)), m.at(cliPath)); err != nil {
		m.t.Fatal(err)
	}
}

// files lists everything on the machine but folders.
func (m *machine) files() []string {
	var out []string
	filepath.WalkDir(m.Root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, strings.TrimPrefix(p, m.Root))
		}
		return nil
	})
	return out
}

func (m *machine) uninstall(slug string) error {
	m.t.Helper()
	p, err := m.Plan(slug, nil)
	if err != nil {
		m.t.Fatal(err)
	}
	return errors.Join(p.StopService(), p.Remove(func(string) {}))
}

func (m *machine) want(files ...string) {
	m.t.Helper()
	slices.Sort(files)
	if got := m.files(); !slices.Equal(got, files) {
		m.t.Errorf("left\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(files, "\n  "))
	}
}

func (m *machine) called(call string) int { return slices.Index(m.calls, call) }

func TestRemovesTheAgentAndNothingElse(t *testing.T) {
	stopPoll = time.Millisecond
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			m := newMachine(t, goos)
			m.install(slug, iface, "10.77.0.2", true)
			m.link(slug)
			others := []string{
				"/var/lib/asdl/plugins/redis/data", "/Users/Shared/asdl/f", "/etc/wireguard/wg0.conf", "/etc/asdl.conf",
				"/usr/local/bin/asdl-hub", "/etc/systemd/system/postfix.service", "/tmp/asdl-other/f", "/var/run/wireguard/utun3.sock",
				"/sys/class/net/wg0/uevent",
			}
			for _, f := range others {
				m.write(f, "keep", 0644)
			}
			if err := m.uninstall(slug); err != nil {
				t.Fatal(err)
			}
			m.want(others...)
			if len(m.units) != 0 {
				t.Errorf("still running: %v", m.units)
			}
			// Again: nothing is there any more, and that is fine
			if err := m.uninstall(slug); err != nil {
				t.Errorf("the second time: %v", err)
			}
			m.want(others...)
		})
	}
}

func TestStopsBeforeRemoving(t *testing.T) {
	m := newMachine(t, "linux")
	m.install(slug, iface, "10.77.0.2", true)
	if err := m.uninstall(slug); err != nil {
		t.Fatal(err)
	}
	stop, disable, reload := m.called("systemctl stop asdl-agent-"+slug), m.called("systemctl disable asdl-agent-"+slug), m.called("systemctl daemon-reload")
	if stop < 0 || disable < stop || reload < disable {
		t.Errorf("wrong order: %q", m.calls)
	}
}

func TestOwnServiceStopsWithoutWaiting(t *testing.T) {
	for goos, want := range map[string]string{
		"linux":  "systemctl stop --no-block asdl-agent-" + slug,
		"darwin": "launchctl bootout system/website.asdl.agent." + slug,
	} {
		m := newMachine(t, goos)
		m.install(slug, iface, "10.77.0.2", true)
		p, _ := m.Plan(slug, nil)
		if err := p.Remove(func(string) {}); err != nil {
			t.Fatal(err)
		}
		if len(m.units) != 1 {
			t.Errorf("%s: Remove stopped the service it runs in: %q", goos, m.calls)
		}
		if err := p.StopOwnService(); err != nil || m.calls[len(m.calls)-1] != want {
			t.Errorf("%s: %v, %q", goos, err, m.calls)
		}
	}
}

func TestSeveralHubs(t *testing.T) {
	m := newMachine(t, "linux")
	m.install(slug, iface, "10.77.0.2", true)
	m.install("hub-two", "asdl-hub-two", "10.88.0.2", true)
	m.link(slug)

	if _, err := m.Choose(""); err == nil || !strings.Contains(err.Error(), slug+", hub-two") {
		t.Errorf("it chose, or doesn't name them: %v", err)
	}
	if _, err := m.Choose("hub-three"); err == nil {
		t.Error("it chose an agent that isn't there")
	}
	if got, err := m.Choose("hub-two"); got != "hub-two" || err != nil {
		t.Errorf("%q, %v", got, err)
	}
	if err := m.uninstall(slug); err != nil {
		t.Fatal(err)
	}
	if to, _ := os.Readlink(m.at(cliPath)); to != m.at(program("hub-two")) {
		t.Errorf("asdl-agent runs %q", to)
	}
	m.want(cliPath, program("hub-two"), "/etc/asdl/hub-two/agent.conf", "/etc/asdl/hub-two/agent-state.json", "/etc/asdl/hub-two/hub-ssh-key",
		"/etc/wireguard/asdl-hub-two.conf", m.serviceFile("hub-two"), wants+"asdl-agent-hub-two.service", "/tmp/asdl-hub-two/job/script",
		runDir+"/asdl-hub-two.json", "/sys/class/net/asdl-hub-two/uevent")
	if got, err := m.Choose(""); got != "hub-two" || err != nil {
		t.Errorf("%q, %v", got, err)
	}
}

func TestCommandLink(t *testing.T) {
	setup := func() *machine {
		m := newMachine(t, "linux")
		m.install(slug, iface, "10.77.0.2", true)
		return m
	}
	t.Run("another agent's", func(t *testing.T) {
		m := setup()
		m.install("hub-two", "asdl-hub-two", "10.88.0.2", true)
		m.link("hub-two")
		if err := m.uninstall(slug); err != nil {
			t.Fatal(err)
		}
		if to, _ := os.Readlink(m.at(cliPath)); to != m.at(program("hub-two")) {
			t.Errorf("asdl-agent runs %q", to)
		}
	})
	t.Run("the other agent's program is missing", func(t *testing.T) {
		m := setup()
		m.write("/etc/asdl/hub-two/agent.conf", "vpn_ip: 10.88.0.2\n", 0600)
		m.link(slug)
		if err := m.uninstall(slug); err != nil {
			t.Fatal(err)
		}
		if m.exists(cliPath) {
			t.Error("the link stayed")
		}
	})
	t.Run("a dangling link to this agent", func(t *testing.T) {
		m := setup()
		m.link(slug)
		os.Remove(m.at(program(slug)))
		if err := m.uninstall(slug); err != nil {
			t.Fatal(err)
		}
		if m.exists(cliPath) {
			t.Error("the link stayed")
		}
	})
	t.Run("a copy of this agent", func(t *testing.T) {
		m := setup()
		m.write(cliPath, "program of "+slug, 0755)
		if err := m.uninstall(slug); err != nil {
			t.Fatal(err)
		}
		if m.exists(cliPath) {
			t.Error("the copy stayed")
		}
	})
	t.Run("some other program", func(t *testing.T) {
		m := setup()
		m.write(cliPath, "mine", 0755)
		if err := m.uninstall(slug); err != nil {
			t.Fatal(err)
		}
		if !m.exists(cliPath) {
			t.Error("someone's own program was removed")
		}
	})
}

func TestNodesWithWgQuick(t *testing.T) {
	m := newMachine(t, "linux")
	m.install(slug, iface, "10.77.0.2", false)
	m.units["wg-quick@"+iface] = true
	m.write(wants+"wg-quick@"+iface+".service", "x", 0644)
	confThere := false
	run := m.Run
	m.Run = func(name string, args ...string) (string, error) {
		if slices.Contains(args, "--now") {
			confThere = m.exists("/etc/wireguard/" + iface + ".conf")
		}
		return run(name, args...)
	}
	if err := m.uninstall(slug); err != nil {
		t.Fatal(err)
	}
	m.want()
	if len(m.units) != 0 || !confThere {
		t.Errorf("units %v; wg-quick had its config when it stopped: %v", m.units, confThere)
	}

	mac := newMachine(t, "darwin")
	mac.install(slug, iface, "10.77.0.2", false)
	mac.write(wgDir+"/"+iface+".name", "utun7\n", 0644)
	mac.write(wgDir+"/utun7.sock", "", 0644)
	mac.write(wgDir+"/utun8.sock", "", 0644)
	if err := mac.uninstall(slug); err != nil {
		t.Fatal(err)
	}
	mac.want(wgDir + "/utun8.sock")
}

// A tunnel that isn't surely this agent's stays.
func TestOtherTunnelsStay(t *testing.T) {
	const wg0 = "/etc/wireguard/wg0.conf"
	for name, c := range map[string]struct {
		conf, wg string
		failure  bool
	}{
		"another address":        {"vpn_ip: 10.77.0.2\ntunnel: " + wg0, wgConf("10.99.0.1"), true},
		"no address":             {"tunnel: " + wg0, wgConf("10.99.0.1"), true},
		"unreadable":             {"vpn_ip: 10.77.0.2\ntunnel: " + wg0, "garbage", true},
		"the Hub's own end":      {"vpn_ip: 10.77.0.1\ntunnel: " + wg0, wgConf("10.77.0.1") + "\n[Peer]\nPublicKey = " + strings.Repeat("B", 42) + "E=\nAllowedIPs = 10.77.0.9/32\n", false},
		"the Hub's own, by IP":   {"vpn_ip: 10.77.0.1", wgConf("10.77.0.1") + "\n[Peer]\nPublicKey = " + strings.Repeat("B", 42) + "E=\nAllowedIPs = 10.77.0.9/32\n", false},
		"outside the folder":     {"vpn_ip: 10.77.0.2\ntunnel: /etc/wireguard/../wireguard/x/wg0.conf", wgConf("10.99.0.1"), true},
		"not a config":           {"vpn_ip: 10.77.0.2\ntunnel: /etc/wireguard", wgConf("10.99.0.1"), true},
		"broken agent.conf":      {"vpn_ip: [", wgConf("10.99.0.1"), true},
		"no config in agreement": {"vpn_ip: 10.77.0.2", wgConf("10.99.0.1"), false},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMachine(t, "linux")
			m.write("/etc/asdl/"+slug+"/agent.conf", c.conf+"\n", 0600)
			m.write(wg0, c.wg, 0600)
			m.write("/sys/class/net/wg0/uevent", "DEVTYPE=wireguard\n", 0644)
			err := m.uninstall(slug)
			if (err != nil) != c.failure {
				t.Errorf("error: %v", err)
			}
			m.want(wg0, "/sys/class/net/wg0/uevent")
		})
	}
	t.Run("not WireGuard", func(t *testing.T) {
		m := newMachine(t, "linux")
		m.write("/etc/asdl/"+slug+"/agent.conf", "vpn_ip: 10.77.0.2\ntunnel: /etc/wireguard/eth0.conf\n", 0600)
		m.write("/sys/class/net/eth0/uevent", "INTERFACE=eth0\n", 0644)
		if m.uninstall(slug) == nil {
			t.Error("no error")
		}
		m.want("/sys/class/net/eth0/uevent")
	})
	t.Run("shared with another agent", func(t *testing.T) {
		m := newMachine(t, "linux")
		m.install(slug, iface, "10.77.0.2", true)
		m.install("hub-two", iface, "10.77.0.2", true)
		if err := m.uninstall(slug); err != nil {
			t.Fatal(err)
		}
		if !m.exists("/etc/wireguard/"+iface+".conf") || !m.exists("/sys/class/net/"+iface) {
			t.Error("the other agent lost its tunnel")
		}
	})
}

func TestOneFailureDoesNotStopTheRest(t *testing.T) {
	m := newMachine(t, "linux")
	m.install(slug, iface, "10.77.0.2", true)
	m.fail = "systemctl"
	err := m.uninstall(slug)
	if err == nil || !strings.Contains(err.Error(), "disable") {
		t.Errorf("error: %v", err)
	}
	m.want()

	m = newMachine(t, "linux")
	m.install(slug, iface, "10.77.0.2", true)
	os.Remove(m.at(program(slug)))
	m.write(program(slug)+"/in-the-way", "x", 0644) // a folder that os.Remove refuses
	if m.uninstall(slug) == nil {
		t.Error("no error")
	}
	m.want(program(slug) + "/in-the-way")
}

func TestBadNames(t *testing.T) {
	m := newMachine(t, "linux")
	m.install(slug, iface, "10.77.0.2", true)
	before := m.files()
	for _, bad := range []string{"..", ".", "", "a/b", "../../etc", "Hub", "hub_x", "hub example", "*", "hub\n"} {
		if _, err := m.Plan(bad, nil); err == nil {
			t.Errorf("%q was accepted", bad)
		}
		if bad != "" {
			if _, err := m.Choose(bad); err == nil {
				t.Errorf("--hub %q was accepted", bad)
			}
		}
	}
	for _, bad := range []string{"/etc/asdl/agent.conf", "agent.conf", "/etc/asdl/../asdl/x/other.conf", "/home/ada/" + slug + "/agent.conf"} {
		if got, err := m.SlugOf(bad); err == nil {
			t.Errorf("%s is the agent %q", bad, got)
		}
	}
	if got, err := m.SlugOf("/etc/asdl/" + slug + "/agent.conf"); got != slug || err != nil {
		t.Errorf("%q, %v", got, err)
	}
	if !slices.Equal(before, m.files()) {
		t.Error("something changed")
	}
	if _, err := newMachine(t, "linux").Choose(""); err == nil {
		t.Error("it chose an agent on an empty machine")
	}
	if _, err := newMachine(t, "windows").Plan(slug, nil); err == nil {
		t.Error("it plans on Windows")
	}
}

// Folders that are links: only the link goes.
func TestLinkedFolders(t *testing.T) {
	m := newMachine(t, "linux")
	m.write("/etc/asdl/"+slug+"/agent.conf", "", 0600)
	m.write("/srv/precious", "x", 0644)
	os.MkdirAll(m.at("/tmp"), 0755)
	os.Symlink(m.at("/srv"), m.at("/tmp/asdl-"+slug))
	if err := m.uninstall(slug); err != nil {
		t.Fatal(err)
	}
	m.want("/srv/precious")
}

func TestDescribe(t *testing.T) {
	for goos, data := range map[string]string{"linux": "/var/lib/asdl", "darwin": "/Users/Shared/asdl"} {
		m := newMachine(t, goos)
		m.install(slug, iface, "10.77.0.2", true)
		m.link(slug)
		p, _ := m.Plan(slug, nil)
		text := p.Describe()
		for _, want := range []string{m.serviceFile(slug), program(slug), cliPath, m.configDir(slug), iface + ".conf", authorizedKeys(m.home), data} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: no %s in\n%s", goos, want, text)
			}
		}
	}
	// An older node has no copy of the key
	m := newMachine(t, "linux")
	m.install(slug, iface, "10.77.0.2", true)
	os.Remove(m.at("/etc/asdl/" + slug + "/hub-ssh-key"))
	p, _ := m.Plan(slug, nil)
	if text := p.Stays(); !strings.Contains(text, "~/.ssh/authorized_keys") {
		t.Errorf("it doesn't say where to look:\n%s", text)
	}
	if err := p.Remove(func(string) {}); err != nil {
		t.Error(err)
	}
}

func TestAuthorizedKeys(t *testing.T) {
	hub := "ssh-rsa " + blob
	keep := []string{
		"# ssh-rsa " + blob + " a comment",
		"",
		"ssh-rsa " + blob + "x longer",
		"ssh-rsa " + blob[:len(blob)-1] + " shorter",
		`command="echo ssh-rsa ` + blob + `" ssh-ed25519 AAAAC3mine me@home`,
		`command="say \"ssh-rsa ` + blob + ` \"" ssh-ed25519 AAAAC3mine me@home`,
		"ssh-ed25519 AAAAC3mine ssh-rsa " + blob,
		"  \tssh-ed25519   AAAAC3mine\twith spaces  \r",
		"not a key at all \xff\xfe",
	}
	drop := []string{hub, hub + " asdl-hub", "  " + hub + "\r", `from="10.0.0.1",command="a b" ` + hub + " x"}
	var all, want string
	for i, k := range keep {
		all += k + "\n" + drop[i%len(drop)] + "\n"
		want += k + "\n"
	}
	all += "ssh-ed25519 AAAAlast no line end"
	want += "ssh-ed25519 AAAAlast no line end"

	home := t.TempDir()
	file := authorizedKeys(home)
	os.Mkdir(filepath.Dir(file), 0700)
	os.WriteFile(file, []byte(all), 0600)
	os.Chmod(file, 0640)
	n, err := removeKey(home, SSHKey{"ada", hub})
	if err != nil || n != len(keep) {
		t.Fatalf("removed %d, %v", n, err)
	}
	if got, _ := os.ReadFile(file); string(got) != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0640 {
		t.Errorf("mode %v", fi.Mode())
	}
	before, _ := os.Stat(file)
	if n, err := removeKey(home, SSHKey{"ada", hub}); n != 0 || err != nil {
		t.Errorf("the second time: %d, %v", n, err)
	}
	if after, _ := os.Stat(file); !os.SameFile(before, after) {
		t.Error("it wrote the file again for nothing")
	}
	if left, _ := os.ReadDir(filepath.Dir(file)); len(left) != 1 {
		t.Errorf("left %v", left)
	}
	if n, err := removeKey(t.TempDir(), SSHKey{"ada", hub}); n != 0 || err != nil {
		t.Errorf("without a .ssh folder: %d, %v", n, err)
	}
}

func TestAuthorizedKeysLinks(t *testing.T) {
	hub := "ssh-rsa " + blob
	dir := t.TempDir()
	victim := filepath.Join(dir, "authorized_keys")
	os.WriteFile(victim, []byte(hub+"\n"), 0600)
	check := func(what, home string) {
		if _, err := removeKey(home, SSHKey{"ada", hub}); err == nil {
			t.Errorf("%s: no error", what)
		}
		if got, _ := os.ReadFile(victim); string(got) != hub+"\n" {
			t.Errorf("%s: another file was changed", what)
		}
	}
	home := t.TempDir()
	os.Mkdir(home+"/.ssh", 0700)
	os.Symlink(victim, home+"/.ssh/authorized_keys")
	check("a linked file", home)

	home = t.TempDir()
	os.Symlink(dir, home+"/.ssh")
	check("a linked folder", home)

	home = t.TempDir()
	os.MkdirAll(home+"/.ssh/authorized_keys", 0700)
	check("a folder", home)
}

func TestWhichKey(t *testing.T) {
	for i, c := range []struct {
		given   *SSHKey
		saved   string
		removed bool
		failure bool
	}{
		{&SSHKey{"ada", "ssh-rsa " + blob}, "", true, false},
		{nil, "ada\nssh-rsa " + blob + "\n", true, false},
		{&SSHKey{"", ""}, "ada\nssh-rsa " + blob + "\n", true, false}, // the Hub has none: the saved one
		{nil, "", false, false},
		{nil, "ada\n\n", false, false},
		{nil, "ada\nnonsense\n", false, true},
		{&SSHKey{"bob", "ssh-rsa " + blob}, "", false, true},
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			m := newMachine(t, "linux")
			m.write("/etc/asdl/"+slug+"/agent.conf", "", 0600)
			if c.saved != "" {
				m.write("/etc/asdl/"+slug+"/hub-ssh-key", c.saved, 0600)
			}
			os.Mkdir(m.home+"/.ssh", 0700)
			os.WriteFile(authorizedKeys(m.home), []byte("ssh-rsa "+blob+"\n"), 0600)
			p, err := m.Plan(slug, c.given)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Remove(func(string) {}); (err != nil) != c.failure {
				t.Errorf("error: %v", err)
			}
			if got, _ := os.ReadFile(authorizedKeys(m.home)); (len(got) == 0) != c.removed {
				t.Errorf("the file has %q", got)
			}
		})
	}
}
