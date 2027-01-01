package session

import (
	"strings"
	"testing"
)

// The server and CLI accept any text a person types as a session name, so the host must too.
func TestValidSessionNameTakesTextAPersonTypes(t *testing.T) {
	for _, name := range []string{"build", "Zoë build 1", "x25 sp ünï", "a.b", "UPPER", "default", strings.Repeat("é", 64)} {
		if !ValidSessionName(name) {
			t.Errorf("ValidSessionName(%q) = false", name)
		}
	}
	for _, name := range []string{"", " lead", "trail ", "tab\there", "new\nline", strings.Repeat("a", 65), "bad\xffutf8"} {
		if ValidSessionName(name) {
			t.Errorf("ValidSessionName(%q) = true", name)
		}
	}
}
