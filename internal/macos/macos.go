// Package macos holds what a Mac needs that Linux gives the agent for free. launchd starts the agent with
// only the system folders on its PATH and no HOME, and Docker belongs to whoever runs it. On other systems its
// functions do nothing.
package macos

import (
	"os"
	"path/filepath"
	"strings"
)

// toolDirs hold docker, depending on who installed it.
var toolDirs = []string{"/opt/homebrew/bin", "/usr/local/bin", "/Applications/Docker.app/Contents/Resources/bin"}

// withToolDirs is path with the tool folders it lacks in front.
func withToolDirs(path string, dirs []string) string {
	have := map[string]bool{}
	for _, d := range filepath.SplitList(path) {
		have[d] = true
	}
	var out []string
	for _, d := range dirs {
		if !have[d] {
			out = append(out, d)
		}
	}
	if path != "" {
		out = append(out, path)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// userSockets are where Docker Desktop, OrbStack and Colima listen, below a user's home folder.
var userSockets = []string{".docker/run/docker.sock", ".orbstack/run/docker.sock", ".colima/default/docker.sock"}

// findSocket is the Docker socket to use: "" when the standard one (or none) is there.
func findSocket(standard, homes string) string {
	if isSocket(standard) {
		return ""
	}
	for _, s := range userSockets {
		found, _ := filepath.Glob(filepath.Join(homes, "*", s))
		for _, f := range found {
			if isSocket(f) {
				return f
			}
		}
	}
	return ""
}

func isSocket(p string) bool {
	fi, err := os.Stat(p) // follows Docker Desktop's link, which dangles while it isn't running
	return err == nil && fi.Mode()&os.ModeSocket != 0
}

// Docker on a Mac runs in a virtual machine that sees only some of the Mac's folders, /Users among them. The
// Hub's jobs keep files in /var/lib/asdl, so there it is a link into /Users.
const (
	hubDir    = "/private/var/lib/asdl"
	sharedDir = "/Users/Shared/asdl"
)

func linkDataDir(link, target string) error {
	if _, err := os.Lstat(link); err == nil {
		return nil
	}
	if err := os.MkdirAll(target, 0700); err != nil {
		return err
	}
	if err := os.Chmod(target, 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		return err
	}
	return os.Symlink(target, link)
}

// realVolumes replaces links in the host folders of docker's -v options with where they lead: the virtual
// machine can't follow them. It also returns those folders.
func realVolumes(args []string) (out, hosts []string) {
	out = append(out, args...)
	for i := 1; i < len(out); i++ {
		if out[i-1] != "-v" && out[i-1] != "--volume" {
			continue
		}
		host, rest, ok := strings.Cut(out[i], ":")
		if !ok || !strings.HasPrefix(host, "/") {
			continue
		}
		if real, err := filepath.EvalSymlinks(host); err == nil {
			out[i] = real + ":" + rest
			hosts = append(hosts, real)
		}
	}
	return out, hosts
}

// giveTo makes uid the owner of path and everything in it, without following links out of it.
func giveTo(path string, uid int) error {
	return filepath.WalkDir(path, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, uid, -1)
	})
}
