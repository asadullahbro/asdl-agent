// Package enrollment adds this machine to a Hub. The installer the Hub serves runs it.
package enrollment

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/asdl/agent/pkg/models"
)

type request struct {
	Token              string   `json:"token"`
	Hostname           string   `json:"hostname"`
	WireGuardPublicKey string   `json:"wireguard_public_key"`
	OS                 string   `json:"os"`
	Arch               string   `json:"arch"`
	CPU                int      `json:"cpu"`
	MemoryTotal        int64    `json:"memory_total"`
	DiskTotal          int64    `json:"disk_total"`
	Capabilities       []string `json:"capabilities"`
	SSHUser            string   `json:"ssh_user"`
}

type response struct {
	NodeID      string `json:"node_id"`
	AssignedIP  string `json:"assigned_ip"`
	HubKey      string `json:"hub_wireguard_public_key"`
	HubEndpoint string `json:"hub_wireguard_endpoint"`
	SSHKey      string `json:"ssh_public_key"`
	HubVPNIP    string `json:"hub_vpn_ip"`
	HubPort     int    `json:"hub_port"`
	Network     string `json:"wireguard_network"`
}

// Enroll makes this node's WireGuard key, registers the node with the Hub and returns what the installer needs
// to know, as shell assignments.
func Enroll(hubURL, token, hostname, sshUser string, info *models.NodeInfo) (string, error) {
	private, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(request{
		Token: token, Hostname: hostname, WireGuardPublicKey: private.PublicKey().String(),
		OS: runtime.GOOS, Arch: info.Architecture, CPU: info.CPU, MemoryTotal: info.MemoryTotal, DiskTotal: info.DiskTotal,
		Capabilities: []string{"docker"}, SSHUser: sshUser,
	})
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: time.Minute}
	resp, err := client.Post(strings.TrimRight(hubURL, "/")+"/api/v1/enrollment/enroll", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return "", fmt.Errorf("the Hub answered %d: %s", resp.StatusCode, e.Error)
	}
	var r response
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return "", fmt.Errorf("the Hub's answer makes no sense: %w", err)
	}
	if r.NodeID == "" || r.AssignedIP == "" || r.HubKey == "" || r.HubEndpoint == "" {
		return "", fmt.Errorf("the Hub's answer is incomplete")
	}
	if r.Network == "" {
		r.Network = "10.100.0.0/24"
	}
	var b strings.Builder
	for _, kv := range [][2]string{
		{"NODE_ID", r.NodeID}, {"ASSIGNED_IP", r.AssignedIP}, {"HUB_WG_PUBKEY", r.HubKey}, {"HUB_WG_ENDPOINT", r.HubEndpoint},
		{"SSH_PUBLIC_KEY", r.SSHKey}, {"HUB_VPN_IP", r.HubVPNIP}, {"HUB_PORT", fmt.Sprint(r.HubPort)}, {"WG_NETWORK", r.Network},
		{"WG_PRIVATE_KEY", private.String()},
	} {
		fmt.Fprintf(&b, "%s='%s'\n", kv[0], strings.ReplaceAll(strings.TrimSpace(kv[1]), "'", `'\''`))
	}
	return b.String(), nil
}
