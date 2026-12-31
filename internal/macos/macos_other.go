//go:build !darwin

package macos

import "context"

func Setup()                                     {}
func LinkDataDir()                               {}
func FindDocker()                                {}
func EnsureTunnel(context.Context, string) error { return nil }
func PrepareVolumes(args []string) []string      { return args }
func Translated() bool                           { return false }
