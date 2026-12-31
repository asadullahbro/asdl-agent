package mesh

import (
	"fmt"
	"net"
	"time"

	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// hubPeer is the live state of the one peer on iface, whoever set the tunnel up.
func hubPeer(iface string) (*wgtypes.Peer, error) {
	c, err := wgctrl.New()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	d, err := c.Device(iface)
	if err != nil {
		return nil, fmt.Errorf("reading WireGuard on %s: %w", iface, err)
	}
	if len(d.Peers) != 1 {
		return nil, fmt.Errorf("expected one peer (the Hub) on %s, found %d", iface, len(d.Peers))
	}
	return &d.Peers[0], nil
}

// State describes the tunnel that carries vpnIP.
type State struct {
	Interface string
	Endpoint  string
	Handshake time.Time // zero: never
	Received  int64
	Sent      int64
}

// Status reads the tunnel that carries vpnIP.
func Status(vpnIP string) (*State, error) {
	iface := InterfaceWith(vpnIP)
	if iface == "" {
		return nil, fmt.Errorf("no network interface has the address %s: the tunnel is down", vpnIP)
	}
	p, err := hubPeer(iface)
	if err != nil {
		return nil, err
	}
	s := &State{Interface: iface, Handshake: p.LastHandshakeTime, Received: p.ReceiveBytes, Sent: p.TransmitBytes}
	if s.Handshake.Unix() <= 0 {
		s.Handshake = time.Time{}
	}
	if p.Endpoint != nil {
		s.Endpoint = p.Endpoint.String()
	}
	return s, nil
}

// LastHandshake is the newest handshake on the interface that has vpnIP, zero if there was none.
func LastHandshake(vpnIP string) (time.Time, error) {
	var latest time.Time
	iface := InterfaceWith(vpnIP)
	if iface == "" {
		return latest, fmt.Errorf("no network interface has the address %s: the tunnel is down", vpnIP)
	}
	c, err := wgctrl.New()
	if err != nil {
		return latest, err
	}
	defer c.Close()
	d, err := c.Device(iface)
	if err != nil {
		return latest, fmt.Errorf("reading WireGuard on %s: %w", iface, err)
	}
	for _, p := range d.Peers {
		if t := p.LastHandshakeTime; t.Unix() > 0 && t.After(latest) {
			latest = t
		}
	}
	return latest, nil
}

// SetEndpoint makes the live tunnel on iface dial the Hub at endpoint (host:port).
func SetEndpoint(iface, endpoint string) error {
	addr, err := net.ResolveUDPAddr("udp", endpoint)
	if err != nil {
		return err
	}
	p, err := hubPeer(iface)
	if err != nil {
		return err
	}
	c, err := wgctrl.New()
	if err != nil {
		return err
	}
	defer c.Close()
	return c.ConfigureDevice(iface, wgtypes.Config{Peers: []wgtypes.PeerConfig{{PublicKey: p.PublicKey, UpdateOnly: true, Endpoint: addr}}})
}
