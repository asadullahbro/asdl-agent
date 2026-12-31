package enrollment

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/asdl/agent/pkg/models"
)

func TestEnroll(t *testing.T) {
	var got request
	status, answer := 201, `{"node_id":"n1","assigned_ip":"10.0.0.2","hub_wireguard_public_key":"k=","hub_wireguard_endpoint":"h:1","ssh_public_key":"ssh-rsa A it's $(touch /tmp/x)\n","hub_vpn_ip":"10.0.0.1","hub_port":8080}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(status)
		w.Write([]byte(answer))
	}))
	defer s.Close()
	info := &models.NodeInfo{Architecture: "arm64", CPU: 4, MemoryTotal: 5, DiskTotal: 6}
	vars, err := Enroll(s.URL+"/", "tok", "mac", "me", info)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("sh", "-c", vars+`printf '%s|' "$NODE_ID" "$ASSIGNED_IP" "$SSH_PUBLIC_KEY" "$HUB_PORT" "$WG_NETWORK"; printf '%s' "$WG_PRIVATE_KEY"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	rest, private, _ := strings.Cut(string(out), "10.100.0.0/24|")
	if rest != "n1|10.0.0.2|ssh-rsa A it's $(touch /tmp/x)|8080|" {
		t.Errorf("the shell reads %q", rest)
	}
	key, err := wgtypes.ParseKey(private)
	if err != nil || key.PublicKey().String() != got.WireGuardPublicKey {
		t.Errorf("the Hub got another key: %v", err)
	}
	if got.Token != "tok" || got.Hostname != "mac" || got.SSHUser != "me" || got.CPU != 4 || got.MemoryTotal != 5 || got.DiskTotal != 6 || got.Arch != "arm64" {
		t.Errorf("the Hub got %+v", got)
	}
	status, answer = 401, `{"error":"invalid or expired enrollment token"}`
	if _, err := Enroll(s.URL, "tok", "mac", "me", info); err == nil || !strings.Contains(err.Error(), "expired enrollment token") {
		t.Errorf("got %v", err)
	}
	status, answer = 200, `{}`
	if _, err := Enroll(s.URL, "tok", "mac", "me", info); err == nil {
		t.Error("an empty answer was accepted")
	}
}
