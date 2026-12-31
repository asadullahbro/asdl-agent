package mesh

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const conf = `[Interface]
PrivateKey = yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk=
Address = 10.101.0.2/24

[Peer]
PublicKey = xTIBA5rboUvnH4htodjb6e697QjLERt1NAB4mZqp8Dg=
Endpoint = hub.example.com:51820
AllowedIPs = 10.101.0.0/24, 10.102.0.7/16
PersistentKeepalive = 25
`

func TestParseConfig(t *testing.T) {
	c, err := ParseConfig(conf)
	if err != nil {
		t.Fatal(err)
	}
	if c.PrivateKey.String() != "yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk=" || c.HubKey.String() != "xTIBA5rboUvnH4htodjb6e697QjLERt1NAB4mZqp8Dg=" ||
		c.Address.String() != "10.101.0.2/24" || c.Endpoint != "hub.example.com:51820" || c.Keepalive != 25 ||
		len(c.AllowedIPs) != 2 || c.AllowedIPs[1].String() != "10.102.0.0/16" {
		t.Errorf("got %+v", c)
	}
	for _, bad := range []string{"", strings.Replace(conf, "Address", "#", 1), strings.Replace(conf, ":51820", "", 1)} {
		if _, err := ParseConfig(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := ParseConfig(strings.Replace(conf, "yAnz5TF+", "secret", 1)); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("a bad key must be refused without showing it: %v", err)
	}
}

func TestAddressWithoutPrefix(t *testing.T) {
	if c, err := ParseConfig(strings.Replace(conf, "/24\n", "\n", 1)); err != nil || c.Address.String() != "10.101.0.2/32" {
		t.Errorf("got %+v, %v", c, err)
	}
}

func TestFindConfig(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.conf"), []byte(strings.Replace(conf, "0.2/24", "0.20/24", 1)), 0600)
	want := filepath.Join(dir, "b.conf")
	os.WriteFile(want, []byte(conf), 0600)
	if got := FindConfig("10.101.0.2", []string{"/nope", dir}); got != want {
		t.Errorf("got %q", got)
	}
	if got := FindConfig("10.101.0.3", []string{dir}); got != "" {
		t.Errorf("got %q for an address no config has", got)
	}
}

func TestInterfaceWith(t *testing.T) {
	if InterfaceWith("127.0.0.1") == "" || InterfaceWith("192.0.2.1") != "" {
		t.Error("wrong interface")
	}
}
