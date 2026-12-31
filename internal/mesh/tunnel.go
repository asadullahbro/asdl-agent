//go:build linux || darwin

package mesh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/ipc"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

const (
	mtu        = 1420
	checkEvery = 5 * time.Second
	// WireGuard renews its handshake every two minutes while there is traffic, and keepalives are traffic.
	staleAfter = 3 * time.Minute
	redialGap  = 30 * time.Second
)

// Run keeps the tunnel of the config at path up until ctx ends. A tunnel in the kernel stays when it returns.
func Run(ctx context.Context, path string) error {
	cfg, err := loadConfig(path)
	if err != nil {
		return err
	}
	name := strings.TrimSuffix(filepath.Base(path), ".conf")
	l, err := openLink(name, cfg)
	if err != nil {
		return err
	}
	defer l.close()
	if !l.adopted {
		if err := l.setAddress(cfg); err != nil {
			return err
		}
		if err := configure(l.iface, cfg); err != nil {
			return err
		}
	}
	forget := remember(name, l.dev != nil)
	defer forget()
	log.Printf("Tunnel %s is up on %s (%s), address %s", name, l.iface, l.kind(), cfg.Address)

	started, lastDial, dialed := time.Now(), time.Time{}, ""
	tick := time.NewTicker(checkEvery)
	defer tick.Stop()
	for {
		p, err := hubPeer(l.iface)
		if err != nil {
			return err // the interface is gone: the agent starts this over
		}
		if InterfaceWith(cfg.Address.Addr().String()) != l.iface {
			log.Printf("The address %s went missing, adding it again", cfg.Address)
			if err := l.setAddress(cfg); err != nil {
				return err
			}
		}
		last := p.LastHandshakeTime
		if last.Before(started) {
			last = started
		}
		// Dial at the start, and again when the Hub stops answering: it may have a new address, or this
		// machine a new network. The config is read again because the agent keeps its endpoint current.
		if p.Endpoint == nil || time.Since(last) > staleAfter && time.Since(lastDial) > redialGap {
			lastDial = time.Now()
			if c, err := loadConfig(path); err == nil {
				cfg.Endpoint = c.Endpoint
			}
			if l.dev != nil {
				_ = l.dev.BindUpdate() // a new socket, for the network the machine is on now
			}
			addr, err := net.ResolveUDPAddr("udp", cfg.Endpoint)
			if err == nil {
				err = SetEndpoint(l.iface, addr.String())
			}
			switch {
			case err != nil:
				log.Printf("Can't dial the Hub at %s yet: %v", cfg.Endpoint, err)
			case dialed != addr.String():
				dialed = addr.String()
				log.Printf("Dialing the Hub at %s (%s)", cfg.Endpoint, dialed)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-l.died:
			return err
		case <-tick.C:
		}
	}
}

func configure(iface string, cfg *Config) error {
	c, err := wgctrl.New()
	if err != nil {
		return err
	}
	defer c.Close()
	keep := time.Duration(cfg.Keepalive) * time.Second
	peer := wgtypes.PeerConfig{PublicKey: cfg.HubKey, PersistentKeepaliveInterval: &keep, ReplaceAllowedIPs: true}
	for _, a := range cfg.AllowedIPs {
		peer.AllowedIPs = append(peer.AllowedIPs, net.IPNet{IP: a.Addr().AsSlice(), Mask: net.CIDRMask(a.Bits(), a.Addr().BitLen())})
	}
	// The endpoint comes later: at boot its name often doesn't resolve yet.
	if err := c.ConfigureDevice(iface, wgtypes.Config{PrivateKey: &cfg.PrivateKey, ReplacePeers: true, Peers: []wgtypes.PeerConfig{peer}}); err != nil {
		return fmt.Errorf("configuring WireGuard on %s: %w", iface, err)
	}
	return nil
}

// link is the tunnel's network interface.
type link struct {
	iface   string
	adopted bool           // it was up and configured already
	dev     *device.Device // the built-in WireGuard; nil when the kernel does the work
	uapi    net.Listener
	died    chan error
}

func (l *link) kind() string {
	if l.dev != nil {
		return "built-in WireGuard"
	}
	return "the kernel's WireGuard"
}

// builtIn makes an interface run by the WireGuard in this program. Its control socket is the standard one, so
// the agent (and wg, if someone installs it) can read it like any other.
func builtIn(name string) (*link, error) {
	t, err := tun.CreateTUN(name, mtu)
	if err != nil {
		return nil, fmt.Errorf("creating a network interface: %w", err)
	}
	real, err := t.Name()
	if err != nil {
		t.Close()
		return nil, err
	}
	dev := device.NewDevice(t, conn.NewDefaultBind(), device.NewLogger(device.LogLevelError, "wireguard: "))
	file, err := ipc.UAPIOpen(real)
	if err != nil {
		dev.Close()
		return nil, fmt.Errorf("opening the control socket: %w", err)
	}
	uapi, err := ipc.UAPIListen(real, file)
	if err != nil {
		dev.Close()
		return nil, err
	}
	l := &link{iface: real, dev: dev, uapi: uapi, died: make(chan error, 1)}
	go func() {
		for {
			c, err := uapi.Accept()
			if err != nil {
				return
			}
			go dev.IpcHandle(c)
		}
	}()
	go func() {
		<-dev.Wait()
		l.died <- errors.New("the network interface was closed")
	}()
	if err := dev.Up(); err != nil {
		l.close()
		return nil, err
	}
	return l, nil
}

func (l *link) close() {
	if l.dev != nil {
		l.uapi.Close()
		l.dev.Close()
	}
}

func command(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// runDir says which process runs each tunnel, for the agent that takes over after an update.
var runDir = "/var/run/asdl-tunnel"

type running struct {
	PID     int    `json:"pid"`
	BuiltIn bool   `json:"built_in"`
	Version string `json:"version"`
}

// kernelVersion changes when tunnels on the kernel's WireGuard should restart too when the agent updates.
const kernelVersion = "1"

func tunnelVersion(builtIn bool) string {
	if !builtIn {
		return kernelVersion
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, d := range info.Deps {
			if d.Path == "golang.zx2c4.com/wireguard" {
				return kernelVersion + " " + d.Version
			}
		}
	}
	return kernelVersion
}

func remember(name string, builtIn bool) (forget func()) {
	path := filepath.Join(runDir, name+".json")
	data, _ := json.Marshal(running{PID: os.Getpid(), BuiltIn: builtIn, Version: tunnelVersion(builtIn)})
	err := os.MkdirAll(runDir, 0755)
	if err == nil {
		err = os.WriteFile(path, data, 0644)
	}
	if err != nil {
		log.Printf("⚠️ %v", err)
	}
	return func() { os.Remove(path) }
}
