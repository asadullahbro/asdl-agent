// Package arch keeps an image built for one CPU architecture from being run on
// a node of another: it finds the image's architecture after the pull, refuses
// a mismatch (or, when the app allows it, sets up emulation), and reports what
// it found to the Hub.
package arch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/asdl/agent/internal/macos"
)

// ErrorCodeMismatch is the job result's error_code when the image can't run on this node.
const ErrorCodeMismatch = "arch_mismatch"

// Normalize maps the names architectures go by to Go's: amd64 or arm64.
// Anything else is lower-cased and returned as it is.
func Normalize(a string) string {
	a = strings.ToLower(strings.TrimSpace(a))
	if i := strings.Index(a, "/"); i >= 0 { // arm64/v8
		a = a[:i]
	}
	switch a {
	case "x86_64", "x86-64", "x64", "amd64":
		return "amd64"
	case "aarch64", "arm64", "armv8":
		return "arm64"
	}
	return a
}

// Native is this node's architecture, also when it runs the agent for another one through Rosetta.
func Native() string {
	if macos.Translated() {
		return "arm64"
	}
	return Normalize(runtime.GOARCH)
}

// Action is what to do with an image on this node.
type Action int

const (
	Start   Action = iota // run it as it is
	Emulate               // run it with --platform, through QEMU
	Refuse                // don't start it
)

// Decide says what to do with an image of imageArch on a node of nodeArch. An
// image whose architecture is unknown is started: the check must not break
// deploys it can't judge.
func Decide(nodeArch, imageArch string, allowEmulation bool) Action {
	n, i := Normalize(nodeArch), Normalize(imageArch)
	if i == "" || n == "" || i == n {
		return Start
	}
	if allowEmulation {
		return Emulate
	}
	return Refuse
}

// MismatchMessage is the error shown (and sent to the Hub) for a refused image.
func MismatchMessage(imageArch, nodeArch string) string {
	return fmt.Sprintf("image is linux/%s but this node is %s; build a multi-arch image or enable emulation for this app",
		Normalize(imageArch), Normalize(nodeArch))
}

// ParsePlatforms reads the linux platforms ("linux/amd64") out of a manifest
// list or OCI index. Entries without a real platform (the unknown/unknown
// attestations) and other operating systems are left out; a single manifest
// has no list, so the result is empty.
func ParsePlatforms(raw string) []string {
	var idx struct {
		Manifests []struct {
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	start := strings.Index(raw, "{")
	if start < 0 || json.Unmarshal([]byte(raw[start:]), &idx) != nil {
		return nil
	}
	seen := map[string]bool{}
	out := []string{}
	for _, m := range idx.Manifests {
		os_, a := strings.ToLower(m.Platform.OS), Normalize(m.Platform.Architecture)
		if os_ != "linux" || a == "" || a == "unknown" {
			continue
		}
		p := "linux/" + a
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// hasArch reports whether platforms (as ParsePlatforms returns them) has arch.
func hasArch(platforms []string, a string) bool {
	for _, p := range platforms {
		if p == "linux/"+Normalize(a) {
			return true
		}
	}
	return false
}

// Docker is the docker CLI; tests replace it.
type Docker interface {
	// Output runs docker and returns what it printed.
	Output(ctx context.Context, args ...string) (string, error)
	// Stream is Output that also copies the output to w as it arrives.
	Stream(ctx context.Context, w io.Writer, args ...string) (string, error)
}

// CLI runs the docker binary at Path ("docker" if empty).
type CLI struct{ Path string }

func (c CLI) bin() string {
	if c.Path == "" {
		return "docker"
	}
	return c.Path
}

func (c CLI) Output(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, c.bin(), args...).CombinedOutput()
	return string(out), err
}

func (c CLI) Stream(ctx context.Context, w io.Writer, args ...string) (string, error) {
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, c.bin(), args...)
	cmd.Stdout, cmd.Stderr = io.MultiWriter(&buf, w), io.MultiWriter(&buf, w)
	err := cmd.Run()
	return buf.String(), err
}

// ImageArch is the architecture of a local image, "" if it can't be read.
func ImageArch(ctx context.Context, d Docker, image string) string {
	out, err := d.Output(ctx, "image", "inspect", "--format", "{{.Architecture}}", image)
	if err != nil {
		return ""
	}
	return Normalize(lastLine(out))
}

// ImagePlatforms is the list of linux platforms the registry has for image;
// best effort, empty when it can't be found out.
func ImagePlatforms(ctx context.Context, d Docker, image string) []string {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if out, err := d.Output(ctx, "buildx", "imagetools", "inspect", "--raw", image); err == nil {
		if p := ParsePlatforms(out); len(p) > 0 {
			return p
		}
	}
	if out, err := d.Output(ctx, "manifest", "inspect", image); err == nil {
		return ParsePlatforms(out)
	}
	return []string{}
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// Emulation sets up QEMU user-mode emulation.
type Emulation struct {
	Docker Docker
	// Exists reports whether a path exists (the binfmt_misc entries).
	Exists func(path string) bool
	// BuiltIn is set when Docker emulates by itself, as it does on a Mac.
	BuiltIn bool
	// Sys runs a host command.
	Sys func(ctx context.Context, name string, args ...string) error
}

// DefaultEmulation works on this host.
func DefaultEmulation(d Docker) Emulation {
	return Emulation{
		Docker:  d,
		BuiltIn: runtime.GOOS == "darwin",
		Exists:  func(p string) bool { _, err := os.Stat(p); return err == nil },
		Sys: func(ctx context.Context, name string, args ...string) error {
			return exec.CommandContext(ctx, name, args...).Run()
		},
	}
}

// binfmtEntry is the binfmt_misc name QEMU registers for target.
func binfmtEntry(target string) string {
	switch Normalize(target) {
	case "amd64":
		return "/proc/sys/fs/binfmt_misc/qemu-x86_64"
	case "arm64":
		return "/proc/sys/fs/binfmt_misc/qemu-aarch64"
	}
	return "/proc/sys/fs/binfmt_misc/qemu-" + Normalize(target)
}

// Ensure makes sure this node can run containers of target.
func (e Emulation) Ensure(ctx context.Context, target string) error {
	if e.BuiltIn {
		return nil
	}
	entry := binfmtEntry(target)
	if e.Exists(entry) {
		return nil
	}
	if _, err := e.Docker.Output(ctx, "run", "--privileged", "--rm", "tonistiigi/binfmt", "--install", "all"); err != nil || !e.Exists(entry) {
		if err := e.Sys(ctx, "apt-get", "install", "-y", "qemu-user-static", "binfmt-support"); err != nil {
			return fmt.Errorf("could not install QEMU emulation for %s: %w", target, err)
		}
	}
	if !e.Exists(entry) {
		return fmt.Errorf("QEMU emulation for %s is not registered (%s is missing)", target, entry)
	}
	return nil
}

// Outcome is what Pull learned.
type Outcome struct {
	Image          string   `json:"image"`
	ImageArch      string   `json:"image_arch,omitempty"`
	ImagePlatforms []string `json:"image_platforms"`
	ErrorCode      string   `json:"error_code,omitempty"`
	Error          string   `json:"error,omitempty"`
	// EmulateArch is set when the container must run with --platform linux/<it>.
	EmulateArch string `json:"emulate_arch,omitempty"`
	// PullErr is a pull that failed for a reason other than the architecture.
	PullErr error `json:"-"`
}

// ImageFromPullArgs is the image in `docker pull` arguments.
func ImageFromPullArgs(args []string) string {
	image := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--platform":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			image = a
		}
	}
	return image
}

func hasPlatformFlag(args []string) bool {
	for _, a := range args {
		if a == "--platform" || strings.HasPrefix(a, "--platform=") {
			return true
		}
	}
	return false
}

// Pull runs `docker pull <args>` exactly as given first (so a node whose image
// is native sees no change) and then checks the result. When the registry has
// no variant for this node it refuses, or with allowEmulation pulls the other
// platform explicitly. Output of docker and warnings go to w.
func Pull(ctx context.Context, d Docker, em Emulation, nodeArch string, args []string, allowEmulation bool, w io.Writer) Outcome {
	image := ImageFromPullArgs(args)
	oc := Outcome{Image: image, ImagePlatforms: []string{}}
	node := Normalize(nodeArch)

	out, err := d.Stream(ctx, w, append([]string{"pull"}, args...)...)
	if err != nil {
		oc.PullErr = err
		if hasPlatformFlag(args) {
			return oc
		}
		oc.ImagePlatforms = ImagePlatforms(ctx, d, image)
		noMatch := strings.Contains(out, "no matching manifest")
		if !(noMatch || (len(oc.ImagePlatforms) > 0 && !hasArch(oc.ImagePlatforms, node))) {
			return oc
		}
		// The registry has nothing for this node.
		other := ""
		if len(oc.ImagePlatforms) > 0 {
			other = strings.TrimPrefix(oc.ImagePlatforms[0], "linux/")
		}
		if other == "" || other == node || !allowEmulation {
			oc.ImageArch = other
			oc.fail(other, node)
			return oc
		}
		if err := em.Ensure(ctx, other); err != nil {
			oc.ErrorCode, oc.Error = ErrorCodeMismatch, err.Error()
			return oc
		}
		fmt.Fprintf(w, "WARNING: no linux/%s variant of %s; pulling linux/%s to run under emulation (slow)\n", node, image, other)
		pa := append([]string{"pull", "--platform", "linux/" + other}, args...)
		if _, err := d.Stream(ctx, w, pa...); err != nil {
			oc.PullErr = err
			return oc
		}
		oc.PullErr = nil
	}

	oc.ImageArch = ImageArch(ctx, d, image)
	if len(oc.ImagePlatforms) == 0 {
		oc.ImagePlatforms = ImagePlatforms(ctx, d, image)
	}
	switch Decide(node, oc.ImageArch, allowEmulation) {
	case Refuse:
		oc.fail(oc.ImageArch, node)
	case Emulate:
		if err := em.Ensure(ctx, oc.ImageArch); err != nil {
			oc.ErrorCode, oc.Error = ErrorCodeMismatch, err.Error()
			return oc
		}
		oc.EmulateArch = oc.ImageArch
		fmt.Fprintf(w, "WARNING: %s is linux/%s and this node is %s: it runs emulated (slow)\n", image, oc.ImageArch, node)
	}
	return oc
}

func (o *Outcome) fail(imageArch, node string) {
	o.ErrorCode = ErrorCodeMismatch
	if imageArch == "" {
		o.Error = fmt.Sprintf("image has no linux/%s variant; build a multi-arch image or enable emulation for this app", node)
		return
	}
	o.Error = MismatchMessage(imageArch, node)
}
