package mesh

import (
	"fmt"
	"log"
	"net"
)

func openLink(name string) (*link, error) {
	if len(name) > 15 {
		return nil, fmt.Errorf("%q is too long for an interface name (15 characters at most)", name)
	}
	if _, err := net.InterfaceByName(name); err == nil { // left by a tunnel that was killed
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

func (l *link) removeKernel() { _ = command("ip", "link", "delete", "dev", l.iface) }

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
