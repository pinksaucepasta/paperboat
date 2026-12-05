//go:build windows

package hostinstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"golang.org/x/sys/windows"
)

func TestWindowsAwaitingEnrollmentConfigRequiresSuppliedSource(t *testing.T) {
	ownerSID := "S-1-5-21-1-2-3-1001"
	instance, err := WindowsInstanceForSID(ownerSID)
	if err != nil {
		t.Fatal(err)
	}
	source := installsource.Source{Version: "dev", Platform: "windows", Architecture: runtime.GOARCH, SHA256: strings.Repeat("0", 64), Length: 1, Distribution: installsource.Custom}
	tokenPath, err := WindowsInstanceTokenPath(instance)
	if err != nil {
		t.Fatal(err)
	}
	config := WindowsRuntimeConfig{Schema: windowsConfigSchema, Instance: instance, OwnerSID: ownerSID, User: "tester", StateRoot: `C:\State`, Workspace: `C:\Users\tester`, ListenAddress: "127.0.0.1:8080", EnrollmentPending: true, TokenFile: tokenPath, Source: source, HostdSocket: testWindowsHostdSocket(t, instance, source)}
	if !validWindowsConfig(config) {
		t.Fatal("valid awaiting-enrollment declaration was rejected")
	}
	canonical, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"setup_mode":"host",`, `"setup_roles":["host"],`} {
		input := []byte(strings.Replace(string(canonical), "{", "{"+field, 1))
		if _, err := decodeWindowsRuntimeConfig(input); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("obsolete config accepted: %v", err)
		}
	}
	loaded, err := decodeWindowsRuntimeConfig(canonical)
	if err != nil || loaded.OwnerSID != config.OwnerSID || loaded.Source != config.Source {
		t.Fatal("canonical declaration lost owner or artifact")
	}
	config.Source = installsource.Source{}
	if validWindowsConfig(config) {
		t.Fatal("runtime declaration without supplied source was accepted")
	}
}

func TestFreshStandaloneInstallVerifiesBeforeCleanup(t *testing.T) {
	previousAdministrator := isAdministratorForStandaloneInstall
	previousVerify := verifyStandaloneReleaseForInstall
	previousPurge := purgeStandaloneInstall
	previousRelease := buildinfo.DefaultReleaseURL
	t.Cleanup(func() {
		isAdministratorForStandaloneInstall = previousAdministrator
		verifyStandaloneReleaseForInstall = previousVerify
		purgeStandaloneInstall = previousPurge
		buildinfo.DefaultReleaseURL = previousRelease
	})
	buildinfo.DefaultReleaseURL = "https://releases.example.test/downloads/" // a release build carries its release host
	verificationCalled, recoveryCalled, purgeCalled := false, false, false
	want := errors.New("signed release rejected")
	isAdministratorForStandaloneInstall = func() bool { return true }
	verifyStandaloneReleaseForInstall = func(context.Context, string, bootstrap.ArtifactTarget) (releaseindex.Target, error) {
		verificationCalled = true
		return releaseindex.Target{}, want
	}
	purgeStandaloneInstall = func(context.Context) error {
		purgeCalled = true
		return nil
	}
	source := filepath.Join(t.TempDir(), "pb.exe")
	err := installStandaloneBinary(context.Background(), source, "2026.09.05.1", true, func() error {
		recoveryCalled = true
		return nil
	})
	if !verificationCalled || !errors.Is(err, want) || recoveryCalled || purgeCalled {
		t.Fatalf("verification=%t error=%v recovery=%t purge=%t", verificationCalled, err, recoveryCalled, purgeCalled)
	}
}

func TestStaleWindowsRuntimeProcessScriptIncludesEveryInstalledRuntimeRole(t *testing.T) {
	pattern := regexp.MustCompile(staleWindowsRuntimeProcessPattern)
	tests := []struct {
		name string
		line string
		want bool
	}{
		{name: "hostd", line: `"C:\\Program Files\\Paperboat\\bin\\pb.exe" __runtime-hostd`, want: true},
		{name: "worker", line: `"C:\\Program Files\\Paperboat\\bin\\pb.exe" __runtime-worker`, want: true},
		{name: "config worker", line: `"C:\Program Files\Paperboat\bin\pb.exe" daemon __runtime-config --instance u123`, want: true},
		{name: "updated", line: `"C:\\Program Files\\Paperboat\\bin\\pb.exe" __runtime-updated`, want: true},
		{name: "local daemon supervisor", line: `"C:\\Program Files\\Paperboat\\bin\\pb.exe" __runtime-local-daemon`, want: true},
		{name: "local daemon worker", line: `"C:\\Program Files\\Paperboat\\bin\\pb.exe" __local-daemon --server https://api.example.test`, want: true},
		{name: "managed ssh", line: `"C:\\Program Files\\Paperboat\\bin\\pb.exe" __windows-sshd-service --sshd sshd.exe`, want: true},
		{name: "unrelated pb process", line: `"C:\\Program Files\\Paperboat\\bin\\pb.exe" --version`, want: false},
		{name: "unrelated runtime command", line: `"C:\\Program Files\\Paperboat\\bin\\pb.exe" __runtime-client`, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := pattern.MatchString(test.line); got != test.want {
				t.Fatalf("pattern match=%t for %q, want %t", got, test.line, test.want)
			}
		})
	}
	handover := regexp.MustCompile(staleWindowsHandoverProcessPattern)
	for _, test := range tests {
		keep := test.name == "hostd" || test.name == "worker"
		if got := handover.MatchString(test.line); got != (test.want && !keep) {
			t.Fatalf("handover sweep match=%t for %q; the serving hostd and worker must stay", got, test.line)
		}
	}
	if !strings.Contains(staleWindowsRuntimeProcessScript, staleWindowsRuntimeProcessPattern) {
		t.Fatal("stale runtime process script does not use the bounded runtime-role pattern")
	}
}

func TestWindowsSSHServiceSetPreservesUnifiedInstallation(t *testing.T) {
	layout, err := service.WindowsUserLayout("S-1-5-21-1-2-3-4")
	if err != nil {
		t.Fatal(err)
	}
	previousRoot := windowsProgramDataRoot
	windowsProgramDataRoot = filepath.Join(t.TempDir(), "Paperboat")
	t.Cleanup(func() { windowsProgramDataRoot = previousRoot })
	root, err := WindowsInstanceRoot(layout.Instance)
	if err != nil {
		t.Fatal(err)
	}
	tokenPath, err := WindowsInstanceTokenPath(layout.Instance)
	if err != nil {
		t.Fatal(err)
	}
	ownerSID := "S-1-5-21-1-2-3-4"
	source := installsource.Source{Version: "fixture", Platform: "windows", Architecture: runtime.GOARCH, SHA256: strings.Repeat("0", 64), Length: 1, Distribution: installsource.Custom}
	declaration := WindowsRuntimeConfig{Schema: windowsConfigSchema, Instance: layout.Instance, OwnerSID: ownerSID, User: "fixture", StateRoot: filepath.Join(root, "state"), Workspace: filepath.Join(root, "workspace"), ListenAddress: "127.0.0.1:8080", EnrollmentPending: true, TokenFile: tokenPath, Source: source, HostdSocket: testWindowsHostdSocket(t, layout.Instance, source)}
	if err := os.MkdirAll(filepath.Dir(root), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeWindowsConfigAt(declaration, root); err != nil {
		t.Fatal(err)
	}
	if err := ensureWindowsTokenAt(tokenPath, ownerSID); err != nil {
		t.Fatal(err)
	}
	pinned, err := WindowsPinnedSourcePath(layout, source) // a custom build is pinned by its bytes, not its version
	if err != nil {
		t.Fatal(err)
	}
	previousRemoveService, previousRemoveState, previousSetup := removePaperboatSSHService, removePaperboatSSHState, setupPaperboatSSH
	t.Cleanup(func() {
		removePaperboatSSHService = previousRemoveService
		removePaperboatSSHState = previousRemoveState
		setupPaperboatSSH = previousSetup
	})
	var removedService, removedState []windowsopenssh.Config
	var installs []windowsopenssh.Config
	removePaperboatSSHService = func(_ context.Context, config windowsopenssh.Config) error {
		removedService = append(removedService, config)
		return nil
	}
	removePaperboatSSHState = func(_ context.Context, config windowsopenssh.Config) error {
		removedState = append(removedState, config)
		return nil
	}
	setupPaperboatSSH = func(_ context.Context, config windowsopenssh.Config) (windowsopenssh.SetupResult, error) {
		installs = append(installs, config)
		return windowsopenssh.SetupResult{}, nil
	}
	host := Request{OwnerSID: "S-1-5-21-1-2-3-4"}
	if err := removeWindowsSSHBeforeActivation(context.Background(), host, layout); err != nil {
		t.Fatal(err)
	}
	if err := installWindowsSSHAfterActivation(context.Background(), host, layout); err != nil {
		t.Fatal(err)
	}
	client := Request{OwnerSID: host.OwnerSID}
	if err := removeWindowsSSHBeforeActivation(context.Background(), client, layout); err != nil {
		t.Fatal(err)
	}
	if err := installWindowsSSHAfterActivation(context.Background(), client, layout); err != nil {
		t.Fatal(err)
	}
	if len(removedService) != 2 || len(removedState) != 0 || len(installs) != 2 {
		t.Fatalf("machine SSH operations: remove service=%d remove state=%d install=%d", len(removedService), len(removedState), len(installs))
	}
	for _, config := range removedService {
		if config.ServiceExecutable != pinned {
			t.Fatalf("SSH ownership executable: service=%q want=%q", config.ServiceExecutable, pinned)
		}
	}

	if installs[0].ServiceExecutable != pinned || installs[0].InstallRoot != `C:\Program Files\OpenSSH` || installs[0].StateRoot != filepath.Join(WindowsProgramDataRoot(), "users", layout.Instance, "ssh") {
		t.Fatalf("host SSH install=%+v", installs[0])
	}
}

func TestWindowsHostRuntimeFailurePreservesManagedSSHState(t *testing.T) {
	// The real C:\ProgramData\Paperboat, created here with inherited permissions, made every later install on the host refuse.
	previousRoot := windowsProgramDataRoot
	windowsProgramDataRoot = filepath.Join(t.TempDir(), "Paperboat")
	t.Cleanup(func() { windowsProgramDataRoot = previousRoot })
	layout, err := service.WindowsUserLayout("S-1-5-21-1-2-3-4")
	if err != nil {
		t.Fatal(err)
	}
	previousRemoveService, previousRemoveState := removePaperboatSSHService, removePaperboatSSHState
	t.Cleanup(func() {
		removePaperboatSSHService = previousRemoveService
		removePaperboatSSHState = previousRemoveState
	})
	var serviceRemovals, stateRemovals []windowsopenssh.Config
	removePaperboatSSHService = func(_ context.Context, config windowsopenssh.Config) error {
		serviceRemovals = append(serviceRemovals, config)
		if _, err := os.ReadFile(filepath.Join(config.StateRoot, "hostkeys", "ssh_host_ed25519_key.pub")); err != nil {
			return err
		}
		return nil
	}
	removePaperboatSSHState = func(_ context.Context, config windowsopenssh.Config) error {
		stateRemovals = append(stateRemovals, config)
		return nil
	}
	host := Request{OwnerSID: "S-1-5-21-1-2-3-4"}
	sshConfig, configErr := windowsOpenSSHConfig(layout, host.OwnerSID)
	if configErr != nil {
		t.Fatal(configErr)
	}
	hostKeyPath := filepath.Join(sshConfig.StateRoot, "hostkeys", "ssh_host_ed25519_key.pub")
	if err := os.MkdirAll(filepath.Dir(hostKeyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostKeyPath, []byte("ssh-ed25519 AAAA preserved\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cleanupWindowsSSHAfterRuntimeFailure(context.Background(), host, layout); err != nil {
		t.Fatal(err)
	}
	if len(serviceRemovals) != 1 || len(stateRemovals) != 0 {
		t.Fatalf("host cleanup removed service=%d state=%d", len(serviceRemovals), len(stateRemovals))
	}
	client := Request{OwnerSID: host.OwnerSID}
	if err := cleanupWindowsSSHAfterRuntimeFailure(context.Background(), client, layout); err != nil {
		t.Fatal(err)
	}
	if len(serviceRemovals) != 2 || len(stateRemovals) != 0 {
		t.Fatalf("repeat cleanup removed service=%d state=%d", len(serviceRemovals), len(stateRemovals))
	}
	if contents, err := os.ReadFile(hostKeyPath); err != nil || string(contents) != "ssh-ed25519 AAAA preserved\n" {
		t.Fatalf("host key after rollback=%q err=%v", contents, err)
	}
}

func TestWindowsRepairRequestCarriesPersistedReadinessEndpoint(t *testing.T) {
	request := windowsRepairRequest(WindowsRuntimeConfig{
		OwnerSID:      "S-1-5-21-1-2-3-4",
		StateRoot:     `C:\Users\Tester\AppData\Local\Paperboat\runtime`,
		ListenAddress: "127.0.0.1:8080",
	})
	if request.OwnerSID != "S-1-5-21-1-2-3-4" || request.StateRoot == "" || request.HelperListenAddress != "127.0.0.1:8080" {
		t.Fatalf("repair request=%+v", request)
	}
	// A restore of a failed update validates this request: an empty Home made it invalid (Windows test machine, second admin user).
	if request.Home != `C:\Users\Tester\AppData\Local\Paperboat` || !safeAbsolute(request.Home) {
		t.Fatalf("repair request home = %q", request.Home)
	}
}

func TestRunWindowsInstallPhaseReturnsNamedDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	finished := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWindowsInstallPhase(ctx, "stage verified Paperboat runtime", func() error {
			close(started)
			<-finished
			return nil
		})
	}()
	<-started
	cancel()
	err := <-errCh
	if !errors.Is(err, context.Canceled) || err == nil || err.Error() != "stage verified Paperboat runtime" {
		t.Fatalf("phase error = %v", err)
	}
	close(finished)
}

func TestPrepareWindowsLocalDaemonStateRepairsSiblingStateTree(t *testing.T) {
	if !isAdministrator() {
		t.Skip("requires an elevated Windows token")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		t.Fatalf("resolve current user SID: %v", err)
	}
	ownerSID := user.User.Sid.String()
	base := filepath.Join(t.TempDir(), "Paperboat")
	runtimeRoot := filepath.Join(base, "runtime")
	stateRoot := filepath.Join(base, "state")
	if err := os.MkdirAll(runtimeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	staleLock := filepath.Join(stateRoot, "daemon.lock")
	if err := os.WriteFile(staleLock, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	staleSID := "S-1-5-5-999-999"
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	rootHandle, err := openWindowsLocalDaemonStateRoot(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyWindowsHandleOwnedDACL(rootHandle, administrators, windowssecurity.OwnerFullControlDirectoryDACL(staleSID)); err != nil {
		windows.CloseHandle(rootHandle)
		t.Fatalf("seed stale state-root owner and DACL: %v", err)
	}
	if err := windows.CloseHandle(rootHandle); err != nil {
		t.Fatal(err)
	}
	lockHandle, _, err := openWindowsRuntimeObject(staleLock, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyWindowsHandleOwnedDACL(lockHandle, administrators, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;"+staleSID+")"); err != nil {
		windows.CloseHandle(lockHandle)
		t.Fatalf("seed stale lock owner and DACL: %v", err)
	}
	if err := windows.CloseHandle(lockHandle); err != nil {
		t.Fatal(err)
	}
	if !windowssecurity.OwnerMatchesSID(stateRoot, administrators) || !windowssecurity.OwnerMatchesSID(staleLock, administrators) {
		t.Fatal("fixture did not reproduce the Administrators-owned stale state")
	}
	if err := PrepareWindowsLocalDaemonState(runtimeRoot, ownerSID); err != nil {
		t.Fatalf("prepare LocalDaemon state: %v", err)
	}
	if !windowssecurity.OwnerMatchesSID(stateRoot, user.User.Sid) || !windowssecurity.ProtectedDACLMatches(stateRoot, windowsLocalDaemonStateRootDACL(ownerSID)) {
		t.Fatal("LocalDaemon state root was not rebound to the permanent enrolled SID")
	}
	if !windowssecurity.OwnerMatchesSID(staleLock, user.User.Sid) || !windowssecurity.ProtectedDACLMatches(staleLock, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;"+ownerSID+")") {
		t.Fatal("existing LocalDaemon state was not rebound to the permanent enrolled SID")
	}
	if err := os.WriteFile(filepath.Join(stateRoot, "daemon.lock.owner.json.new"), []byte("owner"), 0o600); err != nil {
		t.Fatalf("write state after repair: %v", err)
	}
}

func TestWindowsRollbackRequiresExactNativeBytes(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	source, err := installsource.Inspect(path, "2026.09.30.18", installsource.Official)
	if err != nil {
		t.Fatal(err)
	}
	config := WindowsRuntimeConfig{RollbackSource: &source}
	if err := verifyWindowsRollbackBinary(context.Background(), config, service.Layout{}, path); err != nil {
		t.Fatal(err)
	}
	changed := source
	changed.SHA256 = strings.Repeat("0", 64)
	config.RollbackSource = &changed
	if err := verifyWindowsRollbackBinary(context.Background(), config, service.Layout{}, path); err == nil {
		t.Fatal("same-format wrong rollback payload accepted")
	}
	config.RollbackSource = &source
	config.RollbackSigned = true
	config.Artifact.RepositoryURL = "invalid"
	if err := verifyWindowsRollbackBinary(context.Background(), config, service.Layout{UpdateStateRoot: t.TempDir()}, path); err == nil {
		t.Fatal("signed rollback accepted without authenticated policy")
	}
}

func TestWindowsRollbackProvenanceCannotComeFromClientJSON(t *testing.T) {
	if _, err := Decode(strings.NewReader(`{"rollback_identity":{"Signed":true}}`)); err == nil {
		t.Fatal("client supplied privileged rollback identity")
	}
	ownerSID := "S-1-5-21-1-2-3-1001"
	instance, _ := WindowsInstanceForSID(ownerSID)
	token, _ := WindowsInstanceTokenPath(instance)
	source := installsource.Source{Version: "dev", Platform: "windows", Architecture: runtime.GOARCH, SHA256: strings.Repeat("0", 64), Length: 1, Distribution: installsource.Custom}
	config := WindowsRuntimeConfig{Schema: windowsConfigSchema, Instance: instance, OwnerSID: ownerSID, User: "tester", StateRoot: `C:\State`, Workspace: `C:\Users\tester`, ListenAddress: "127.0.0.1:8080", EnrollmentPending: true, TokenFile: token, Source: source, RollbackSigned: true, HostdSocket: testWindowsHostdSocket(t, instance, source)}
	if validWindowsConfig(config) {
		t.Fatal("signed provenance without identity accepted")
	}
	config.RollbackSource = &source
	if validWindowsConfig(config) {
		t.Fatal("custom source promoted to signed rollback")
	}
	config.RollbackSigned = false
	if !validWindowsConfig(config) {
		t.Fatal("explicit native rollback rejected")
	}
}

// This opt-in check uses the real installed declaration, signed origin, and
// retained recovery slot. It never changes product files or release metadata.
func TestWindowsNativeRecordedSignedRollback(t *testing.T) {
	instance := os.Getenv("PAPERBOAT_TEST_ROLLBACK_INSTANCE")
	if instance == "" {
		t.Skip("requires enrolled native-install recovery slot")
	}
	config, err := LoadWindowsRuntimeConfigForInstance(instance)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := WindowsLayoutForInstance(instance)
	if err != nil {
		t.Fatal(err)
	}
	if !config.RollbackSigned || config.RollbackSource == nil || config.RollbackSource.Version != "2026.09.30.18" {
		t.Fatalf("signed18 recovery identity missing: %+v", config.RollbackSource)
	}
	if err := verifyWindowsRollbackBinary(context.Background(), config, layout, layout.BinaryRollback); err != nil {
		t.Fatal(err)
	}
	if err := verifyWindowsRollbackBinary(context.Background(), config, layout, layout.Binary); err == nil {
		t.Fatal("new native payload accepted as prior signed rollback")
	}
	prior := *config.RollbackSource
	prior.Version = "invalid-release"
	config.RollbackSource = &prior
	if err := verifyWindowsRollbackBinary(context.Background(), config, layout, layout.BinaryRollback); err == nil {
		t.Fatal("rollback version outside signed policy accepted")
	}
}

func TestWindowsNativeSignedRollbackRecovery(t *testing.T) {
	instance := os.Getenv("PAPERBOAT_TEST_ROLLBACK_INSTANCE")
	if instance == "" {
		t.Skip("requires actual packaged native and signed recovery binaries")
	}
	config, err := LoadWindowsRuntimeConfigForInstance(instance)
	if err != nil {
		t.Fatal(err)
	}
	installed, err := WindowsLayoutForInstance(instance)
	if err != nil {
		t.Fatal(err)
	}
	if !config.RollbackSigned || config.RollbackSource == nil {
		t.Fatal("missing signed recovery provenance")
	}
	body, err := os.ReadFile(installed.BinaryRollback)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.RollbackSource.Verify(installed.BinaryRollback); err != nil {
		t.Fatal(err)
	}
	for _, cancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "recover", true: "cancelled-policy"}[cancelled], func(t *testing.T) {
			root := t.TempDir()
			layout := service.Layout{Binary: filepath.Join(root, "pb.exe"), BinaryRollback: filepath.Join(root, "pb.previous.exe"), BinaryStaged: filepath.Join(root, "pb.staged.exe"), UpdateStateRoot: filepath.Join(root, "updated")}
			if err := os.WriteFile(layout.BinaryRollback, body, 0o600); err != nil {
				t.Fatal(err)
			}
			corrupt := []byte("interrupted native executable")
			if err := os.WriteFile(layout.Binary, corrupt, 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if cancelled {
				cancel()
			}
			err := repairWindowsRuntimeBinary(ctx, config, layout)
			if cancelled {
				if err == nil {
					t.Fatal("cancelled signed recovery accepted")
				}
				restored, readErr := os.ReadFile(layout.Binary)
				if readErr != nil || string(restored) != string(corrupt) {
					t.Fatal("failed recovery lost pre-operation bytes")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if err := config.RollbackSource.Verify(layout.Binary); err != nil {
					t.Fatalf("recovered payload identity: %v", err)
				}
				if _, err := os.Stat(layout.Binary + ".repair-quarantine"); !os.IsNotExist(err) {
					t.Fatal("recovery quarantine leaked")
				}
			}
		})
	}
}

// hop-910 (a Windows test VM, 2026-11-11): a scheduled update left the host unavailable for 41 s. Maintenance and the update
// gates were taken before the candidate's session owner and OpenSSH generation started, the generation was prepared
// three times, and the carrier was replaced in a second outage after the install (a Windows test VM: 10.5 s). The activation
// that installWindows runs now prepares while hostd serves, cuts over, and replaces the carrier while the runtime is
// stopped, before the roles start again.
func TestWindowsActivationOrder(t *testing.T) {
	var order []string
	record := func(name string) func(context.Context) error {
		return func(context.Context) error { order = append(order, name); return nil }
	}
	activation := func(carrier bool, cutover func(context.Context) error) windowsActivation {
		return windowsActivation{
			prepareOwner:   record("owner"),
			carrierPresent: func(context.Context) (bool, error) { return carrier, nil },
			prepareSSH: func(_ context.Context, attempts int) error {
				order = append(order, fmt.Sprintf("ssh/%d", attempts))
				return nil
			},
			prestage: record("prestage"), stageCarrier: record("stage-carrier"), cutover: cutover, stop: record("stop"), stage: record("stage"), carrier: record("carrier"), start: record("start"), network: record("network"),
		}
	}
	for _, test := range []struct {
		carrier bool
		want    string
	}{
		{true, "owner,ssh/2,prestage,stage-carrier,cutover,stop,stage,carrier,start,network"},
		// A cold machine has nothing serving to keep and no carrier for the generation until it creates one.
		{false, "owner,prestage,stage-carrier,cutover,stop,stage,carrier,ssh/1,start,network"},
	} {
		order = nil
		if err := activation(test.carrier, record("cutover")).run(context.Background()); err != nil || strings.Join(order, ",") != test.want {
			t.Fatalf("carrier=%v: order %v err %v, want %s", test.carrier, order, err, test.want)
		}
	}
	order = nil
	busy := errors.New("protected work")
	err := activation(true, func(context.Context) error { order = append(order, "cutover"); return busy }).run(context.Background())
	if !errors.Is(err, busy) || strings.Join(order, ",") != "owner,ssh/2,prestage,stage-carrier,cutover" {
		t.Fatalf("refused cutover: order %v err %v, want nothing stopped", order, err)
	}
	// An update whose OpenSSH cannot be obtained stops before anything is staged or stopped: the old generation serves.
	order = nil
	unobtainable := fmt.Errorf("%w: no App Installer", windowsopenssh.ErrInstallerUnavailable)
	failing := activation(true, record("cutover"))
	failing.prepareSSH = func(ctx context.Context, attempts int) error {
		return prepareWindowsSSHWithinAttempts(ctx, attempts, func(context.Context) error { order = append(order, "ssh"); return unobtainable })
	}
	if err := failing.run(context.Background()); !errors.Is(err, windowsopenssh.ErrInstallerUnavailable) || strings.Join(order, ",") != "owner,ssh" {
		t.Fatalf("unobtainable OpenSSH on update: order %v err %v, want stopped after the SSH step", order, err)
	}
}

// The one OpenSSH preparation of an activation runs while hostd serves; a budget it outlives there is retried
// (review of 7f4cc1054: the old post-stop repeats used to cover a transient expiry), and the last one stops the install.
func TestWindowsSSHPreparationRetriesAnExpiredBudget(t *testing.T) {
	budget := windowsSSHPreparationBudget
	t.Cleanup(func() { windowsSSHPreparationBudget = budget })
	windowsSSHPreparationBudget = 20 * time.Millisecond
	expire := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	calls := 0
	err := prepareWindowsSSHWithinAttempts(context.Background(), 2, func(ctx context.Context) error {
		calls++
		if calls == 1 {
			return expire(ctx)
		}
		return nil
	})
	if err != nil || calls != 2 {
		t.Fatalf("expired then prepared: err %v calls %d", err, calls)
	}
	calls = 0
	if err := prepareWindowsSSHWithinAttempts(context.Background(), 2, func(ctx context.Context) error { calls++; return expire(ctx) }); !errors.Is(err, context.DeadlineExceeded) || calls != 2 {
		t.Fatalf("expired twice: err %v calls %d, want the install stopped after 2 attempts", err, calls)
	}
	refused := errors.New("untrusted sshd")
	calls = 0
	if err := prepareWindowsSSHWithinAttempts(context.Background(), 2, func(context.Context) error { calls++; return refused }); !errors.Is(err, refused) || calls != 1 {
		t.Fatalf("refusal: err %v calls %d, want returned without retry", err, calls)
	}
}

// A supplied install stops only the updater up front; hostd and the daemon serve until the cutover (hop-910: the old
// up-front stop of every role was most of the 41-48 s `pb install` gap).
func TestStopWindowsUpdaterStopsOnlyTheUpdater(t *testing.T) {
	restore := stopWindowsServicesFor
	t.Cleanup(func() { stopWindowsServicesFor = restore })
	var stopped []string
	stopWindowsServicesFor = func(_ context.Context, _ string, bases ...string) error {
		stopped = append(stopped, bases...)
		return nil
	}
	if err := StopWindowsUpdater(context.Background(), "S-1-5-21-111-222-333-1001"); err != nil || strings.Join(stopped, ",") != "PaperboatUpdated" {
		t.Fatalf("stopped %v err %v, want only PaperboatUpdated", stopped, err)
	}
}

// Review of eb50ca8f8: TestWindowsActivationOrder pins windowsActivation.run, not what installWindows wires into
// it. This builds the activation with newWindowsActivation, as installWindows does, over recording ops: the steps
// are the real ones in the real order (the carrier staged as a standby before the cutover is the one made active
// in the outage and given the network after the roles start), and finish discards the staged runtime file and
// restores the config worker.
func TestWindowsActivationWiring(t *testing.T) {
	restore := windowsActivationOps
	t.Cleanup(func() { windowsActivationOps = restore })
	var order []string
	note := func(name string) { order = append(order, name) }
	ops := &windowsActivationOps
	ops.prepareOwner = func(context.Context, Request, service.Layout) error { note("owner"); return nil }
	ops.carrierPresent = func(context.Context, string) (bool, error) { note("carrier-present"); return true, nil }
	ops.prepareSSH = func(context.Context, Request) error { note("ssh"); return nil }
	ops.prestage = func(_ context.Context, source, current, rollback string, _ installsource.Source, _ string, _ *releaseindex.Target) (func(context.Context) error, func() error, error) {
		note("prestage")
		return func(context.Context) error { note("publish"); return nil }, func() error { note("discard"); return nil }, nil
	}
	ops.stop = func(context.Context, Request, service.Layout) (func() error, error) {
		note("stop")
		return func() error { note("restore-config-worker"); return nil }, nil
	}
	ops.token = func(path, _ string) error { note("token:" + path); return nil }
	ops.pin = func(context.Context, service.Layout, installsource.Source, string) (string, error) {
		note("pin")
		return `C:\pins\candidate\pb.exe`, nil
	}
	staged := &carrierUpgrade{}
	ops.stageCarrier = func(context.Context, Request) (*carrierUpgrade, error) { note("stage-carrier"); return staged, nil }
	ops.carrier = func(_ context.Context, _ Request, _ service.Layout, upgrade *carrierUpgrade) error {
		note(fmt.Sprintf("carrier:staged=%v", upgrade == staged))
		return nil
	}
	ops.switchCarrier = func(_ context.Context, upgrade *carrierUpgrade) error {
		note(fmt.Sprintf("network:staged=%v", upgrade == staged))
		return nil
	}
	var configuredSocket string
	ops.writeConfig = func(config WindowsRuntimeConfig, _ string) error {
		configuredSocket = config.HostdSocket
		note("config:" + config.TokenFile)
		return nil
	}
	ops.startRoles = func(context.Context, Request, service.Layout, string) error { note("roles"); return nil }
	ops.awaitHostd = func(_ context.Context, config WindowsRuntimeConfig) error {
		socket, tokenFile, ownerSID := config.HostdSocket, config.TokenFile, config.OwnerSID
		// the new generation's own pipe and token, not the handover source's, and the pipe owner the client pins
		if socket == "" || socket != configuredSocket || tokenFile != `C:\root\token` || ownerSID != "S-1-5-21-111-222-333-1001" {
			t.Errorf("awaited socket %q token %q owner %q, want the configured socket %q, C:\\root\\token and the request's owner", socket, tokenFile, ownerSID, configuredSocket)
		}
		note("hostd-serving")
		return nil
	}

	layout, err := service.WindowsUserLayout("S-1-5-21-111-222-333-1001")
	if err != nil {
		t.Fatal(err)
	}
	request := Request{OwnerSID: "S-1-5-21-111-222-333-1001", Executable: `C:\staging\pb.exe`, Source: installsource.Source{Version: "1", Platform: "windows", Architecture: runtime.GOARCH, SHA256: strings.Repeat("a", 64), Length: 1, Distribution: installsource.Custom}}
	activation, finish := newWindowsActivation(request, layout, `C:\root`, `C:\root\token`, nil, func(context.Context) error { note("cutover"); return nil })
	if err := activation.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	want := `owner,carrier-present,ssh,prestage,stage-carrier,cutover,stop,publish,token:C:\root\token,pin,carrier:staged=true,config:C:\root\token,roles,hostd-serving,network:staged=true,discard,restore-config-worker`
	if got := strings.Join(order, ","); got != want {
		t.Fatalf("activation wiring:\n got %s\nwant %s", got, want)
	}
}

// A machine stopped by its owner (`pb stop`) updates and stays stopped: its candidate hostd parks with no worker and
// no healthz, so the gate takes it as ready (update matrix 12-05 S2/S5: every such update rolled back on Windows).
func TestWindowsUpdateGateAcceptsParkedHostd(t *testing.T) {
	root := t.TempDir()
	config := WindowsRuntimeConfig{StateRoot: root, ListenAddress: "127.0.0.1:1", HostdSocket: `\\.\pipe\paperboat-test-absent`, Source: installsource.Source{Version: "v1"}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := awaitWindowsHostdServing(ctx, config); err == nil {
		t.Fatal("serving gate passed with no hostd and no owner-stopped flag")
	}
	flag := filepath.Join(root, "hostd", hostdproto.OwnerStoppedFile)
	if err := os.MkdirAll(filepath.Dir(flag), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !windowsHostdParked(root) {
		t.Fatal("owner-stopped flag not seen")
	}
	if err := awaitWindowsHostdServing(context.Background(), config); err != nil {
		t.Fatalf("parked hostd: err = %v", err)
	}
}
