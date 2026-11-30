//go:build darwin || linux

package daemoncmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

// A machine without a hostd (no token, no socket) must answer an error, so its profiles are listed as unavailable.
func TestSocketDiagnosticsWithoutAHostdFails(t *testing.T) {
	directory := t.TempDir()
	token := filepath.Join(directory, "hostd.token")
	if _, err := socketDiagnostics(t.Context(), filepath.Join(directory, "hostd.sock"), token, procdiag.ProcessHostd, "heap"); err == nil {
		t.Fatal("no token was accepted")
	}
	if err := os.WriteFile(token, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := socketDiagnostics(t.Context(), filepath.Join(directory, "hostd.sock"), token, procdiag.ProcessHostd, "heap"); err == nil {
		t.Fatal("no socket was accepted")
	}
}
