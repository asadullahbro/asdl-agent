//go:build !darwin

package macos

import "context"

func Setup()                                     {}
func LinkDataDir()                               {}
func FindDocker()                                {}
func EnsureTunnel(context.Context, string) error { return nil }
func Translated() bool                           { return false }
