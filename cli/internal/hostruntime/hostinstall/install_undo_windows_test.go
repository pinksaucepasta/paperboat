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

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// installFakes is what sandboxInstall's fakes saw.
type installFakes struct {
	started      int // Paperboat starts
	sshdRemovals int // PaperboatSshd service removals
	machine      *machineFakes
}

// sandboxSerial gives each sandbox its own service names: a deleted service's name may stay taken for a while.
var sandboxSerial int

// sandboxInstall points InstallService at scratch Program Files and ProgramData folders and service names of its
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
	// The real C:\Program Files and C:\ProgramData always exist (and are Administrators-owned):
	// prepareWindowsBinaryDir and PrepareWindowsStateDirs create their first level with a single Mkdir, so the
	// sandbox must create the parents first, owned as the installer leaves them.
	makeAdministratorsOwnedTreeRoot(t, filepath.Join(scratch, "Program Files"))
	makeAdministratorsOwnedTreeRoot(t, filepath.Join(scratch, "ProgramData"))
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(scratch, "ProgramData", "Paperboat"), filepath.Join(scratch, "run")))
	programFiles, name, sshdName, start := windowsProgramFiles, paperboatServiceName, sshdServiceName, startPaperboat
	ready, setup, remove := waitPaperboatReady, setupSSHD, removeSSHDService
	t.Cleanup(func() {
		windowsProgramFiles, paperboatServiceName, sshdServiceName, startPaperboat = programFiles, name, sshdName, start
		waitPaperboatReady, setupSSHD, removeSSHDService = ready, setup, remove
	})
	windowsProgramFiles = func() (string, error) { return filepath.Join(scratch, "Program Files"), nil }
	sandboxSerial++
	paperboatServiceName = fmt.Sprintf("PaperboatInstallTest%d-%d", os.Getpid(), sandboxSerial)
	sshdServiceName = fmt.Sprintf("PaperboatSshdInstallTest%d-%d", os.Getpid(), sandboxSerial)
	fakes := &installFakes{machine: fakeMachineIntegration(t)}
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
	names := []string{paperboatServiceName, sshdServiceName}
	t.Cleanup(func() {
		for _, name := range names {
			if service, err := manager.OpenService(name); err == nil {
				if status, err := service.Control(svc.Stop); err == nil && status.State != svc.Stopped {
					waitServiceState(t, service, svc.Stopped)
				}
				_ = service.Delete()
				_ = service.Close()
			}
		}
	})
	return manager, fakes
}

// sandboxRequest carries the running test binary's digest: InstallService installs the pinned running image only
// when it matches.
func sandboxRequest() InstallRequest {
	request := InstallRequest{User: `DESKTOP\ana`, UserSID: testSID, Home: `C:\Users\ana`, ControlURL: "https://control.example",
		EnrollmentCredential: "pbe-token", OwnerAccountID: "account-1", OwnerEmail: "ana@example.test"}
	if executable, err := os.Executable(); err == nil {
		request.SourceLength, request.SourceSHA256, _ = installsource.Digest(executable)
	}
	return request
}

func requireServiceGone(t *testing.T, manager *mgr.Mgr, name string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, found, err := readWindowsService(manager, name); err == nil && !found {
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

// installPreviousPaperboat puts a previous installation in the sandbox: a pb.exe that runs as the test service, an
// install record for another login user, and the Paperboat service on manual start, running that pb.exe.
func installPreviousPaperboat(t *testing.T, manager *mgr.Mgr) (service *mgr.Service, image []byte, record statedir.Install) {
	t.Helper()
	binary := WindowsBinaryPath()
	if err := prepareWindowsBinaryDir(); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if image, err = os.ReadFile(executable); err != nil {
		t.Fatal(err)
	}
	// Bytes after the PE image do not stop it from running, and tell the previous image from the new one.
	image = append(image, "previous pb.exe"...)
	if err := os.WriteFile(binary, image, 0o755); err != nil {
		t.Fatal(err)
	}
	record = installRecord(sandboxRequest(), time.Now())
	record.LoginUser = `DESKTOP\previous`
	if err := PrepareWindowsStateDirs(record); err != nil {
		t.Fatal(err)
	}
	if err := statedir.WriteInstall(record); err != nil {
		t.Fatal(err)
	}
	service = createTestService(t, manager, paperboatServiceName, binary)
	if err := startWindowsService(context.Background(), manager, paperboatServiceName); err != nil {
		t.Fatal(err)
	}
	waitServiceState(t, service, svc.Running)
	return service, image, record
}

// createTestService registers name on manual start, running executable as TestHelperRunsAsTheTestService.
func createTestService(t *testing.T, manager *mgr.Mgr, name, executable string) *mgr.Service {
	t.Helper()
	service, err := manager.CreateService(name, executable,
		mgr.Config{StartType: mgr.StartManual, DisplayName: name}, "-test.run=^TestHelperRunsAsTheTestService$")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	return service
}

// A reinstall whose new Paperboat never becomes ready puts the previous pb.exe, install record and service
// registration back and starts the previous service, which it had stopped, again on its own image.
func TestFailedWindowsReinstallRestoresThePreviousServiceAndImage(t *testing.T) {
	manager, fakes := sandboxInstall(t)
	service, previousImage, previousRecord := installPreviousPaperboat(t, manager)
	binary := WindowsBinaryPath()
	notReady := errors.New("paperboatd did not answer")
	readyCalls := 0
	waitPaperboatReady = func(context.Context, time.Duration) error {
		if readyCalls++; readyCalls == 1 {
			return notReady // the new Paperboat; the previous one, started again by the undo, is ready
		}
		return nil
	}

	err := InstallService(context.Background(), sandboxRequest())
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
	state, found, err := readWindowsService(manager, paperboatServiceName)
	if err != nil || !found || !strings.Contains(state.config.BinaryPathName, "TestHelperRunsAsTheTestService") || state.config.StartType != mgr.StartManual {
		t.Fatalf("registration after a failed reinstall = %+v, %v, %v; want the previous one", state.config, found, err)
	}
	waitServiceState(t, service, svc.Running)
	for _, leftover := range []string{previousCopy(binary), binary + ".new", previousCopy(statedir.InstallFile())} {
		if exists(leftover) {
			t.Fatalf("%s is left after a failed reinstall", leftover)
		}
	}
}

// AB2: the owner disabled a running Paperboat; a reinstall stops it and then fails. The undo restores the disabled
// registration, which SCM refuses to start (1058): the previous service must still run again, and end disabled.
func TestFailedWindowsReinstallRestartsAPreviouslyDisabledRunningService(t *testing.T) {
	manager, _ := sandboxInstall(t)
	service, _, _ := installPreviousPaperboat(t, manager)
	if err := setWindowsServiceStartType(manager, paperboatServiceName, mgr.StartDisabled); err != nil {
		t.Fatal(err)
	}
	notReady := errors.New("paperboatd did not answer")
	readyCalls := 0
	waitPaperboatReady = func(context.Context, time.Duration) error {
		if readyCalls++; readyCalls == 1 {
			return notReady
		}
		return nil
	}

	err := InstallService(context.Background(), sandboxRequest())
	if !errors.Is(err, notReady) || strings.Contains(err.Error(), "undoing") {
		t.Fatalf("InstallService = %v; want only the readiness failure", err)
	}
	waitServiceState(t, service, svc.Running)
	if state, found, err := readWindowsService(manager, paperboatServiceName); err != nil || !found || state.config.StartType != mgr.StartDisabled {
		t.Fatalf("start type after the undo = %+v, %v, %v; want disabled", state.config.StartType, found, err)
	}
}

// The undo of a failed reinstall waits for the previous Paperboat it started again, as the Unix undo does
// ("the previous service": startUnit, then waitReady); a previous service that is not ready either is reported
// beside the install's own failure, never instead of it.
func TestFailedWindowsReinstallWaitsForThePreviousServiceToBeReady(t *testing.T) {
	manager, _ := sandboxInstall(t)
	installPreviousPaperboat(t, manager)
	notReady := errors.New("paperboatd did not answer")
	readyCalls := 0
	waitPaperboatReady = func(context.Context, time.Duration) error { readyCalls++; return notReady }

	err := InstallService(context.Background(), sandboxRequest())
	if !errors.Is(err, notReady) || !strings.Contains(err.Error(), "undoing the stopped Paperboat service") {
		t.Fatalf("InstallService = %v; want the readiness failure and the previous service's", err)
	}
	if readyCalls != 2 {
		t.Fatalf("readiness asked %d times; want 2 (the new Paperboat, then the previous one)", readyCalls)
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

// A PaperboatSshd registered before the install, which a failed setup changed in place (registration, recovery,
// access list, sshd_config, whether it runs), is put back as it was, running or stopped; it is never removed.
func TestFailedWindowsInstallRestoresTheExistingPaperboatSshd(t *testing.T) {
	for _, wasRunning := range []bool{true, false} {
		t.Run(fmt.Sprintf("running=%v", wasRunning), func(t *testing.T) {
			manager, fakes := sandboxInstall(t)
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			sshd := createTestService(t, manager, sshdServiceName, executable)
			if wasRunning {
				if err := startWindowsService(context.Background(), manager, sshdServiceName); err != nil {
					t.Fatal(err)
				}
				waitServiceState(t, sshd, svc.Running)
			}
			dacl := func() string {
				descriptor, err := windows.GetSecurityInfo(sshd.Handle, windows.SE_SERVICE, windows.DACL_SECURITY_INFORMATION)
				if err != nil {
					t.Fatal(err)
				}
				return descriptor.String()
			}
			previousDACL := dacl()
			previous, _, err := readWindowsService(manager, sshdServiceName)
			if err != nil {
				t.Fatal(err)
			}
			sshdConfig := filepath.Join(windowsSSHDConfig(testSID).StateRoot, "sshd_config")
			if err := os.MkdirAll(filepath.Dir(sshdConfig), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(sshdConfig, []byte("previous sshd_config\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			sshFailure := errors.New("PaperboatSshd did not answer on its port")
			setupSSHD = func(ctx context.Context, config windowsopenssh.Config) (windowsopenssh.SetupResult, error) {
				// What windowsopenssh.Setup changes on an existing PaperboatSshd before its health check fails.
				changed, err := sshd.Config()
				if err != nil {
					return windowsopenssh.SetupResult{}, err
				}
				changed.StartType = mgr.StartAutomatic
				changed.BinaryPathName += " -test.count=1"
				if err := sshd.UpdateConfig(changed); err != nil {
					return windowsopenssh.SetupResult{}, err
				}
				if err := sshd.SetRecoveryActions(windowsServiceRecovery(), 60); err != nil {
					return windowsopenssh.SetupResult{}, err
				}
				if err := setWindowsServiceDACL(sshd.Handle, windowsServiceSDDL); err != nil {
					return windowsopenssh.SetupResult{}, err
				}
				if err := atomicfile.Write(sshdConfig, []byte("new sshd_config\n"), atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1}); err != nil {
					return windowsopenssh.SetupResult{}, err
				}
				if wasRunning {
					_, err = stopWindowsServiceIfRunning(ctx, manager, config.ServiceName)
				} else {
					err = startWindowsService(ctx, manager, config.ServiceName)
				}
				return windowsopenssh.SetupResult{}, errors.Join(sshFailure, err)
			}

			err = InstallService(context.Background(), sandboxRequest())
			if !errors.Is(err, sshFailure) || strings.Contains(err.Error(), "undoing") {
				t.Fatalf("InstallService = %v; want only the PaperboatSshd failure", err)
			}
			if fakes.sshdRemovals != 0 {
				t.Fatal("a PaperboatSshd that existed before the install was removed")
			}
			state, found, err := readWindowsService(manager, sshdServiceName)
			if err != nil || !found || state.config.StartType != mgr.StartManual || state.config.BinaryPathName != previous.config.BinaryPathName {
				t.Fatalf("PaperboatSshd registration after the undo = %+v, %v, %v; want the previous one", state.config, found, err)
			}
			if len(state.recovery) != 0 {
				t.Fatalf("PaperboatSshd recovery after the undo = %v; want none, as before", state.recovery)
			}
			if got := dacl(); got != previousDACL {
				t.Fatalf("PaperboatSshd access list after the undo = %s; want %s", got, previousDACL)
			}
			if got, err := os.ReadFile(sshdConfig); err != nil || string(got) != "previous sshd_config\n" {
				t.Fatalf("sshd_config after the undo = %q, %v; want the previous one", got, err)
			}
			if exists(previousCopy(sshdConfig)) {
				t.Fatalf("%s is left after the undo", previousCopy(sshdConfig))
			}
			if wasRunning {
				waitServiceState(t, sshd, svc.Running)
			} else {
				waitServiceState(t, sshd, svc.Stopped)
			}
		})
	}
}

// A failure between staging pb.exe.new and committing it (here the stop wait's context is already cancelled)
// undoes the staged copy itself and puts the stopped previous service back. The install root pre-exists from
// the previous installation, so no root-removal undo is recorded that could mask a missing staged removal.
func TestFailedWindowsInstallAfterStagingLeavesNoStagedFile(t *testing.T) {
	manager, _ := sandboxInstall(t)
	service, previousImage, _ := installPreviousPaperboat(t, manager)
	binary := WindowsBinaryPath()
	staged := binary + ".new"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := InstallService(ctx, sandboxRequest())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("InstallService = %v; want the cancelled stop wait between staging and commit", err)
	}
	if exists(staged) {
		t.Fatalf("%s is left after a failed install between staging and commit", staged)
	}
	if root := filepath.Dir(filepath.Dir(binary)); !exists(root) {
		t.Fatalf("%s is gone; the pre-existing root should have survived, so the staged assertion above is not masked by root removal", root)
	}
	if got, err := os.ReadFile(binary); err != nil || !bytes.Equal(got, previousImage) {
		t.Fatalf("pb.exe changed although the commit never happened (%v)", err)
	}
	waitServiceState(t, service, svc.Running)
}

// win-diff-1 W7: an install that replaces pb.exe stops PaperboatSshd (whose service process runs it) first, so the
// setup starts it on the new image; a healthy running one would otherwise be left on the old image for good.
func TestWindowsReinstallStopsPaperboatSshdBeforeReplacingPbExe(t *testing.T) {
	manager, _ := sandboxInstall(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sshd := createTestService(t, manager, sshdServiceName, executable)
	if err := startWindowsService(context.Background(), manager, sshdServiceName); err != nil {
		t.Fatal(err)
	}
	waitServiceState(t, sshd, svc.Running)
	installPreviousPaperboat(t, manager)
	var atSetup svc.State
	setupSSHD = func(context.Context, windowsopenssh.Config) (windowsopenssh.SetupResult, error) {
		status, err := sshd.Query()
		if err != nil {
			t.Error(err)
		}
		atSetup = status.State
		return windowsopenssh.SetupResult{}, nil
	}
	if err := InstallService(context.Background(), sandboxRequest()); err != nil {
		t.Fatal(err)
	}
	if atSetup != svc.Stopped {
		t.Fatalf("PaperboatSshd was in state %d when pb.exe had been replaced; want stopped", atSetup)
	}
}

// win-diff-1 W9 (review): a foreign service named Paperboat was found only at registration, after the install had
// stopped it, replaced pb.exe and written the record (and its undo then waited two minutes for it to answer). It is
// refused before anything changes.
func TestWindowsInstallRefusesAForeignPaperboatServiceBeforeChangingAnything(t *testing.T) {
	manager, fakes := sandboxInstall(t)
	foreign, err := manager.CreateService(paperboatServiceName, `C:\Windows\System32\cmd.exe`, mgr.Config{StartType: mgr.StartManual}, "/c", "exit")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = foreign.Close() })
	before, err := foreign.Config()
	if err != nil {
		t.Fatal(err)
	}
	err = InstallService(context.Background(), sandboxRequest())
	if err == nil || !strings.Contains(err.Error(), "not Paperboat's") {
		t.Fatalf("InstallService = %v; want the foreign-service refusal", err)
	}
	if exists(WindowsBinaryPath()) || exists(statedir.InstallFile()) || fakes.started != 0 {
		t.Fatal("the install changed the computer before refusing the foreign service")
	}
	if after, err := foreign.Config(); err != nil || after.BinaryPathName != before.BinaryPathName || after.StartType != before.StartType {
		t.Fatalf("the foreign service changed: %+v -> %+v (%v)", before, after, err)
	}
}

// win-diff-1 W7 (review): the undo of a failed reinstall started PaperboatSshd (keepSSHDForUndo) before pb.exe was
// restored, so it ran the failed new image, which the restore then renamed aside. PaperboatSshd runs the installed
// pb.exe here (the previous image, a copy of this test binary); after the undo it runs that path again.
func TestWindowsReinstallUndoStartsPaperboatSshdOnTheRestoredImage(t *testing.T) {
	manager, _ := sandboxInstall(t)
	_, previousImage, _ := installPreviousPaperboat(t, manager)
	binary := WindowsBinaryPath()
	sshd := createTestService(t, manager, sshdServiceName, binary)
	if err := startWindowsService(context.Background(), manager, sshdServiceName); err != nil {
		t.Fatal(err)
	}
	waitServiceState(t, sshd, svc.Running)
	notReady := errors.New("paperboatd did not answer")
	readyCalls := 0
	waitPaperboatReady = func(context.Context, time.Duration) error {
		if readyCalls++; readyCalls == 1 {
			return notReady
		}
		return nil
	}
	if err := InstallService(context.Background(), sandboxRequest()); !errors.Is(err, notReady) {
		t.Fatalf("InstallService = %v; want the readiness failure", err)
	}
	if got, err := os.ReadFile(binary); err != nil || !bytes.Equal(got, previousImage) {
		t.Fatalf("pb.exe is not the previous image after the undo (%v)", err)
	}
	waitServiceState(t, sshd, svc.Running)
	if image := serviceImage(t, sshd); !strings.EqualFold(image, binary) {
		t.Fatalf("PaperboatSshd runs %s after the undo; want %s", image, binary)
	}
}

// serviceImage is the executable path of the service's running process.
func serviceImage(t *testing.T, service *mgr.Service) string {
	t.Helper()
	status, err := service.Query()
	if err != nil {
		t.Fatal(err)
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, status.ProcessId)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(process, 0, &buffer[0], &size); err != nil {
		t.Fatal(err)
	}
	return windows.UTF16ToString(buffer[:size])
}
