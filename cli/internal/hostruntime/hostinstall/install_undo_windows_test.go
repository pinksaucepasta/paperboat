//go:build windows

package hostinstall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// installFakes is what sandboxInstall's fakes saw.
type installFakes struct {
	started      int // Paperboat starts
	sshdRemovals int // PaperboatSshd service removals
}

// sandboxInstall points InstallService at scratch Program Files and ProgramData folders and a service name of its
// own, and replaces the steps that would start a real paperboatd or provision OpenSSH: PaperboatSshd's setup
// succeeds, a start of Paperboat is counted, and Paperboat is ready. The real SCM registers the test's service.
func sandboxInstall(t *testing.T) (*mgr.Mgr, *installFakes) {
	t.Helper()
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required")
	}
	windowstest.OwnNewObjectsAsAdministrators(t)
	scratch := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(scratch, "ProgramData", "Paperboat"), filepath.Join(scratch, "run")))
	programFiles, name, start := windowsProgramFiles, paperboatServiceName, startPaperboat
	ready, setup, remove := waitPaperboatReady, setupSSHD, removeSSHDService
	t.Cleanup(func() {
		windowsProgramFiles, paperboatServiceName, startPaperboat = programFiles, name, start
		waitPaperboatReady, setupSSHD, removeSSHDService = ready, setup, remove
	})
	windowsProgramFiles = func() (string, error) { return filepath.Join(scratch, "Program Files"), nil }
	paperboatServiceName = fmt.Sprintf("PaperboatInstallTest%d", os.Getpid())
	fakes := &installFakes{}
	startPaperboat = func(context.Context, *mgr.Mgr, string) error { fakes.started++; return nil }
	waitPaperboatReady = func(context.Context, time.Duration) error { return nil }
	setupSSHD = func(context.Context, windowsopenssh.Config) (windowsopenssh.SetupResult, error) {
		return windowsopenssh.SetupResult{}, nil
	}
	removeSSHDService = func(context.Context, windowsopenssh.Config) error { fakes.sshdRemovals++; return nil }

	manager, err := mgr.Connect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Disconnect() })
	serviceName := paperboatServiceName
	t.Cleanup(func() {
		if service, err := manager.OpenService(serviceName); err == nil {
			if status, err := service.Control(svc.Stop); err == nil && status.State != svc.Stopped {
				waitServiceState(t, service, svc.Stopped)
			}
			_ = service.Delete()
			_ = service.Close()
		}
	})
	return manager, fakes
}

func sandboxRequest() InstallRequest {
	return InstallRequest{User: `DESKTOP\ana`, UserSID: testSID, Home: `C:\Users\ana`, ControlURL: "https://control.example",
		EnrollmentCredential: "pbe-token", OwnerAccountID: "account-1", OwnerEmail: "ana@example.test"}
}

func requireServiceGone(t *testing.T, manager *mgr.Mgr, name string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, found, err := windowsServiceRegistration(manager, name); err == nil && !found {
			return
		}
	}
	t.Fatalf("the %s service is still registered", name)
}

// A first install whose Paperboat never becomes ready removes everything it created: the Paperboat service,
// PaperboatSshd, the install record, the enrollment, pb.exe and Program Files\Paperboat.
func TestFailedFirstWindowsInstallRemovesWhatItCreated(t *testing.T) {
	manager, fakes := sandboxInstall(t)
	notReady := errors.New("paperboatd did not answer")
	waitPaperboatReady = func(context.Context, time.Duration) error { return notReady }

	err := InstallService(context.Background(), sandboxRequest())
	if !errors.Is(err, notReady) || strings.Contains(err.Error(), "undoing") {
		t.Fatalf("InstallService = %v; want only the readiness failure", err)
	}
	if fakes.started != 1 || fakes.sshdRemovals != 1 {
		t.Fatalf("started %d times, PaperboatSshd removed %d times; want 1 and 1", fakes.started, fakes.sshdRemovals)
	}
	if root := filepath.Dir(filepath.Dir(WindowsBinaryPath())); exists(root) {
		t.Fatalf("%s is left after a failed first install", root)
	}
	if _, err := statedir.ReadInstall(); !errors.Is(err, statedir.ErrNotInstalled) {
		t.Fatalf("the install record is left after a failed first install: %v", err)
	}
	for _, leftover := range []string{WindowsEnrollmentFile(), previousCopy(WindowsEnrollmentFile()), previousCopy(statedir.InstallFile())} {
		if exists(leftover) {
			t.Fatalf("%s is left after a failed first install", leftover)
		}
	}
	requireServiceGone(t, manager, paperboatServiceName)
}

// A reinstall whose new Paperboat never becomes ready puts the previous pb.exe, install record and service
// registration back and starts the previous service, which it had stopped, again on its own image.
func TestFailedWindowsReinstallRestoresThePreviousServiceAndImage(t *testing.T) {
	manager, fakes := sandboxInstall(t)
	binary := WindowsBinaryPath()
	if err := prepareWindowsBinaryDir(); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	// Bytes after the PE image do not stop it from running, and tell the previous image from the new one.
	previousImage := append(image, "previous pb.exe"...)
	if err := os.WriteFile(binary, previousImage, 0o755); err != nil {
		t.Fatal(err)
	}
	previousRecord := installRecord(sandboxRequest(), time.Now())
	previousRecord.LoginUser = `DESKTOP\previous`
	if err := PrepareWindowsStateDirs(previousRecord); err != nil {
		t.Fatal(err)
	}
	if err := statedir.WriteInstall(previousRecord); err != nil {
		t.Fatal(err)
	}
	service, err := manager.CreateService(paperboatServiceName, binary,
		mgr.Config{StartType: mgr.StartManual, DisplayName: paperboatServiceName}, "-test.run=^TestHelperRunsAsTheTestService$")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	if err := startWindowsService(context.Background(), manager, paperboatServiceName); err != nil {
		t.Fatal(err)
	}
	waitServiceState(t, service, svc.Running)
	notReady := errors.New("paperboatd did not answer")
	waitPaperboatReady = func(context.Context, time.Duration) error { return notReady }

	err = InstallService(context.Background(), sandboxRequest())
	if !errors.Is(err, notReady) || strings.Contains(err.Error(), "undoing") {
		t.Fatalf("InstallService = %v; want only the readiness failure", err)
	}
	if fakes.started != 1 {
		t.Fatalf("the new Paperboat was started %d times; want 1", fakes.started)
	}
	if got, err := os.ReadFile(binary); err != nil || !bytes.Equal(got, previousImage) {
		t.Fatalf("pb.exe is not the previous image after a failed reinstall (%v)", err)
	}
	if record, err := statedir.ReadInstall(); err != nil || record.LoginUser != previousRecord.LoginUser {
		t.Fatalf("install record after a failed reinstall = %+v, %v; want the previous one", record, err)
	}
	config, found, err := windowsServiceRegistration(manager, paperboatServiceName)
	if err != nil || !found || !strings.Contains(config.BinaryPathName, "TestHelperRunsAsTheTestService") || config.StartType != mgr.StartManual {
		t.Fatalf("registration after a failed reinstall = %+v, %v, %v; want the previous one", config, found, err)
	}
	waitServiceState(t, service, svc.Running)
	for _, leftover := range []string{previousCopy(binary), binary + ".new", previousCopy(statedir.InstallFile())} {
		if exists(leftover) {
			t.Fatalf("%s is left after a failed reinstall", leftover)
		}
	}
}

// A PaperboatSshd setup that fails stops the install before Paperboat starts, names the step, and undoes what the
// install had done so far, including the half-made PaperboatSshd.
func TestWindowsInstallStopsAtAFailedSSHSetupAndNamesTheStep(t *testing.T) {
	manager, fakes := sandboxInstall(t)
	sshFailure := errors.New("the OpenSSH package was refused")
	setupSSHD = func(context.Context, windowsopenssh.Config) (windowsopenssh.SetupResult, error) {
		return windowsopenssh.SetupResult{}, sshFailure
	}

	err := InstallService(context.Background(), sandboxRequest())
	if !errors.Is(err, sshFailure) || !strings.Contains(err.Error(), "setting up PaperboatSshd") {
		t.Fatalf("InstallService = %v; want the PaperboatSshd step named", err)
	}
	if fakes.started != 0 {
		t.Fatal("Paperboat was started after PaperboatSshd's setup failed")
	}
	if fakes.sshdRemovals != 1 {
		t.Fatalf("PaperboatSshd removed %d times; want 1", fakes.sshdRemovals)
	}
	if root := filepath.Dir(filepath.Dir(WindowsBinaryPath())); exists(root) {
		t.Fatalf("%s is left after a failed first install", root)
	}
	requireServiceGone(t, manager, paperboatServiceName)
}

// The undo of a failed install removes only the PaperboatSshd service: the managed SSH host keys stay, so the next
// install keeps this machine's SSH identity.
func TestFailedWindowsInstallKeepsTheManagedSSHHostKeys(t *testing.T) {
	_, fakes := sandboxInstall(t)
	var hostKey string
	setupSSHD = func(_ context.Context, config windowsopenssh.Config) (windowsopenssh.SetupResult, error) {
		hostKey = filepath.Join(config.StateRoot, "hostkeys", "ssh_host_ed25519_key")
		if err := os.MkdirAll(filepath.Dir(hostKey), 0o700); err != nil {
			return windowsopenssh.SetupResult{}, err
		}
		return windowsopenssh.SetupResult{CreatedHostKey: true}, os.WriteFile(hostKey, []byte("host key"), 0o600)
	}
	removeSSHDService = func(context.Context, windowsopenssh.Config) error {
		fakes.sshdRemovals++
		_, err := os.Stat(hostKey) // the service goes while its key is still there
		return err
	}
	notReady := errors.New("paperboatd did not answer")
	waitPaperboatReady = func(context.Context, time.Duration) error { return notReady }

	err := InstallService(context.Background(), sandboxRequest())
	if !errors.Is(err, notReady) || strings.Contains(err.Error(), "undoing") {
		t.Fatalf("InstallService = %v; want only the readiness failure", err)
	}
	if fakes.sshdRemovals != 1 {
		t.Fatalf("PaperboatSshd removed %d times; want 1", fakes.sshdRemovals)
	}
	if got, err := os.ReadFile(hostKey); err != nil || string(got) != "host key" {
		t.Fatalf("the managed SSH host key after a failed install = %q, %v; want it kept", got, err)
	}
}
