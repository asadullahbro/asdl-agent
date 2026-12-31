//go:build linux || darwin

package uninstall

import (
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

const maxKeysFile = 16 << 20

// removeKey takes key out of the authorized_keys below home and says how many lines that were. The folder
// belongs to the user and this runs as root, so it holds on to the folder and follows no links in it: a link to
// someone else's file must not get that file read or replaced.
func removeKey(home string, key SSHKey) (int, error) {
	h, err := unix.Open(home, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	defer unix.Close(h)
	dir, err := unix.Openat(h, ".ssh", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return 0, nil
	} else if err != nil {
		return 0, notFollowed(".ssh", err)
	}
	defer unix.Close(dir)

	const name = "authorized_keys"
	// Without NONBLOCK a named pipe in its place would hang this
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return 0, nil
	} else if err != nil {
		return 0, notFollowed(name, err)
	}
	old := os.NewFile(uintptr(fd), name)
	defer old.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, err
	}
	if uint32(st.Mode)&unix.S_IFMT != unix.S_IFREG {
		return 0, errors.New("it is not a file")
	}
	data, err := io.ReadAll(io.LimitReader(old, maxKeysFile+1))
	if err != nil {
		return 0, err
	}
	if len(data) > maxKeysFile {
		return 0, errors.New("the file is too big")
	}
	kept, n := withoutKey(data, key.blob())
	if n == 0 {
		return 0, nil
	}

	// A new file that takes the old one's place, so nobody is locked out by half a file
	tmp := fmt.Sprintf(".authorized_keys.asdl-%d", os.Getpid())
	_ = unix.Unlinkat(dir, tmp, 0)
	fd, err = unix.Openat(dir, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return 0, err
	}
	f := os.NewFile(uintptr(fd), tmp)
	_, err = f.Write(kept)
	if err == nil {
		err = f.Chown(int(st.Uid), int(st.Gid))
	}
	if err == nil {
		err = f.Chmod(os.FileMode(uint32(st.Mode) & 0777))
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = unix.Renameat(dir, tmp, dir, name)
	}
	if err != nil {
		_ = unix.Unlinkat(dir, tmp, 0)
		return 0, err
	}
	return n, nil
}

func notFollowed(name string, err error) error {
	// Linux says a link where a folder should be is not a folder
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
		return fmt.Errorf("%s is a link, which root doesn't follow in a user's folder; remove the key by hand", name)
	}
	return err
}
