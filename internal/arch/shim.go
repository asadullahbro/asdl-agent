package arch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/asdl/agent/internal/macos"
)

// A deploy job is a shell script from the Hub that pulls the image and starts
// the container itself. To check the image between those two steps without
// changing the script, the job runs with a `docker` earlier on its PATH that
// is this agent ("asdl-agent __docker-shim"): it treats `pull` and `run`
// specially and passes everything else to the real docker.

// State is what the shim writes down for the agent to put in the job's result.
type State struct {
	// The first pulled image is the app's; the ones after it are plugins.
	First     *Outcome          `json:"first,omitempty"`
	Emulate   map[string]string `json:"emulate,omitempty"` // image -> arch
	ErrorCode string            `json:"error_code,omitempty"`
	Error     string            `json:"error,omitempty"`
}

// Environment variables the runner gives the shim.
const (
	EnvAgentBin  = "ASDL_AGENT_BIN"
	EnvRealDock  = "ASDL_REAL_DOCKER"
	EnvStateFile = "ASDL_ARCH_STATE"
	EnvAllow     = "ASDL_ALLOW_EMULATION"
)

// ShimCommand is the first argument that makes the agent act as the shim.
const ShimCommand = "__docker-shim"

// InstallShim writes the `docker` script into dir and returns the environment
// entries a job needs to use it. ok is false if there is no docker to wrap.
func InstallShim(dir, stateFile string, allowEmulation bool) (env []string, ok bool) {
	real, err := exec.LookPath("docker")
	if err != nil {
		return nil, false
	}
	self, err := os.Executable()
	if err != nil {
		return nil, false
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, false
	}
	script := "#!/bin/sh\n" +
		"if [ -x \"$" + EnvAgentBin + "\" ]; then exec \"$" + EnvAgentBin + "\" " + ShimCommand + " \"$@\"; fi\n" +
		"exec \"$" + EnvRealDock + "\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0755); err != nil {
		return nil, false
	}
	allow := "false"
	if allowEmulation {
		allow = "true"
	}
	return []string{
		"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
		EnvAgentBin + "=" + self,
		EnvRealDock + "=" + real,
		EnvStateFile + "=" + stateFile,
		EnvAllow + "=" + allow,
	}, true
}

// ReadState reads the shim's state file; the zero State if there is none.
func ReadState(path string) State {
	var s State
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &s)
	}
	return s
}

func writeState(path string, s State) {
	if b, err := json.Marshal(s); err == nil {
		os.WriteFile(path, b, 0600)
	}
}

// RunShim is `docker <args>` as the shim: it returns the exit code.
func RunShim(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	real := os.Getenv(EnvRealDock)
	if real == "" {
		real = "docker"
	}
	d := CLI{Path: real}
	stateFile := os.Getenv(EnvStateFile)
	allow := os.Getenv(EnvAllow) == "true"

	if len(args) > 0 && stateFile != "" {
		switch args[0] {
		case "pull":
			return shimPull(d, stateFile, allow, args[1:], stderr, stdout)
		case "run", "create":
			args = withPlatform(args, ReadState(stateFile).Emulate)
			if runtime.GOOS == "darwin" {
				args = macos.RealVolumes(args)
			}
		}
	}
	cmd := exec.Command(real, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		fmt.Fprintln(stderr, err)
		return 127
	}
	return 0
}

func shimPull(d Docker, stateFile string, allow bool, args []string, stderr, stdout io.Writer) int {
	ctx := context.Background()
	oc := Pull(ctx, d, DefaultEmulation(d), Native(), args, allow, stdout)
	st := ReadState(stateFile)
	if st.First == nil {
		c := oc
		st.First = &c
	}
	if oc.EmulateArch != "" {
		if st.Emulate == nil {
			st.Emulate = map[string]string{}
		}
		st.Emulate[oc.Image] = oc.EmulateArch
	}
	code := 0
	switch {
	case oc.ErrorCode != "":
		st.ErrorCode, st.Error = oc.ErrorCode, oc.Error
		fmt.Fprintf(stderr, "ERROR (%s): %s\n", oc.ErrorCode, oc.Error)
		code = 1
	case oc.PullErr != nil:
		if ee, ok := oc.PullErr.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = 1
		}
	}
	writeState(stateFile, st)
	return code
}

// withPlatform adds --platform linux/<arch> to a docker run/create whose
// arguments name an image that has to be emulated.
func withPlatform(args []string, emulate map[string]string) []string {
	if len(emulate) == 0 || hasPlatformFlag(args) {
		return args
	}
	for _, a := range args[1:] {
		if a2, ok := emulate[a]; ok {
			out := append([]string{args[0], "--platform", "linux/" + a2}, args[1:]...)
			return out
		}
	}
	return args
}

// AllowedByEnv reports whether a job's environment (KEY=VALUE entries) turns emulation on.
func AllowedByEnv(env []string) bool {
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok && k == EnvAllow {
			return strings.EqualFold(v, "true")
		}
	}
	return false
}
