// Package mesh is the node's end of the Hub's WireGuard network. The agent keeps the tunnel up with a
// helper process (`asdl-agent tunnel run`), which outlives the agent replacing itself with a new version, so
// that updates don't cut off the node's apps. It uses the WireGuard in Linux's kernel, and the one built into
// the agent where there is none (macOS, old kernels), so nothing has to be installed. Nodes added before it
// existed go on using wg-quick; the rest works with both.
package mesh

import (
	"bufio"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// ConfigDirs are where the installer writes the tunnel's config, in wg-quick's format.
var ConfigDirs = []string{"/etc/wireguard", "/usr/local/etc/wireguard", "/opt/homebrew/etc/wireguard"}

// Config is a tunnel with one peer, the Hub.
type Config struct {
	PrivateKey wgtypes.Key
	Address    netip.Prefix
	HubKey     wgtypes.Key
	Endpoint   string // host:port
	AllowedIPs []netip.Prefix
	Keepalive  int // seconds
}

// ParseConfig reads the settings above from a wg-quick config and ignores the rest.
func ParseConfig(text string) (*Config, error) {
	c := &Config{}
	var err error
	section := ""
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			section = strings.ToLower(line)
			continue
		}
		k, v, ok := strings.Cut(line, "=") // keys end in "=" themselves: only the first one separates
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch section + k {
		case "[interface]privatekey":
			c.PrivateKey, err = wgtypes.ParseKey(v)
		case "[interface]address":
			first, _, _ := strings.Cut(v, ",")
			if first = strings.TrimSpace(first); !strings.Contains(first, "/") {
				first += "/32"
			}
			c.Address, err = netip.ParsePrefix(first)
		case "[peer]publickey":
			c.HubKey, err = wgtypes.ParseKey(v)
		case "[peer]endpoint":
			_, _, err = net.SplitHostPort(v)
			c.Endpoint = v
		case "[peer]allowedips":
			for _, a := range strings.Split(v, ",") {
				var p netip.Prefix
				if p, err = netip.ParsePrefix(strings.TrimSpace(a)); err != nil {
					break
				}
				c.AllowedIPs = append(c.AllowedIPs, p.Masked())
			}
		case "[peer]persistentkeepalive":
			c.Keepalive, err = strconv.Atoi(v)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err) // never the value: it may be the key
		}
	}
	var none wgtypes.Key
	if c.PrivateKey == none || c.HubKey == none || !c.Address.IsValid() || c.Endpoint == "" || len(c.AllowedIPs) == 0 {
		return nil, fmt.Errorf("it needs PrivateKey, Address, PublicKey, Endpoint and AllowedIPs")
	}
	return c, nil
}

func loadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := ParseConfig(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// FindConfig is the config that gives this machine vpnIP, "" if there is none.
func FindConfig(vpnIP string, dirs []string) string {
	for _, dir := range dirs {
		files, _ := filepath.Glob(filepath.Join(dir, "*.conf"))
		for _, f := range files {
			if c, err := loadConfig(f); err == nil && c.Address.Addr().String() == vpnIP {
				return f
			}
		}
	}
	return ""
}

// InterfaceWith names the network interface that has ip, "" if none does.
func InterfaceWith(ip string) string {
	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.String() == ip {
				return i.Name
			}
		}
	}
	return ""
}
