//go:build !linux && !darwin

package mesh

import (
	"context"
	"errors"
)

func Run(context.Context, string) error { return errors.New("the tunnel runs on Linux and macOS only") }
func Keep(string) (stop func())         { return func() {} }
func StopHelper(string)                 {}
