//go:build windows

package windowsopenssh

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows/svc"
)

const (
	covR3win19InstalledSID = "S-1-5-21-111-222-333-1001"
	covR3win19OtherSID     = "S-1-5-21-111-222-333-1002"
)

func covR3win19SetInstalledOwner(t *testing.T, sid string) {
	t.Helper()
	previous := InstalledOwnerSID
	t.Cleanup(func() { InstalledOwnerSID = previous })
	InstalledOwnerSID = func() (string, error) { return sid, nil }
}

func TestCovR3Win19RunServiceHostRefusesBeforeServiceDispatch(t *testing.T) {
	dir := t.TempDir()
	absSSHD := filepath.Join(dir, "sshd.exe")
	absConfig := filepath.Join(dir, "sshd_config")
	cases := []struct {
		name        string
		serviceName string
		sshdPath    string
		configPath  string
		ownerSID    string
		installed   string
		want        error
	}{
		{name: "relative sshd path", serviceName: ServiceName, sshdPath: "sshd.exe", configPath: absConfig, ownerSID: covR3win19InstalledSID, installed: covR3win19InstalledSID, want: ErrInvalidConfig},
		{name: "relative config path", serviceName: ServiceName, sshdPath: absSSHD, configPath: "sshd_config", ownerSID: covR3win19InstalledSID, installed: covR3win19InstalledSID, want: ErrInvalidConfig},
		{name: "invalid owner SID", serviceName: ServiceName, sshdPath: absSSHD, configPath: absConfig, ownerSID: "not-a-sid", installed: covR3win19InstalledSID, want: ErrInvalidConfig},
		{name: "foreign service name", serviceName: "PbForeignService", sshdPath: absSSHD, configPath: absConfig, ownerSID: covR3win19InstalledSID, installed: covR3win19InstalledSID, want: ErrServiceOwnership},
		{name: "owner is not installed owner", serviceName: ServiceName, sshdPath: absSSHD, configPath: absConfig, ownerSID: covR3win19OtherSID, installed: covR3win19InstalledSID, want: ErrServiceOwnership},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			covR3win19SetInstalledOwner(t, tc.installed)
			err := RunServiceHost(tc.serviceName, tc.sshdPath, tc.configPath, tc.ownerSID)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want errors.Is(..., %v)", err, tc.want)
			}
		})
	}

	t.Run("valid args outside a Windows service", func(t *testing.T) {
		covR3win19SetInstalledOwner(t, covR3win19InstalledSID)
		err := RunServiceHost(ServiceName, absSSHD, absConfig, covR3win19InstalledSID)
		if !errors.Is(err, ErrServiceOwnership) {
			t.Fatalf("err = %v, want errors.Is(..., ErrServiceOwnership)", err)
		}
		if errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("err = %v, must not also be ErrInvalidConfig", err)
		}
	})
}

func TestCovR3Win19ExecuteReportsStoppedWhenSSHDCannotStart(t *testing.T) {
	dir := t.TempDir()
	handler := &sshdServiceHandler{
		sshdPath:    filepath.Join(dir, "missing-sshd.exe"),
		configPath:  filepath.Join(dir, "sshd_config"),
		serviceName: ServiceName,
		ownerSID:    covR3win19InstalledSID,
	}
	requests := make(chan svc.ChangeRequest)
	status := make(chan svc.Status, 10)
	type covR3win19ExecuteResult struct {
		again    bool
		exitCode uint32
	}
	done := make(chan covR3win19ExecuteResult, 1)
	go func() {
		again, exitCode := handler.Execute(nil, requests, status)
		done <- covR3win19ExecuteResult{again: again, exitCode: exitCode}
	}()
	var result covR3win19ExecuteResult
	select {
	case result = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Execute did not return after sshd launch failure")
	}
	if !result.again || result.exitCode != 1 {
		t.Fatalf("Execute returned (%v, %d), want (true, 1)", result.again, result.exitCode)
	}
	var states []svc.State
	for len(status) > 0 {
		states = append(states, (<-status).State)
	}
	if len(states) != 2 || states[0] != svc.StartPending || states[1] != svc.Stopped {
		t.Fatalf("statuses = %v, want [StartPending Stopped]", states)
	}
}
