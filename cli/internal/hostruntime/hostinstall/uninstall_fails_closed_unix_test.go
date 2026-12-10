//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Restored from main 15fc66e584 (install_unix_test.go:219
// TestFinalizeUninstallFailsClosedBeforeRemovingState). Main's finalizeUninstall halted before removing any
// state when native service removal failed, naming the stage ("uninstall_services"). The one-service uninstall
// (paperboatd_uninstall_unix.go) replaced error propagation with the answering check: a stop failure the
// service manager reports is only safe because the socket check then refuses, removes nothing and names the
// still-answering socket (lines 95-105, ErrStillAnswering). Guard: paperboatd_uninstall_unix.go:96-105.
func TestFinalizeUninstallFailsClosedBeforeRemovingState(t *testing.T) {
	h, commands := testHost(t, "linux")
	installed(t, h)
	binaryBefore, err := os.ReadFile(h.binary)
	if err != nil {
		t.Fatal(err)
	}
	recordBefore, err := os.ReadFile(statedir.InstallFile())
	if err != nil {
		t.Fatal(err)
	}
	unitBefore, err := os.ReadFile(h.unitPath)
	if err != nil {
		t.Fatal(err)
	}
	// The service manager's stop fails, so the daemon still answers on its socket.
	listen(t, statedir.WorkSocket())
	stopErr := errors.New("native service removal failed")
	run := h.run
	h.run = func(ctx context.Context, name string, args ...string) error {
		if name == "systemctl" && strings.Join(args, " ") == "stop paperboatd.service" {
			return stopErr
		}
		return run(ctx, name, args...)
	}
	*commands = nil

	err = h.uninstall(t.Context())
	if !errors.Is(err, ErrStillAnswering) {
		t.Fatalf("uninstall after a failed service stop: want ErrStillAnswering, got %v", err)
	}
	if message := err.Error(); !strings.Contains(message, statedir.WorkSocket()) || !strings.Contains(message, "nothing was removed") {
		t.Fatalf("the refusal does not name the answering socket and that nothing was removed: %s", message)
	}
	for path, before := range map[string][]byte{h.binary: binaryBefore, statedir.InstallFile(): recordBefore, h.unitPath: unitBefore} {
		body, readErr := os.ReadFile(path)
		if readErr != nil || string(body) != string(before) {
			t.Errorf("%s changed although the service removal failed: %q %v", path, body, readErr)
		}
	}
	if _, err := os.Lstat(statedir.WorkSocket()); err != nil {
		t.Errorf("the answering socket was removed: %v", err)
	}
	// The refused uninstall puts the service back, as it was left.
	if last := (*commands)[len(*commands)-1]; last != "systemctl restart paperboatd.service" {
		t.Fatalf("the service was not started again after the refusal: %q", *commands)
	}
}
