//go:build linux

package hostruntimecmd

import (
	"os"
	"strings"
	"testing"
)

// The container guard starts before pairing and the owners, so its socket is open by the time the daemon or a
// pb login right after docker run asks for it. RunForeground's steps need a real container, so this checks their
// order in its source.
func TestForegroundStartsTheGuardBeforePairingAndOwners(t *testing.T) {
	source, err := os.ReadFile("foreground_linux.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	start := strings.Index(text, "func RunForeground(")
	if start < 0 {
		t.Fatal("RunForeground not found")
	}
	end := strings.Index(text[start:], "\n}\n")
	if end < 0 {
		t.Fatal("RunForeground's end not found")
	}
	body := text[start : start+end]
	guard := strings.Index(body, "startForegroundGuard(")
	for _, later := range []string{"pairForeground(", "startForegroundOwners(", "startForegroundSSHD(", "superviseHostd("} {
		if at := strings.Index(body, later); guard < 0 || at < 0 || at < guard {
			t.Fatalf("startForegroundGuard (at %d) must come before %s (at %d)", guard, later, at)
		}
	}
}
