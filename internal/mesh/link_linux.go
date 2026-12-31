package mesh

import (
	"fmt"
	"log"
	"net"

	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

func openLink(name string, cfg *Config) (*link, error) {
	if len(name) > 15 {
		return nil, fmt.Errorf("%q is too long for an interface name (15 characters at most)", name)
	}
	if _, err := net.InterfaceByName(name); err == nil {
		if ours(name, cfg) {
			return &link{iface: name, adopted: true, died: make(chan error)}, nil
		}
		if err := command("ip", "link", "delete", "dev", name); err != nil {
			return nil, err
		}
	}
	err := command("ip", "link", "add", "dev", name, "type", "wireguard")
	if err == nil {
		return &link{iface: name, died: make(chan error)}, nil
	}
	log.Printf("This kernel has no WireGuard (%v): using the built-in one", err)
	return builtIn(name)
}

// ours reports whether iface is this very tunnel, which the kernel kept going while nothing watched it.
func ours(iface string, cfg *Config) bool {
	c, err := wgctrl.New()
	if err != nil {
		return false
	}
	defer c.Close()
	d, err := c.Device(iface)
	return err == nil && d.Type == wgtypes.LinuxKernel && d.PrivateKey == cfg.PrivateKey &&
		len(d.Peers) == 1 && d.Peers[0].PublicKey == cfg.HubKey && InterfaceWith(cfg.Address.Addr().String()) == iface
}

func (l *link) setAddress(cfg *Config) error {
	if err := command("ip", "address", "replace", cfg.Address.String(), "dev", l.iface); err != nil {
		return err
	}
	if err := command("ip", "link", "set", "mtu", fmt.Sprint(mtu), "up", "dev", l.iface); err != nil {
		return err
	}
	for _, a := range cfg.AllowedIPs {
		if a == cfg.Address.Masked() {
			continue // the address brings this route
		}
		if err := command("ip", "route", "replace", a.String(), "dev", l.iface); err != nil {
			return err
		}
	}
	return nil
}
