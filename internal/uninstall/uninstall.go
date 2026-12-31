// Package uninstall takes one agent off this machine: what the Hub's installer put here for it, and nothing else.
// It runs as root next to other people's services, so it only touches paths made from the agent's checked name
// and its tunnel's config, and leaves the apps and their data alone.
package uninstall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/asdl/agent/internal/mesh"
)

// System is the machine to uninstall from. Tests use a folder and a stand-in for its commands.
type System struct {
	OS         string // linux or darwin
	Root       string // in front of every path; "" for the real machine
	Run        func(name string, args ...string) (string, error)
	HomeOf     func(user string) (string, error)
	StopHelper func(tunnelConfig string)
}

// This is the machine this program runs on.
func This() *System {
	return &System{OS: runtime.GOOS, Run: command, HomeOf: homeOf, StopHelper: mesh.StopHelper}
}

func command(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute) // systemd gives a service 90 seconds to stop
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		return text, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, text)
	}
	return text, nil
}

func homeOf(name string) (string, error) {
	home := ""
	u, err := user.Lookup(name)
	if err == nil {
		home = u.HomeDir
	} else if out, e := command("getent", "passwd", "--", name); e == nil { // users who aren't in /etc/passwd
		if f := strings.Split(out, ":"); len(f) > 5 {
			home, err = f[5], nil
		}
	}
	if err == nil && !filepath.IsAbs(home) {
		err = fmt.Errorf("user %q has no home folder", name)
	}
	return home, err
}

const (
	binDir  = "/usr/local/bin"
	cliPath = binDir + "/asdl-agent" // the command, usually a link to one agent's program
	runDir  = "/var/run/asdl-tunnel"
	wgDir   = "/var/run/wireguard"
	wants   = "/etc/systemd/system/multi-user.target.wants/"
)

// Every path is made from these two, so they can't hold a slash or be "..".
var (
	validSlug  = regexp.MustCompile(`^[a-z0-9-]+$`)
	validIface = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.=+-]{0,14}$`)
	macTunnel  = regexp.MustCompile(`^utun[0-9]+$`)
)

func (s *System) at(path string) string { return filepath.Join(s.Root, path) }
func (s *System) mac() bool             { return s.OS == "darwin" }

func (s *System) configRoot() string {
	if s.mac() {
		return "/usr/local/etc/asdl"
	}
	return "/etc/asdl"
}

func (s *System) configDir(slug string) string { return s.configRoot() + "/" + slug }

// service is what systemd or launchd calls the agent.
func (s *System) service(slug string) string {
	if s.mac() {
		return "website.asdl.agent." + slug
	}
	return "asdl-agent-" + slug
}

func (s *System) serviceFile(slug string) string {
	if s.mac() {
		return "/Library/LaunchDaemons/" + s.service(slug) + ".plist"
	}
	return "/etc/systemd/system/" + s.service(slug) + ".service"
}

func program(slug string) string { return binDir + "/asdl-agent-" + slug }

func (s *System) exists(path string) bool {
	_, err := os.Lstat(s.at(path))
	return err == nil
}

// Installed names the agents on this machine, one per Hub.
func (s *System) Installed() []string {
	entries, _ := os.ReadDir(s.at(s.configRoot()))
	var slugs []string
	for _, e := range entries {
		if e.IsDir() && validSlug.MatchString(e.Name()) {
			slugs = append(slugs, e.Name())
		}
	}
	return slugs
}

// Choose picks the agent called hub, or the only one when hub is empty.
func (s *System) Choose(hub string) (string, error) {
	all := s.Installed()
	if hub != "" {
		if !validSlug.MatchString(hub) {
			return "", fmt.Errorf("%q is not the name of an agent", hub)
		}
		// Not only those with a config: an uninstall that was cut off may have left the rest
		if s.exists(s.configDir(hub)) || s.exists(s.serviceFile(hub)) || s.exists(program(hub)) {
			return hub, nil
		}
		if len(all) == 0 {
			return "", fmt.Errorf("no agent for %q is installed here", hub)
		}
		return "", fmt.Errorf("no agent for %q is installed here, only: %s", hub, strings.Join(all, ", "))
	}
	switch len(all) {
	case 0:
		return "", fmt.Errorf("no agent is installed here (nothing in %s)", s.configRoot())
	case 1:
		return all[0], nil
	}
	return "", fmt.Errorf("this machine has agents for several Hubs (%s); pick one with --hub", strings.Join(all, ", "))
}

// SlugOf is the name of the agent that runs with the config at path.
func (s *System) SlugOf(path string) (string, error) {
	slug := filepath.Base(filepath.Dir(path))
	if !validSlug.MatchString(slug) || filepath.Clean(path) != s.configDir(slug)+"/agent.conf" {
		return "", fmt.Errorf("this agent runs with %s, so the Hub's installer didn't install it", path)
	}
	return slug, nil
}

type settings struct {
	HubURL  string `yaml:"hub_url"`
	VPNIP   string `yaml:"vpn_ip"`
	Tunnel  string `yaml:"tunnel"`
	WorkDir string `yaml:"work_dir"`
}

func (s *System) settings(slug string) (c settings, err error) {
	data, err := os.ReadFile(s.at(s.configDir(slug) + "/agent.conf"))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err == nil {
		err = yaml.Unmarshal(data, &c)
	}
	return c, err
}

// Plan is what uninstalling one agent removes. Making it changes nothing.
type Plan struct {
	sys  *System
	slug string
	conf settings

	tunnel string // the tunnel's WireGuard config; "" leaves the network alone
	iface  string

	key    SSHKey
	keys   string // home folder of key.User; "" leaves authorized_keys alone
	linkTo string // what to do with cliPath: one of the below, or the program to point it at

	notes    []string // what stays for a reason, or needs a look by hand
	problems []error  // what can't be removed; the rest is
}

const (
	linkStays = ""
	linkGoes  = "-"
)

// Plan works out what belongs to the agent called slug. The Hub sends its SSH key along with the job; without
// it (nil), the installer's copy is used.
func (s *System) Plan(slug string, key *SSHKey) (*Plan, error) {
	if s.OS != "linux" && s.OS != "darwin" {
		return nil, fmt.Errorf("uninstalling works on Linux and macOS only")
	}
	if !validSlug.MatchString(slug) {
		return nil, fmt.Errorf("%q is not the name of an agent", slug)
	}
	p := &Plan{sys: s, slug: slug}
	var err error
	if p.conf, err = s.settings(slug); err != nil {
		p.problems = append(p.problems, fmt.Errorf("can't tell which tunnel is this agent's, so it stays: %w", err))
	} else {
		p.findTunnel()
	}
	p.findKey(key)
	p.findLink()
	if d := p.conf.WorkDir; d != "" && filepath.Clean(d) != p.workDir() {
		p.notes = append(p.notes, d+", the work_dir someone set for this agent")
	}
	return p, nil
}

func (p *Plan) workDir() string { return "/tmp/asdl-" + p.slug }

func (p *Plan) others() []string {
	return slices.DeleteFunc(p.sys.Installed(), func(o string) bool { return o == p.slug })
}

// tunnelConfig is the WireGuard config an agent's settings lead to; "" if there is none.
func (s *System) tunnelConfig(c settings) string {
	if c.Tunnel != "" {
		return filepath.Clean(c.Tunnel)
	}
	if c.VPNIP == "" {
		return ""
	}
	dirs := make([]string, len(mesh.ConfigDirs))
	for i, d := range mesh.ConfigDirs {
		dirs[i] = s.at(d)
	}
	return strings.TrimPrefix(mesh.FindConfig(c.VPNIP, dirs), s.Root)
}

// findTunnel decides on the tunnel. It must be the one the installer made: this machine may have others.
func (p *Plan) findTunnel() {
	path := p.sys.tunnelConfig(p.conf)
	if path == "" {
		p.notes = append(p.notes, "its tunnel, if there still is one: its settings don't lead to a WireGuard config")
		return
	}
	iface, isConf := strings.CutSuffix(filepath.Base(path), ".conf")
	if !isConf || !validIface.MatchString(iface) || !slices.Contains(mesh.ConfigDirs, filepath.Dir(path)) {
		p.problems = append(p.problems, fmt.Errorf("the tunnel %s isn't where the installer puts them, so it stays", path))
		return
	}
	for _, o := range p.others() {
		if c, err := p.sys.settings(o); err == nil && p.sys.tunnelConfig(c) == path {
			p.notes = append(p.notes, fmt.Sprintf("the tunnel %s: the agent for %s uses it too", path, o))
			return
		}
	}
	data, err := os.ReadFile(p.sys.at(path))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		p.problems = append(p.problems, err)
		return
	}
	if err == nil {
		c, err := mesh.ParseConfig(string(data))
		switch {
		case err != nil:
			p.problems = append(p.problems, fmt.Errorf("can't tell if %s is this agent's tunnel, so it stays: %w", path, err))
			return
		case c.Address.Addr().String() != p.conf.VPNIP:
			p.problems = append(p.problems, fmt.Errorf("%s has the address %s and not this agent's (%s), so it stays", path, c.Address.Addr(), p.conf.VPNIP))
			return
		case strings.Count(strings.ToLower(string(data)), "[peer]") != 1:
			// The Hub's own end of the network, when an agent runs on the Hub's server
			p.notes = append(p.notes, "the tunnel "+path+": it connects more than this agent")
			return
		}
	}
	p.tunnel, p.iface = path, iface
}

func (p *Plan) findKey(given *SSHKey) {
	saved := p.sys.configDir(p.slug) + "/hub-ssh-key"
	if given == nil || given.PublicKey == "" || given.User == "" {
		given = nil
		if data, err := os.ReadFile(p.sys.at(saved)); err == nil {
			who, key, _ := strings.Cut(string(data), "\n")
			key, _, _ = strings.Cut(key, "\n")
			given = &SSHKey{User: strings.TrimSpace(who), PublicKey: strings.TrimSpace(key)}
		}
	}
	if given == nil {
		p.notes = append(p.notes, "the Hub's SSH key, which this agent has no copy of. Look for it in ~/.ssh/authorized_keys of the user "+
			"who installed the agent"+guessUser()+": a line that starts with ssh-rsa and usually has no name at its end")
		return
	}
	if given.PublicKey == "" {
		return // the Hub gave the installer none
	}
	if given.blob() == "" {
		p.problems = append(p.problems, fmt.Errorf("the copy of the Hub's SSH key is damaged: look for the key in ~%s/.ssh/authorized_keys", given.User))
		return
	}
	home, err := p.sys.HomeOf(given.User)
	if err != nil {
		p.problems = append(p.problems, fmt.Errorf("can't find the authorized_keys with the Hub's SSH key: %w", err))
		return
	}
	p.key, p.keys = *given, home
}

func guessUser() string {
	if u := os.Getenv("SUDO_USER"); u != "" && u != "root" {
		return " (maybe " + u + ")"
	}
	return ""
}

// findLink decides on the asdl-agent command, which may run this agent's program or another's.
func (p *Plan) findLink() {
	s, mine := p.sys, p.sys.at(program(p.slug))
	fi, err := os.Lstat(s.at(cliPath))
	if err != nil {
		return
	}
	next := linkGoes
	for _, o := range p.others() {
		if fi, err := os.Stat(s.at(program(o))); err == nil && fi.Mode().IsRegular() && fi.Mode()&0111 != 0 {
			next = program(o)
			break
		}
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		// Agents installed long ago keep a copy there instead of a link. Another agent looks after it from now on.
		if next == linkGoes {
			if sameContent(s.at(cliPath), mine) {
				p.linkTo = linkGoes
			} else {
				p.notes = append(p.notes, cliPath+", which is not this agent's program")
			}
		}
		return
	}
	target, err := os.Readlink(s.at(cliPath))
	if err != nil {
		return
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(s.at(binDir), target)
	}
	if filepath.Clean(target) == mine || sameFile(target, mine) {
		p.linkTo = next
	}
}

func sameFile(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}

func sameContent(a, b string) bool {
	da, errA := os.ReadFile(a)
	db, errB := os.ReadFile(b)
	return errA == nil && errB == nil && bytes.Equal(da, db)
}

// Describe says what goes and what stays, for the person who has to agree to it.
func (p *Plan) Describe() string {
	var b strings.Builder
	s := p.sys
	fmt.Fprintf(&b, "Uninstalling the agent %s", p.slug)
	if p.conf.HubURL != "" {
		fmt.Fprintf(&b, " (Hub %s)", p.conf.HubURL)
	}
	b.WriteString(" removes:\n")
	line := func(format string, a ...any) { fmt.Fprintf(&b, "  - "+format+"\n", a...) }
	line("its service: %s", s.serviceFile(p.slug))
	line("its program: %s", program(p.slug))
	switch p.linkTo {
	case linkStays:
	case linkGoes:
		line("the asdl-agent command: %s", cliPath)
	default:
		line("%s's link to it, which then runs %s", cliPath, p.linkTo)
	}
	line("its settings and files: %s, %s", s.configDir(p.slug), p.workDir())
	if s.mac() {
		line("its logs: /var/log/asdl-agent-%s.log and .err", p.slug)
	}
	if p.tunnel != "" {
		line("its tunnel to the Hub: %s and the network interface it makes", p.tunnel)
	}
	if p.keys != "" {
		line("the Hub's SSH key from %s", authorizedKeys(p.keys))
	}
	b.WriteString("\n" + p.Stays())
	for _, err := range p.problems {
		fmt.Fprintf(&b, "\nProblem: %v\n", err)
	}
	return b.String()
}

// Stays says what is left on the machine.
func (p *Plan) Stays() string {
	var b strings.Builder
	data := "/var/lib/asdl"
	if p.sys.mac() {
		data = "/Users/Shared/asdl"
	}
	fmt.Fprintf(&b, "These stay:\n  - the apps' containers, which keep running, and their data in %s\n", data)
	b.WriteString("  - Docker and the SSH server\n")
	for _, n := range p.notes {
		b.WriteString("  - " + n + "\n")
	}
	return b.String()
}
