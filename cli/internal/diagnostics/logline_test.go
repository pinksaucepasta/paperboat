package diagnostics_test

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics/diagnosticstest"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

type hostileValuer struct{}

func (hostileValuer) LogValue() slog.Value { panic("a LogValuer must not be resolved") }

func TestALogLineKeepsWhatAndWhyAndNothingHostile(t *testing.T) {
	events := diagnosticstest.Capture(t)
	cause := &os.PathError{Op: "open", Path: "/home/hostile-user/secret-file", Err: syscall.ENOSPC}
	diagnosticlog.TryWarn("the recording index could not be written", "error", cause,
		"path", "/home/hostile-user", "name", "hostile-laptop", "address", "10.9.8.7", "env", "TOKEN=hostile",
		"reason", "hostile words here", "code", "/hostile", "stage", "Hostile-Stage", "kind", "hostile9",
		"output", errors.New("hostile terminal text"), "valuer", hostileValuer{})
	slog.Warn(fmt.Sprintf("could not read %s", "/home/hostile-user/notes"), "error", errors.New("hostile-token-abc123"))
	got := events()
	diagnosticstest.Wants(t, got, `"message":"the recording index could not be written"`, `"cause":"resource_exhausted"`, `"error_type":`, `"errno":`)
	for _, secret := range []string{"hostile", "secret-file", "10.9.8.7", "TOKEN", "abc123"} {
		if strings.Contains(strings.ToLower(got), strings.ToLower(secret)) {
			t.Errorf("%q left the machine:\n%s", secret, got)
		}
	}
}

func TestRoutineLinesDoNotPushOutAFailure(t *testing.T) {
	events := diagnosticstest.Capture(t)
	slog.Warn("the recording index could not be written", "error", syscall.ENOSPC)
	got := events()
	diagnosticstest.Wants(t, got, `"cause":"resource_exhausted"`)
	if strings.Count(got, "resource_exhausted") != 1 {
		t.Fatalf("the failure is in the bundle more than once:\n%s", got)
	}
}
