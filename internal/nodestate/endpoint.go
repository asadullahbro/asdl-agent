package nodestate

import (
	"context"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/asdl/agent/internal/mesh"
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

	iface := mesh.InterfaceWith(vpnIP)
	if iface == "" {
		return "", nil // no tunnel found here (e.g. not Linux); leave it alone
	}
	path := mesh.FindConfig(vpnIP, mesh.ConfigDirs)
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

	// Live tunnel first: if WireGuard refuses, the file stays as it was.
	if err := mesh.SetEndpoint(iface, endpoint); err != nil {
		return "", fmt.Errorf("switching WireGuard to %s: %w", endpoint, err)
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
