package nodestate

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/asdl/agent/internal/macos"
)

// The Hub sends its WireGuard address (WG_ENDPOINT) with every heartbeat
// reply. Nodes copy that address into their WireGuard config when they join,
// so when a Hub moves to a new domain or server the nodes would keep dialing
// the old name until it stops resolving. SyncWireGuardEndpoint keeps the
// tunnel's Endpoint in step with the Hub instead: no one has to visit nodes.

var (
	endpointMu      sync.Mutex
	endpointApplied string // last endpoint written, so a match costs nothing
)

var endpointLine = regexp.MustCompile(`(?m)^(\s*Endpoint\s*=\s*)(\S+)\s*$`)

// wgConfigDirs are where the agent installer writes the tunnel's config.
var wgConfigDirs = []string{"/etc/wireguard", "/usr/local/etc/wireguard", "/opt/homebrew/etc/wireguard"}

// SyncWireGuardEndpoint points the tunnel that carries vpnIP at endpoint
// (host:port) if it points elsewhere. It returns the old endpoint when it
// changed something. The new host must resolve first, so a typo in the Hub's
// setting can't cut a node off.
func SyncWireGuardEndpoint(ctx context.Context, vpnIP, endpoint string) (string, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" || vpnIP == "" {
		return "", nil
	}
	endpointMu.Lock()
	defer endpointMu.Unlock()
	if endpoint == endpointApplied {
		return "", nil
	}
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil {
		return "", fmt.Errorf("hub sent a bad WireGuard endpoint %q: %w", endpoint, err)
	}

	iface := wgInterface(ctx, vpnIP)
	if iface == "" {
		return "", nil // no tunnel found here (e.g. not Linux); leave it alone
	}
	path := ""
	if runtime.GOOS == "darwin" { // the interface is utun<n>, whatever the config is called
		path = macos.TunnelConfig(vpnIP, wgConfigDirs)
	}
	for _, dir := range wgConfigDirs {
		if p := filepath.Join(dir, iface+".conf"); fileExists(p) {
			path = p
			break
		}
	}
	if path == "" {
		return "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	m := endpointLine.FindSubmatch(data)
	if m == nil {
		return "", nil
	}
	old := string(m[2])
	if old == endpoint {
		endpointApplied = endpoint
		return "", nil
	}

	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := net.DefaultResolver.LookupHost(rctx, host); err != nil {
		return "", fmt.Errorf("not switching WireGuard to %s: %w", endpoint, err)
	}

	// Live tunnel first: if wg refuses, the file stays as it was.
	peers, err := exec.CommandContext(rctx, "wg", "show", iface, "peers").Output()
	if err != nil {
		return "", fmt.Errorf("wg show %s peers: %w", iface, err)
	}
	fields := strings.Fields(string(peers))
	if len(fields) != 1 {
		return "", fmt.Errorf("expected one peer (the Hub) on %s, found %d", iface, len(fields))
	}
	if out, err := exec.CommandContext(rctx, "wg", "set", iface, "peer", fields[0], "endpoint", endpoint).CombinedOutput(); err != nil {
		return "", fmt.Errorf("wg set endpoint: %s", strings.TrimSpace(string(out)))
	}

	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	updated := endpointLine.ReplaceAll(data, []byte("${1}"+endpoint))
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, updated, info.Mode().Perm()); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return "", err
	}
	endpointApplied = endpoint
	return old, nil
}

// wgInterface names the interface that holds vpnIP, or "" if none.
func wgInterface(ctx context.Context, vpnIP string) string {
	if runtime.GOOS == "darwin" {
		return macos.InterfaceWith(vpnIP)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ip", "-o", "-4", "addr", "show").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 4 && strings.HasPrefix(f[3], vpnIP+"/") {
			return f[1]
		}
	}
	return ""
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
