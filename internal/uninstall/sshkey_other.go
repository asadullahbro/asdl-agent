//go:build !linux && !darwin

package uninstall

import "errors"

func removeKey(string, SSHKey) (int, error) { return 0, errors.New("not on this system") }
