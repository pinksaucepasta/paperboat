//go:build windows

package hostinstall

import (
	"errors"
	"reflect"
	"testing"
)

// G-13 2026-12-14: uninstall terminated every pb.exe before removing PaperboatSshd, whose wrapper is pb.exe, so the
// service manager logged "Paperboat OpenSSH Server service terminated unexpectedly" and restarted it 5 s later in the
// middle of the removal. PaperboatSshd now stops through the service manager before any process is terminated.
func TestUninstallStopsPaperboatSshdBeforeTerminatingProcesses(t *testing.T) {
	var order []string
	step := func(name string, err error) func() error {
		return func() error { order = append(order, name); return err }
	}
	sshdFailure := errors.New("PaperboatSshd still registered")
	sshdErr, err := stopInstalledPrograms(step("paperboat", nil), step("sshd", sshdFailure), step("terminate", nil))
	if want := []string{"paperboat", "sshd", "terminate"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	if !errors.Is(sshdErr, sshdFailure) || err != nil {
		t.Fatalf("sshdErr = %v, err = %v: PaperboatSshd's failure must stay apart (it keeps pb.exe)", sshdErr, err)
	}
}
