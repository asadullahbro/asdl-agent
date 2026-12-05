package nodestate

import "testing"

func TestEndpointLineRewrite(t *testing.T) {
	conf := "[Interface]\nPrivateKey = x\nAddress = 10.101.0.2/24\n\n[Peer]\nPublicKey = y\nEndpoint = hub.old.example:51821\nAllowedIPs = 10.101.0.0/24\n"
	m := endpointLine.FindStringSubmatch(conf)
	if m == nil || m[2] != "hub.old.example:51821" {
		t.Fatalf("endpoint not found: %v", m)
	}
	got := endpointLine.ReplaceAllString(conf, "${1}hub.new.example:51821")
	want := "[Interface]\nPrivateKey = x\nAddress = 10.101.0.2/24\n\n[Peer]\nPublicKey = y\nEndpoint = hub.new.example:51821\nAllowedIPs = 10.101.0.0/24\n"
	if got != want {
		t.Fatalf("rewrite:\n%s", got)
	}
}
