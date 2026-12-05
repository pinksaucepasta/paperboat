//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeServiceManager holds what a failed first pairing started: the user daemon, the account's system units
// and the machine guard, each with a running pb process (E2E G-08 on 2026.12.03.2 kept all of them).
type fakeServiceManager struct {
	units     map[string]bool
	command   string
	purgeErr  error
	cliAtStop bool
}

func (m *fakeServiceManager) install(t *testing.T) {
	t.Helper()
	oldDaemon, oldPurge := removeUserDaemonService, purgeFirstInstall
	t.Cleanup(func() { removeUserDaemonService, purgeFirstInstall = oldDaemon, oldPurge })
	removeUserDaemonService = func(context.Context, string) error {
		delete(m.units, "paperboatd.service")
		return nil
	}
	purgeFirstInstall = func(context.Context, io.Reader, io.Writer, io.Writer) error {
		_, err := os.Stat(m.command)
		m.cliAtStop = err == nil
		if m.purgeErr != nil {
			return m.purgeErr
		}
		for _, unit := range []string{"paperboat-hostd-u1000.service", "paperboat-updated-u1000.service", "paperboat-machineguard.service", "paperboat-machineguard-deny.service"} {
			delete(m.units, unit)
		}
		return nil
	}
}

func newFailedFirstInstall(t *testing.T) (*fakeServiceManager, *workerCommandInstallation) {
	command := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(command, []byte("pb"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := &fakeServiceManager{command: command, units: map[string]bool{}}
	for _, unit := range []string{"paperboatd.service", "paperboat-hostd-u1000.service", "paperboat-updated-u1000.service", "paperboat-machineguard.service", "paperboat-machineguard-deny.service"} {
		m.units[unit] = true
	}
	m.install(t)
	return m, &workerCommandInstallation{commandPath: command}
}

func TestFailedFirstInstallLeavesNoUnitsAndRemovesCLILast(t *testing.T) {
	m, command := newFailedFirstInstall(t)
	if err := rollbackFirstInstall(context.Background(), "/pb", command, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(m.units) != 0 {
		t.Fatalf("units left running after a failed first install: %v", m.units)
	}
	if !m.cliAtStop {
		t.Fatal("pb was removed before the services were stopped")
	}
	if _, err := os.Stat(m.command); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pb command kept after a clean rollback: %v", err)
	}
}

func TestFailedFirstInstallKeepsCLIWhenCleanupFails(t *testing.T) {
	m, command := newFailedFirstInstall(t)
	m.purgeErr = errors.New("sudo refused")
	if err := rollbackFirstInstall(context.Background(), "/pb", command, nil, io.Discard, io.Discard); err == nil {
		t.Fatal("a failed cleanup was reported as success")
	}
	if _, err := os.Stat(m.command); err != nil {
		t.Fatalf("pb removed although services may still run, so pb uninstall cannot: %v", err)
	}
}

// A refused or failed privileged install keeps the user daemon and resume state so the same pair command finishes
// it, and names the pb that ran it as the way to undo instead.
func TestFailedServiceInstallStaysRetryableAndNamesUndo(t *testing.T) {
	refused := &installationStageError{Stage: "service_install", Cause: errAdministratorApproval, Undo: "/tmp/dl/pb"}
	failed := &installationStageError{Stage: "service_install", Cause: &privilegedStepError{Err: errors.New("exit status 1"), Output: "unit failed"}, Undo: "/tmp/dl/pb"}
	for _, err := range []error{refused, failed} {
		message := err.Error()
		if !strings.Contains(message, "retry pairing with the same enrollment token file") || !strings.HasSuffix(message, "run: /tmp/dl/pb uninstall") {
			t.Fatalf("message lacks retry or undo: %q", message)
		}
	}
}

func TestFailedServiceInstallUndoIsQuoted(t *testing.T) {
	err := &installationStageError{Stage: "service_install", Cause: errAdministratorApproval, Undo: "/home/a b/pb"}
	if message := err.Error(); !strings.HasSuffix(message, "run: '/home/a b/pb' uninstall") {
		t.Fatalf("undo not quoted: %q", message)
	}
}
