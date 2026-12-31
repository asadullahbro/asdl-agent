package updates

import (
	"os"
	"strings"
	"testing"
)

func TestAsset(t *testing.T) {
	workflow, err := os.ReadFile("../../.github/workflows/releases.yml")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range [][3]string{
		{"linux", "amd64", "asdl-agent-linux"}, {"linux", "arm64", "asdl-agent-arm64-linux"},
		{"darwin", "amd64", "asdl-agent-mac"}, {"darwin", "arm64", "asdl-agent-arm64-mac"},
	} {
		got := Asset(p[0], p[1])
		if got != p[2] {
			t.Errorf("%s/%s: got %s, want %s", p[0], p[1], got, p[2])
		}
		if !strings.Contains(string(workflow), "GOOS="+p[0]+" GOARCH="+p[1]+" go build") || !strings.Contains(string(workflow), "            bin/"+got+"\n") {
			t.Errorf("the release workflow doesn't build and publish %s", got)
		}
		names = append(names, got)
	}
	for _, a := range names {
		for _, b := range names {
			if a != b && strings.Contains(a, b) {
				t.Errorf("%s contains %s: older agents would read the wrong checksum", a, b)
			}
		}
	}
}
