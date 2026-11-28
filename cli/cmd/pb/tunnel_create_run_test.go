package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// C279 through the real entry point: the user's typo prints its short reason, never the generic text.
func TestRunTunnelCreateMistakesPrintTheirReason(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"bad name":         {[]string{"tunnel", "create", "bad name!", "--port", "8765"}, "name must be"},
		"malformed --from": {[]string{"tunnel", "create", "x-b", "--from", "ftp://127.0.0.1:1"}, "scheme"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), c.args, &stdout, &stderr)
			out := stdout.String() + stderr.String()
			if code == 0 || !strings.Contains(out, c.want) || strings.Contains(out, "could not finish") {
				t.Fatalf("exit %d: %q", code, out)
			}
		})
	}
}
