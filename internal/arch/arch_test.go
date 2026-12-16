package arch

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"x86_64": "amd64", "amd64": "amd64", "AMD64": "amd64", "x64": "amd64",
		"aarch64": "arm64", "arm64": "arm64", "arm64/v8": "arm64", " arm64\n": "arm64",
		"riscv64": "riscv64", "": "",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDecide(t *testing.T) {
	cases := []struct {
		node, image string
		allow       bool
		want        Action
	}{
		{"amd64", "amd64", false, Start},
		{"arm64", "aarch64", false, Start},
		{"arm64", "amd64", false, Refuse},
		{"arm64", "x86_64", true, Emulate},
		{"amd64", "arm64", false, Refuse},
		{"amd64", "", false, Start}, // unknown: don't block
	}
	for _, c := range cases {
		if got := Decide(c.node, c.image, c.allow); got != c.want {
			t.Errorf("Decide(%s,%s,%v) = %v, want %v", c.node, c.image, c.allow, got, c.want)
		}
	}
}

func TestMismatchMessage(t *testing.T) {
	want := "image is linux/amd64 but this node is arm64; build a multi-arch image or enable emulation for this app"
	if got := MismatchMessage("x86_64", "aarch64"); got != want {
		t.Errorf("got %q", got)
	}
}

const manifestList = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[
{"digest":"sha256:a","platform":{"architecture":"amd64","os":"linux"}},
{"digest":"sha256:b","platform":{"architecture":"arm64","os":"linux","variant":"v8"}},
{"digest":"sha256:c","platform":{"architecture":"unknown","os":"unknown"}},
{"digest":"sha256:d","platform":{"architecture":"amd64","os":"windows"}},
{"digest":"sha256:e","platform":{"architecture":"amd64","os":"linux"}}]}`

func TestParsePlatforms(t *testing.T) {
	got := ParsePlatforms(manifestList)
	if want := []string{"linux/amd64", "linux/arm64"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := ParsePlatforms(`{"schemaVersion":2,"config":{}}`); len(got) != 0 {
		t.Errorf("single manifest: %v", got)
	}
	if got := ParsePlatforms("not json"); len(got) != 0 {
		t.Errorf("garbage: %v", got)
	}
	// docker prints a notice before the JSON sometimes
	if got := ParsePlatforms("warning\n" + manifestList); len(got) != 2 {
		t.Errorf("prefixed: %v", got)
	}
}

func TestImageFromPullArgs(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"ghcr.io/o/app:1"}, "ghcr.io/o/app:1"},
		{[]string{"--platform", "linux/arm64", "-q", "img:2"}, "img:2"},
	} {
		if got := ImageFromPullArgs(c.args); got != c.want {
			t.Errorf("%v -> %q", c.args, got)
		}
	}
}

// fakeDocker answers by the first words of the command.
type fakeDocker struct {
	pullErr      map[string]error // by platform ("" = no --platform)
	pullOut      string
	arch         string
	manifest     string
	calls        []string
	imagetoolsOK bool
}

func (f *fakeDocker) Output(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	switch {
	case args[0] == "image":
		if f.arch == "" {
			return "", errors.New("no such image")
		}
		return f.arch + "\n", nil
	case args[0] == "buildx":
		if f.imagetoolsOK {
			return f.manifest, nil
		}
		return "", errors.New("no buildx")
	case args[0] == "manifest":
		return f.manifest, nil
	}
	return "", nil
}

func (f *fakeDocker) Stream(_ context.Context, _ io.Writer, args ...string) (string, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	plat := ""
	for i, a := range args {
		if a == "--platform" {
			plat = args[i+1]
		}
	}
	if err := f.pullErr[plat]; err != nil {
		return f.pullOut, err
	}
	if plat != "" {
		f.arch = strings.TrimPrefix(plat, "linux/")
	}
	return "", nil
}

func (f *fakeDocker) called(prefix string) bool {
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func fakeEmulation(d Docker, installed bool, sysErr error) (Emulation, *bool) {
	ran := false
	return Emulation{
		Docker: d,
		Exists: func(string) bool { return installed || ran },
		Sys: func(context.Context, string, ...string) error {
			ran = true
			return sysErr
		},
	}, &ran
}

func TestPullNativeUnchanged(t *testing.T) {
	d := &fakeDocker{arch: "arm64", manifest: manifestList, imagetoolsOK: true}
	em, _ := fakeEmulation(d, false, nil)
	oc := Pull(context.Background(), d, em, "arm64", []string{"img:1"}, false, io.Discard)
	if oc.ErrorCode != "" || oc.PullErr != nil || oc.ImageArch != "arm64" || oc.EmulateArch != "" {
		t.Fatalf("%+v", oc)
	}
	if d.calls[0] != "pull img:1" {
		t.Errorf("first call must be the unchanged pull, got %q", d.calls[0])
	}
	if !reflect.DeepEqual(oc.ImagePlatforms, []string{"linux/amd64", "linux/arm64"}) {
		t.Errorf("platforms %v", oc.ImagePlatforms)
	}
}

func TestPullMismatchRefused(t *testing.T) {
	// a local amd64 copy that the pull left in place
	d := &fakeDocker{arch: "amd64"}
	em, _ := fakeEmulation(d, false, nil)
	oc := Pull(context.Background(), d, em, "arm64", []string{"img:1"}, false, io.Discard)
	if oc.ErrorCode != ErrorCodeMismatch || oc.ImageArch != "amd64" || !strings.Contains(oc.Error, "linux/amd64 but this node is arm64") {
		t.Fatalf("%+v", oc)
	}
}

func TestPullNoNativeVariant(t *testing.T) {
	amdOnly := `{"manifests":[{"platform":{"architecture":"amd64","os":"linux"}}]}`
	pullErr := map[string]error{"": errors.New("exit 1")}
	out := "no matching manifest for linux/arm64/v8 in the manifest list entries"

	d := &fakeDocker{pullErr: pullErr, pullOut: out, manifest: amdOnly, imagetoolsOK: true}
	em, _ := fakeEmulation(d, false, nil)
	oc := Pull(context.Background(), d, em, "arm64", []string{"img:1"}, false, io.Discard)
	if oc.ErrorCode != ErrorCodeMismatch || oc.ImageArch != "amd64" || !reflect.DeepEqual(oc.ImagePlatforms, []string{"linux/amd64"}) {
		t.Fatalf("refuse: %+v", oc)
	}

	// with emulation: install QEMU, pull the other platform explicitly
	d = &fakeDocker{pullErr: pullErr, pullOut: out, manifest: amdOnly, imagetoolsOK: true}
	em, ran := fakeEmulation(d, false, nil)
	var warn strings.Builder
	oc = Pull(context.Background(), d, em, "arm64", []string{"img:1"}, true, &warn)
	if oc.ErrorCode != "" || oc.EmulateArch != "amd64" || !*ran {
		t.Fatalf("emulate: %+v ran=%v", oc, *ran)
	}
	if !d.called("pull --platform linux/amd64 img:1") || !strings.Contains(warn.String(), "emulated") {
		t.Errorf("calls %v warn %q", d.calls, warn.String())
	}
}

func TestPullOtherFailureIsNotArch(t *testing.T) {
	d := &fakeDocker{pullErr: map[string]error{"": errors.New("exit 1")}, pullOut: "unauthorized", manifest: manifestList, imagetoolsOK: true}
	em, _ := fakeEmulation(d, false, nil)
	oc := Pull(context.Background(), d, em, "arm64", []string{"img:1"}, false, io.Discard)
	if oc.ErrorCode != "" || oc.PullErr == nil {
		t.Fatalf("%+v", oc)
	}
}

func TestPullEmulationInstallFails(t *testing.T) {
	d := &fakeDocker{arch: "amd64"}
	em, _ := fakeEmulation(d, false, errors.New("apt failed"))
	oc := Pull(context.Background(), d, em, "arm64", []string{"img:1"}, true, io.Discard)
	if oc.ErrorCode != ErrorCodeMismatch || oc.EmulateArch != "" {
		t.Fatalf("%+v", oc)
	}
}

func TestWithPlatform(t *testing.T) {
	em := map[string]string{"img:1": "amd64"}
	got := withPlatform([]string{"run", "-d", "--name", "x", "img:1"}, em)
	want := []string{"run", "--platform", "linux/amd64", "-d", "--name", "x", "img:1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	same := []string{"run", "-d", "other:1"}
	if !reflect.DeepEqual(withPlatform(same, em), same) {
		t.Error("other image must be unchanged")
	}
	if !reflect.DeepEqual(withPlatform(same, nil), same) {
		t.Error("no emulation must be unchanged")
	}
}

func TestAllowedByEnv(t *testing.T) {
	if !AllowedByEnv([]string{"A=b", "ASDL_ALLOW_EMULATION=true"}) || AllowedByEnv([]string{"ASDL_ALLOW_EMULATION=false"}) || AllowedByEnv(nil) {
		t.Error("env parsing")
	}
}
