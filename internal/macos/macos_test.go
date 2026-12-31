package macos

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestWithToolDirs(t *testing.T) {
	if got := withToolDirs("/usr/bin:/bin", []string{"/brew", "/bin"}); got != "/brew:/usr/bin:/bin" {
		t.Errorf("got %q", got)
	}
	if got := withToolDirs("", []string{"/brew"}); got != "/brew" {
		t.Errorf("empty PATH: got %q", got)
	}
}

func TestFindSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "s") // t.TempDir is too long for a socket path on a Mac
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	standard := filepath.Join(dir, "docker.sock")
	user := filepath.Join(dir, "u", ".docker/run/docker.sock")
	os.MkdirAll(filepath.Dir(user), 0755)
	os.Symlink(user, standard)
	if got := findSocket(standard, dir); got != "" {
		t.Errorf("no Docker anywhere: got %q", got)
	}
	l, err := net.Listen("unix", user)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if got := findSocket(standard, dir); got != "" {
		t.Errorf("the standard socket works, so nothing should be set: got %q", got)
	}
	os.Remove(standard)
	if got := findSocket(standard, dir); got != user {
		t.Errorf("got %q, want the user's socket", got)
	}
}

func TestTunnelConfig(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "other.conf"), []byte("[Interface]\nAddress = 10.101.0.20/24\n"), 0600)
	want := filepath.Join(dir, "asdl-hub.conf")
	os.WriteFile(want, []byte("[Interface]\nPrivateKey = x\nAddress = fd00::2/64, 10.101.0.2/24\n"), 0600)
	if got := TunnelConfig("10.101.0.2", []string{"/nope", dir}); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := TunnelConfig("10.101.0.3", []string{dir}); got != "" {
		t.Errorf("got %q for an address no config has", got)
	}
}

func TestInterfaceWith(t *testing.T) {
	if InterfaceWith("127.0.0.1") == "" {
		t.Error("the loopback interface was not found")
	}
	if got := InterfaceWith("192.0.2.1"); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestDataDirReachesDocker(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	link, target := filepath.Join(dir, "var/lib/asdl"), filepath.Join(dir, "Users/Shared/asdl")
	for range 2 { // the second time it is there already
		if err := linkDataDir(link, target); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(link, "plugins/p"), 0755)
	args := []string{"run", "-v", link + "/plugins/p:/data:ro", "-v", "named:/x", "-v", "/missing:/y", "img", link + ":z"}
	got, hosts := realVolumes(args)
	if len(hosts) != 1 || hosts[0] != target+"/plugins/p" {
		t.Errorf("mounted folders: %v", hosts)
	}
	if err := giveTo(hosts[0], os.Getuid()); err != nil {
		t.Error(err)
	}
	want := []string{"run", "-v", target + "/plugins/p:/data:ro", "-v", "named:/x", "-v", "/missing:/y", "img", link + ":z"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("argument %d: got %q, want %q", i, got[i], want[i])
		}
	}
}
