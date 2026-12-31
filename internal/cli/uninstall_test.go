package cli

import (
	"io"
	"strings"
	"testing"
)

func TestConfirmTakesOnlyYes(t *testing.T) {
	for answer, want := range map[string]bool{"y\n": true, " YES \n": true, "\n": false, "": false, "n\n": false, "yeah\n": false} {
		if got := confirm(strings.NewReader(answer), io.Discard, "?"); got != want {
			t.Errorf("%q: %v", answer, got)
		}
	}
}
