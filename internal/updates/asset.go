package updates

// Asset is the release file with the agent for a system and processor. Older agents and Hubs look a file's
// checksum up by searching for its name, so no name may be the start of another ("asdl-agent-mac-arm64" would break them).
func Asset(goos, goarch string) string {
	arm := goarch == "arm64"
	switch {
	case goos == "darwin" && arm:
		return "asdl-agent-arm64-mac"
	case goos == "darwin":
		return "asdl-agent-mac"
	case arm:
		return "asdl-agent-arm64-linux"
	}
	return "asdl-agent-linux"
}
