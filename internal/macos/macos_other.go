//go:build !darwin

package macos

func Setup()                                {}
func LinkDataDir()                          {}
func FindDocker()                           {}
func PrepareVolumes(args []string) []string { return args }
func Translated() bool                      { return false }
