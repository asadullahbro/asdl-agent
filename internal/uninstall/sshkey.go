package uninstall

import (
	"path/filepath"
	"regexp"
	"strings"
)

// SSHKey is the Hub's public key and the user whose authorized_keys has it.
type SSHKey struct {
	User      string
	PublicKey string // as in authorized_keys: "ssh-rsa AAAA..."
}

var (
	keyType = regexp.MustCompile(`^(ssh|ecdsa|sk-ssh|sk-ecdsa)-[A-Za-z0-9@.-]+$`)
	keyBlob = regexp.MustCompile(`^AAAA[A-Za-z0-9+/]+=*$`)
)

func authorizedKeys(home string) string { return filepath.Join(home, ".ssh", "authorized_keys") }

// blob is the part of a key that identifies it, "" if there is no key.
func (k SSHKey) blob() string { return lineBlob(k.PublicKey) }

// lineBlob is the key in a line of authorized_keys: [options] type key [comment]. "" if there is none.
func lineBlob(line string) string {
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "#") {
		return ""
	}
	first, rest := cutField(line)
	if !keyType.MatchString(first) {
		first, rest = cutField(rest) // it began with options
	}
	if !keyType.MatchString(first) {
		return ""
	}
	blob, _ := cutField(rest)
	if !keyBlob.MatchString(blob) {
		return ""
	}
	return blob
}

// cutField splits off the first field. Options can have spaces inside double quotes, and \" inside those.
func cutField(s string) (field, rest string) {
	quoted := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s) && s[i+1] == '"':
			i++
		case c == '"':
			quoted = !quoted
		case (c == ' ' || c == '\t') && !quoted:
			return s[:i], strings.TrimLeft(s[i:], " \t")
		}
	}
	return s, ""
}

// withoutKey drops the lines with exactly this key, and counts them. The others stay as they are, byte for byte.
func withoutKey(data []byte, blob string) (kept []byte, removed int) {
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if blob != "" && lineBlob(line) == blob {
			removed++
			continue
		}
		kept = append(kept, line...)
	}
	return kept, removed
}
