package clip

import (
	"bytes"
	"errors"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestCopyUsesTheClipboardThePersonHas(t *testing.T) {
	original := writeSystem
	defer func() { writeSystem = original }()
	for _, test := range []struct {
		name, ssh string
		tool      error
		copied    bool
	}{
		{"local clipboard", "", nil, true},
		{"no clipboard tool", "", errors.New("no xclip"), false},
		{"over SSH the local tool is the wrong computer", "10.0.0.1 1 10.0.0.2 22", nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("SSH_CONNECTION", test.ssh)
			t.Setenv("SSH_TTY", "")
			system := ""
			writeSystem = func(text string) error { system = text; return test.tool }
			var terminal bytes.Buffer
			if got := Copy(&terminal, "https://x.example.test"); got != test.copied {
				t.Fatalf("copied=%v, want %v", got, test.copied)
			}
			if test.copied && (system != "https://x.example.test" || terminal.Len() != 0) {
				t.Fatalf("system=%q terminal=%q", system, terminal.String())
			}
			if !test.copied && terminal.String() != ansi.SetSystemClipboard("https://x.example.test") {
				t.Fatalf("terminal got %q", terminal.String())
			}
			if test.ssh != "" && system != "" {
				t.Fatal("copied to the remote computer's clipboard")
			}
		})
	}
}
