package windowsopenssh

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// covR2WinSetupOwnerSID returns an owner identifier the current account resolves
// through managedUserForSID on this platform: the real SID on Windows, the uid
// elsewhere. It skips when the test account cannot be resolved at all, instead
// of failing in managedServiceConfig for an environmental reason.
func covR2WinSetupOwnerSID(t *testing.T) string {
	t.Helper()
	owner := platformOwnerSID()
	if owner == "" {
		if current, err := user.Current(); err == nil && current.Uid != "" {
			owner = current.Uid
		}
	}
	if owner == "" {
		if uid := os.Getuid(); uid >= 0 {
			owner = strconv.Itoa(uid)
		}
	}
	if owner == "" {
		t.Skip("covR2WinSetup: no current account available as OwnerSID")
	}
	if _, err := managedUserForSID(owner); err != nil {
		t.Skipf("covR2WinSetup: current account %q does not resolve as an owner: %v", owner, err)
	}
	return owner
}

func covR2WinSetupConfig(t *testing.T) (Config, *fakeRunner) {
	t.Helper()
	root := t.TempDir()
	runner := &fakeRunner{}
	return Config{
		Platform: "windows", InstallRoot: filepath.Join(root, "OpenSSH"), StateRoot: filepath.Join(root, "state"),
		ApprovedVersion: ApprovedVersion, ExpectedPublisher: "Microsoft", Port: 38222,
		ServiceName: ServiceName, ServiceExecutable: filepath.Join(root, "pb.exe"), Runner: runner,
	}, runner
}

func covR2WinSetupRunningService(config Config) ServiceRecord {
	return ServiceRecord{
		Name: ServiceName, Exists: true, State: "Running", ProcessID: 41,
		PathName:  `"` + config.ServiceExecutable + `" ` + strings.Join(serviceArguments(), " "),
		StartName: "LocalSystem",
	}
}

func covR2WinSetupWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// covR2WinSetupStateFiles maps every file under root to its content and
// modification time, so a rewrite of any state file is observable.
func covR2WinSetupStateFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[path] = string(data) + "@" + info.ModTime().String()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

type covR2WinSetupScenario struct {
	config          Config
	runner          *fakeRunner
	inventoryRecord InventoryRecord
	inventory       InstallationInventory
	health          ServiceHealth
	healthErr       error
	healthCalls     int
	configPath      string
	hostKeyPath     string
}

// covR2WinSetupNewScenario builds a healthy, current PaperboatSshd: an approved
// inventory record with the owned service running, valid dual-loopback health
// (stubbed through the loopbackHealth seam), this build's sshd_config, and a
// host key. Tests mutate one field at a time from this baseline.
func covR2WinSetupNewScenario(t *testing.T) *covR2WinSetupScenario {
	t.Helper()
	config, runner := covR2WinSetupConfig(t)
	config.OwnerSID = covR2WinSetupOwnerSID(t)
	result := resultForConfig(config)
	serviceConfig, err := managedServiceConfig(config, result)
	if err != nil {
		t.Fatalf("covR2WinSetup scenario managed config: %v", err)
	}
	configPath, content, err := renderServiceConfig(serviceConfig)
	if err != nil {
		t.Fatalf("covR2WinSetup scenario render config: %v", err)
	}
	running := covR2WinSetupRunningService(config)
	scenario := &covR2WinSetupScenario{
		config:      config,
		runner:      runner,
		configPath:  configPath,
		hostKeyPath: serviceConfig.HostKey,
		health: ServiceHealth{
			Service: running,
			Listeners: []ListenerRecord{
				{Address: "127.0.0.1", Port: config.Port, ProcessID: 41, ExecutablePath: result.SSHDPath},
				{Address: "::1", Port: config.Port, ProcessID: 41, ExecutablePath: result.SSHDPath},
			},
		},
		inventoryRecord: InventoryRecord{
			WingetRegistered: true, WingetVersion: ApprovedVersion,
			ProgramFilesSSHD: BinaryRecord{
				Path: result.SSHDPath, Exists: true, Regular: true, SignatureValid: true,
				Publisher: "CN=Microsoft Corporation", Version: ApprovedVersion,
			},
			PaperboatService: running,
		},
		inventory: InstallationInventory{
			Class:  InstallationPaperboatApproved,
			Record: InventoryRecord{PaperboatService: running},
		},
	}
	for path, data := range map[string][]byte{configPath: content, serviceConfig.HostKey: []byte("host key")} {
		covR2WinSetupWriteFile(t, path, data)
	}
	previous := loopbackHealth
	t.Cleanup(func() { loopbackHealth = previous })
	loopbackHealth = func(context.Context, Config, Result) (ServiceHealth, error) {
		scenario.healthCalls++
		return scenario.health, scenario.healthErr
	}
	// The real custody sets SYSTEM owners: elevated Windows only (TestHealthySetupRestoresCustody covers it).
	previousCustody := restoreStateCustody
	t.Cleanup(func() { restoreStateCustody = previousCustody })
	restoreStateCustody = func(context.Context, Config) error { return nil }
	return scenario
}

// A healthy PaperboatSshd running this build's configuration is left exactly
// as it is: Setup returns resultForConfig, consults health once, runs no
// command, and rewrites no state file. It only gives its folders and files
// their owner and DACL again (restoreStateCustody, once): ACLs need an elevated
// Windows token, so the step is counted here and proven by the elevated
// TestHealthySetupRestoresCustody.
func TestCovR2WinSetupLeavesHealthyAlone(t *testing.T) {
	scenario := covR2WinSetupNewScenario(t)
	covWinSSHStubInventory(t, scenario.inventoryRecord, nil)
	previousCustody := restoreStateCustody
	t.Cleanup(func() { restoreStateCustody = previousCustody })
	custody := 0
	restoreStateCustody = func(context.Context, Config) error { custody++; return nil }

	before := covR2WinSetupStateFiles(t, scenario.config.StateRoot)
	result, err := Setup(context.Background(), scenario.config)
	if err != nil {
		t.Fatalf("setup over a healthy service failed: %v", err)
	}
	if want := (SetupResult{Result: resultForConfig(scenario.config)}); result != want {
		t.Fatalf("setup over a healthy service = %#v, want %#v", result, want)
	}
	if scenario.healthCalls != 1 {
		t.Fatalf("health was queried %d times, want exactly 1 before trusting the running service", scenario.healthCalls)
	}
	if len(scenario.runner.calls) != 0 {
		t.Fatalf("setup over a healthy service ran commands %#v, want none", scenario.runner.calls)
	}
	if custody != 1 {
		t.Fatalf("setup over a healthy service restored custody %d times, want once", custody)
	}
	if after := covR2WinSetupStateFiles(t, scenario.config.StateRoot); !maps.Equal(before, after) {
		t.Fatalf("setup over a healthy service changed its state:\nbefore %v\nafter  %v", before, after)
	}
}

// An inventory failure is returned unchanged before anything is classified,
// queried, or written: StateRoot is never created.
func TestCovR2WinSetupPropagatesInventoryError(t *testing.T) {
	config, runner := covR2WinSetupConfig(t)
	boom := errors.New("covR2WinSetup inventory collection failed")
	covWinSSHStubInventory(t, InventoryRecord{}, boom)

	healthCalls := 0
	previous := loopbackHealth
	t.Cleanup(func() { loopbackHealth = previous })
	loopbackHealth = func(context.Context, Config, Result) (ServiceHealth, error) {
		healthCalls++
		return ServiceHealth{}, nil
	}

	result, err := Setup(context.Background(), config)
	if !errors.Is(err, boom) {
		t.Fatalf("setup error = %v, want the inventory collection failure", err)
	}
	if result != (SetupResult{}) {
		t.Fatalf("setup result = %#v, want zero on inventory failure", result)
	}
	if healthCalls != 0 {
		t.Fatalf("health was queried %d times after an inventory failure, want 0", healthCalls)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("setup after an inventory failure ran commands %#v, want none", runner.calls)
	}
	if _, err := os.Lstat(config.StateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("setup on inventory failure created %s (err=%v)", config.StateRoot, err)
	}
}

// serviceHealthyAndCurrent, branch by branch: anything not approved, running,
// healthily answering, owned by a resolvable account, and carrying this
// build's config plus its host key is (false, nil) so Setup repairs it;
// an unreadable health query or host key refuses with an error instead.
func TestCovR2WinSetupServiceHealthyAndCurrentBranches(t *testing.T) {
	sentinel := errors.New("covR2WinSetup health query failed")
	cases := []struct {
		name            string
		mutate          func(t *testing.T, scenario *covR2WinSetupScenario)
		want            bool
		wantHealthCalls int
		wantErrIs       error
		wantErrContains string
	}{
		{
			name: "not approved does not query health",
			mutate: func(_ *testing.T, scenario *covR2WinSetupScenario) {
				scenario.inventory.Class = InstallationMissing
			},
			want: false, wantHealthCalls: 0,
		},
		{
			name: "stopped service does not query health",
			mutate: func(_ *testing.T, scenario *covR2WinSetupScenario) {
				scenario.inventory.Record.PaperboatService.State = "Stopped"
			},
			want: false, wantHealthCalls: 0,
		},
		{
			name: "missing service does not query health",
			mutate: func(_ *testing.T, scenario *covR2WinSetupScenario) {
				scenario.inventory.Record.PaperboatService.Exists = false
			},
			want: false, wantHealthCalls: 0,
		},
		{
			name: "unreadable health refuses and names that nothing changed",
			mutate: func(_ *testing.T, scenario *covR2WinSetupScenario) {
				scenario.healthErr = sentinel
			},
			want: false, wantHealthCalls: 1, wantErrIs: sentinel, wantErrContains: "nothing was changed",
		},
		{
			name: "health missing a loopback family is not current",
			mutate: func(_ *testing.T, scenario *covR2WinSetupScenario) {
				scenario.health.Listeners = scenario.health.Listeners[:1]
			},
			want: false, wantHealthCalls: 1,
		},
		{
			name: "unresolvable owner refuses before any config comparison",
			mutate: func(_ *testing.T, scenario *covR2WinSetupScenario) {
				scenario.config.OwnerSID = "S-1-5-21-1-2-3-424242"
			},
			want: false, wantHealthCalls: 1, wantErrIs: ErrInvalidConfig,
			wantErrContains: "could not resolve the Windows SSH setup account",
		},
		{
			name: "drifted config is not current",
			mutate: func(t *testing.T, scenario *covR2WinSetupScenario) {
				covR2WinSetupWriteFile(t, scenario.configPath, []byte("Port 1\n"))
			},
			want: false, wantHealthCalls: 1,
		},
		{
			name: "missing host key is not current",
			mutate: func(t *testing.T, scenario *covR2WinSetupScenario) {
				if err := os.Remove(scenario.hostKeyPath); err != nil {
					t.Fatal(err)
				}
			},
			want: false, wantHealthCalls: 1,
		},
		{
			name: "unstatable host key refuses",
			mutate: func(t *testing.T, scenario *covR2WinSetupScenario) {
				dir := filepath.Dir(scenario.hostKeyPath)
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
				covR2WinSetupWriteFile(t, dir, []byte("not a directory"))
				if _, err := os.Lstat(scenario.hostKeyPath); errors.Is(err, os.ErrNotExist) {
					t.Skip("covR2WinSetup: this platform reports a host key under a file as not-exist")
				}
			},
			want: false, wantHealthCalls: 1, wantErrContains: "checking the managed SSH host key",
		},
		{
			name:            "everything current",
			mutate:          func(_ *testing.T, _ *covR2WinSetupScenario) {},
			want:            true,
			wantHealthCalls: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scenario := covR2WinSetupNewScenario(t)
			tc.mutate(t, scenario)
			got, err := serviceHealthyAndCurrent(context.Background(), scenario.config, scenario.inventory)
			if got != tc.want {
				t.Fatalf("current = %t (err=%v), want %t", got, err, tc.want)
			}
			if scenario.healthCalls != tc.wantHealthCalls {
				t.Fatalf("health was queried %d times, want %d", scenario.healthCalls, tc.wantHealthCalls)
			}
			if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
				t.Fatalf("error = %v, want it to wrap %v", err, tc.wantErrIs)
			}
			if tc.wantErrContains != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErrContains)) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErrContains)
			}
			if tc.wantErrIs == nil && tc.wantErrContains == "" && err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
		})
	}
}

// fileHasContent is exact: a missing file and drifted content both read as
// "not current" with no error (so Setup repairs), an extra trailing byte
// still fails (the read is capped at len(want)+1, not a prefix match), and a
// directory is an error naming the managed sshd_config.
func TestCovR2WinSetupFileHasContent(t *testing.T) {
	dir := t.TempDir()
	want := []byte("Port 38222\n")

	exact := filepath.Join(dir, "exact")
	covR2WinSetupWriteFile(t, exact, want)
	if got, err := fileHasContent(exact, want); err != nil || !got {
		t.Fatalf("exact content: got %t (err=%v), want true, nil", got, err)
	}

	if got, err := fileHasContent(filepath.Join(dir, "missing"), want); err != nil || got {
		t.Fatalf("missing file: got %t (err=%v), want false, nil", got, err)
	}

	truncated := filepath.Join(dir, "truncated")
	covR2WinSetupWriteFile(t, truncated, want[:len(want)-1])
	if got, err := fileHasContent(truncated, want); err != nil || got {
		t.Fatalf("truncated content: got %t (err=%v), want false, nil", got, err)
	}

	extra := filepath.Join(dir, "extra")
	covR2WinSetupWriteFile(t, extra, append(append([]byte(nil), want...), 'x'))
	if got, err := fileHasContent(extra, want); err != nil || got {
		t.Fatalf("content with one extra byte: got %t (err=%v), want false, nil", got, err)
	}

	got, err := fileHasContent(dir, want)
	if err == nil || got {
		t.Fatalf("directory path: got %t (err=%v), want false and an error", got, err)
	}
	if !strings.Contains(err.Error(), "reading the managed sshd_config") {
		t.Fatalf("directory path error = %v, want it to name reading the managed sshd_config", err)
	}
}

// activatePreparedState's first step is the security gate on the slot
// executable: a relative path is ErrInvalidConfig, a missing, directory, or
// symlinked slot binary is ErrServiceOwnership, and every refusal returns
// the zero SetupResult rather than the prepared state. The accepted case is
// not asserted here: it would reach the platform InstallService.
func TestCovR2WinSetupActivatePreparedStateRefusesBadServiceExecutable(t *testing.T) {
	dir := t.TempDir()
	prepared := SetupResult{
		Result:         Result{SSHDPath: filepath.Join(dir, "sshd.exe"), ConfigPath: filepath.Join(dir, "sshd_config"), Port: 38222},
		CreatedHostKey: true,
	}
	cases := []struct {
		name       string
		executable string
		wantErr    error
	}{
		{name: "relative executable", executable: "pb.exe", wantErr: ErrInvalidConfig},
		{name: "missing executable", executable: filepath.Join(dir, "missing.exe"), wantErr: ErrServiceOwnership},
		{name: "directory executable", executable: dir, wantErr: ErrServiceOwnership},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config := Config{ServiceName: ServiceName, ServiceExecutable: tc.executable}
			got, err := activatePreparedState(context.Background(), config, prepared)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want it to wrap %v", err, tc.wantErr)
			}
			if got != (SetupResult{}) {
				t.Fatalf("result = %#v, want zero on refusal", got)
			}
		})
	}

	t.Run("symlink executable", func(t *testing.T) {
		target := filepath.Join(dir, "real.exe")
		covR2WinSetupWriteFile(t, target, []byte("pe"))
		link := filepath.Join(dir, "link.exe")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("covR2WinSetup: cannot create a symlink on this platform: %v", err)
		}
		config := Config{ServiceName: ServiceName, ServiceExecutable: link}
		got, err := activatePreparedState(context.Background(), config, prepared)
		if !errors.Is(err, ErrServiceOwnership) {
			t.Fatalf("error = %v, want it to wrap ErrServiceOwnership", err)
		}
		if got != (SetupResult{}) {
			t.Fatalf("result = %#v, want zero on refusal", got)
		}
	})
}

// paperboatServiceExecutable accepts only a real regular file at an absolute
// path, cleaned. A relative path is ErrInvalidConfig; missing (with the
// Lstat cause joined), directory, and symlinked slot binaries are
// ErrServiceOwnership — a symlinked pb.exe must never become the service image.
func TestCovR2WinSetupPaperboatServiceExecutable(t *testing.T) {
	dir := t.TempDir()
	regular := filepath.Join(dir, "pb.exe")
	covR2WinSetupWriteFile(t, regular, []byte("pe"))

	// An unclean absolute path (through "..") pins the filepath.Clean return:
	// filepath.Join would clean it away, so build it by concatenation.
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	unclean := dir + string(os.PathSeparator) + "sub" + string(os.PathSeparator) + ".." +
		string(os.PathSeparator) + "pb.exe"
	got, err := paperboatServiceExecutable(unclean)
	if err != nil {
		t.Fatalf("regular file through ..: err = %v, want nil", err)
	}
	if got != filepath.Clean(unclean) || got != regular {
		t.Fatalf("regular file through ..: got %q, want clean path %q", got, regular)
	}

	got, err = paperboatServiceExecutable("pb.exe")
	if got != "" || !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("relative path: got %q (err=%v), want empty and ErrInvalidConfig", got, err)
	}

	got, err = paperboatServiceExecutable(filepath.Join(dir, "missing.exe"))
	if got != "" || !errors.Is(err, ErrServiceOwnership) {
		t.Fatalf("missing file: got %q (err=%v), want empty and ErrServiceOwnership", got, err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file error = %v, want the Lstat cause (not-exist) joined", err)
	}

	got, err = paperboatServiceExecutable(dir)
	if got != "" || !errors.Is(err, ErrServiceOwnership) {
		t.Fatalf("directory: got %q (err=%v), want empty and ErrServiceOwnership", got, err)
	}

	t.Run("symlink to a regular file", func(t *testing.T) {
		link := filepath.Join(dir, "link.exe")
		if err := os.Symlink(regular, link); err != nil {
			t.Skipf("covR2WinSetup: cannot create a symlink on this platform: %v", err)
		}
		got, err := paperboatServiceExecutable(link)
		if got != "" || !errors.Is(err, ErrServiceOwnership) {
			t.Fatalf("symlink: got %q (err=%v), want empty and ErrServiceOwnership", got, err)
		}
	})
}
