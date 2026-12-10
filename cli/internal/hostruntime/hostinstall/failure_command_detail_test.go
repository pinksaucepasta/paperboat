//go:build linux || darwin

package hostinstall

import (
	"errors"
	"strings"
	"testing"
)

type fakeCommandFailure struct{}

func (fakeCommandFailure) Error() string         { return "systemctl: exit status 1: private output" }
func (fakeCommandFailure) FailureDetail() string { return "systemctl exit 1: Job canceled." }

// An uninstall stage's failure names the external command's tool, exit code and reason under its step message.
func TestFailureDetailNamesAnExternalCommandsReason(t *testing.T) {
	err := hostInstallFailure("removing the Paperboat installation failed", errors.Join(fakeCommandFailure{}, errors.New("cleanup")))
	if detail := FailureDetail(err); !strings.Contains(detail, "removing the Paperboat installation failed: systemctl exit 1: Job canceled.") {
		t.Fatalf("detail = %q", detail)
	}
}
