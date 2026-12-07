package service

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type controller struct {
	applied   []bool
	removed   int
	applyErr  error
	removeErr error
}

func (c *controller) Apply(_ context.Context, _ string, upgrading bool) error {
	c.applied = append(c.applied, upgrading)
	return c.applyErr
}
func (c *controller) Remove(context.Context, string) error { c.removed++; return c.removeErr }

func executable(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX service installation filesystem semantics are not applicable on Windows")
	}
	name := "pb"
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSystemdDefinitionSignalsWorkerBeforeForceCleaningCgroup(t *testing.T) {
	body, err := renderSystemd(Config{Kind: WorkerKind, User: "paperboat", Group: "paperboat", Executable: "/usr/local/libexec/paperboat/pb"})
	if err != nil {
		t.Fatal(err)
	}
	definition := string(body)
	if !strings.Contains(definition, "TimeoutStopSec=60s\nKillMode=mixed\n") ||
		!strings.Contains(definition, "Type=notify\n") || !strings.Contains(definition, "WatchdogSec=300s\nTimeoutAbortSec=10s\n") ||
		!strings.Contains(definition, "RuntimeDirectory=paperboat\n") || !strings.Contains(definition, "StateDirectory=paperboat\nStateDirectoryMode=0755\n") ||
		!strings.Contains(definition, "CacheDirectoryMode=0750\n") {
		t.Fatalf("systemd shutdown policy missing:\n%s", definition)
	}
}

// Only the shared runtime state is traversable by the operator; every other unit's state stays private.
func TestSystemdStateDirectoriesStayPrivateExceptTheSharedOne(t *testing.T) {
	for _, kind := range []string{HostdKind, UpdaterKind} {
		body, err := renderSystemd(Config{Kind: kind, User: "paperboat", Group: "paperboat", Executable: "/usr/local/libexec/paperboat/pb"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), "StateDirectoryMode=0700\n") {
			t.Errorf("%s: state directory is not private:\n%s", kind, body)
		}
	}
}

// A crash-looping unit restarts with a growing delay capped at 30 s (systemd >= 254; older systemd keeps the fixed
// 5 s). The schedule below is the pacing that matters for units under systemd's default start limit (5 starts in 10 s,
// which would leave a unit failed until someone restarts it); the main units also set StartLimitIntervalSec=0. Only keys that systemd 249 parses or ignores appear: a key none of our systemd knows
// (RestartRandomizedDelaySec) would be logged as unknown on every start.
func TestSystemdRestartBacksOffWithinTheStartLimit(t *testing.T) {
	for _, kind := range []string{HostdKind, WorkerKind, UpdaterKind, CarrierKind, SessionOwnerKind, HostKind} {
		body, err := renderSystemd(Config{Kind: kind, User: "paperboat", Group: "paperboat", Executable: "/usr/local/libexec/paperboat/pb"})
		if err != nil {
			t.Fatal(err)
		}
		definition := string(body)
		if strings.Contains(definition, "RestartRandomizedDelaySec") {
			t.Fatalf("%s unit has a restart key no supported systemd knows:\n%s", kind, definition)
		}
		for _, line := range []string{"RestartSec=5s\n", "RestartSteps=3\n", "RestartMaxDelaySec=30s\n", "StartLimitIntervalSec=0\n"} {
			if !strings.Contains(definition, line) {
				t.Fatalf("%s unit lacks %q:\n%s", kind, strings.TrimSpace(line), definition)
			}
		}
		// systemd's schedule (src/core/service.c service_restart_usec_nth): RestartSec * (max/RestartSec)^((n-1)/steps).
		starts := []time.Duration{0}
		for n := 1; n <= 6; n++ {
			delay := 30 * time.Second
			if n <= 3 {
				delay = time.Duration(float64(5*time.Second) * math.Pow(6, float64(n-1)/3))
			}
			starts = append(starts, starts[len(starts)-1]+delay)
		}
		for i := 4; i < len(starts); i++ {
			if starts[i]-starts[i-4] <= 10*time.Second {
				t.Fatalf("%s: 5 starts within 10 s (%v) trip the default start limit", kind, starts[i-4:i+1])
			}
		}
		if last := starts[len(starts)-1] - starts[len(starts)-2]; last != 30*time.Second {
			t.Fatalf("%s: restart delay is not capped at 30 s: %v", kind, last)
		}
	}
}

// Updates restart the local daemon by ending it; a growing delay would count those and hold each later update.
func TestSystemdDaemonRestartDelayDoesNotGrow(t *testing.T) {
	body, err := renderSystemd(Config{Kind: DaemonKind, User: "paperboat", Group: "paperboat", Executable: "/usr/local/libexec/paperboat/pb"})
	if err != nil {
		t.Fatal(err)
	}
	definition := string(body)
	if !strings.Contains(definition, "Restart=always\nRestartSec=1s\n") || strings.Contains(definition, "RestartSteps") || strings.Contains(definition, "RestartMaxDelaySec") {
		t.Fatalf("daemon restart pacing:\n%s", definition)
	}
}

func TestSystemdHostdLoadsOnlyFixedEncryptedEnvironmentCredential(t *testing.T) {
	credential := "/var/lib/paperboat-installer/environment/host-key.cred"
	body, err := renderSystemd(Config{Platform: "linux", Kind: HostdKind, User: "paperboat", Group: "paperboat", Executable: "/usr/local/libexec/paperboat/pb", EncryptedCredentials: map[string]string{"paperboat-environment-host-key": credential}})
	if err != nil {
		t.Fatal(err)
	}
	definition := string(body)
	if !strings.Contains(definition, "LoadCredentialEncrypted=paperboat-environment-host-key:"+credential+"\n") || !strings.Contains(definition, "PrivateMounts=true\n") || !strings.Contains(definition, "LimitCORE=0\n") {
		t.Fatalf("encrypted credential confinement missing:\n%s", definition)
	}
	if safeEncryptedCredentials(Config{Platform: "linux", Kind: HostdKind, EncryptedCredentials: map[string]string{"other": credential}}) ||
		safeEncryptedCredentials(Config{Platform: "darwin", Kind: HostdKind, EncryptedCredentials: map[string]string{"paperboat-environment-host-key": credential}}) {
		t.Fatal("unsafe encrypted credential declaration accepted")
	}
}

func TestSystemdDefinitionEscapesSpecifiersAndEnvironmentExpansion(t *testing.T) {
	body, err := renderSystemd(Config{Kind: WorkerKind, User: "paperboat", Group: "paperboat", Executable: "/opt/pb%stable", Arguments: []string{"$TOKEN"}, Environment: map[string]string{"VALUE": "$HOME%h"}})
	if err != nil {
		t.Fatal(err)
	}
	definition := string(body)
	if !strings.Contains(definition, `ExecStart="/opt/pb%%stable" "$$TOKEN"`) ||
		!strings.Contains(definition, `Environment="VALUE=$$HOME%%h"`) {
		t.Fatalf("unsafe systemd escaping:\n%s", definition)
	}
}

func TestSystemdDaemonPreservesRootPeerCredentials(t *testing.T) {
	body, err := renderSystemd(Config{Kind: DaemonKind, Executable: "/opt/pb", Arguments: []string{"daemon"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "PrivateTmp=false") {
		t.Fatalf("daemon cannot authenticate root guard in a user namespace:\n%s", body)
	}
}

// On Ubuntu 24.04 the user namespace PrivateTmp creates in a user service is confined by AppArmor
// (profile unprivileged_userns denies open of "/"), so the config sync worker never started.
func TestSystemdConfigWorkerDoesNotCreateAUserNamespace(t *testing.T) {
	body, err := renderSystemd(Config{Kind: ConfigKind, Executable: "/opt/pb", Arguments: []string{"daemon", "__runtime-config"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "PrivateTmp=false") {
		t.Fatalf("config worker would run in a confined user namespace:\n%s", body)
	}
}

func TestSystemdWorkerUsesPrivateTmp(t *testing.T) {
	body, err := renderSystemd(Config{Kind: WorkerKind, User: "paperboat", Group: "paperboat", Executable: "/opt/pb", Arguments: []string{"run"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "PrivateTmp=true") {
		t.Fatalf("worker lost PrivateTmp:\n%s", body)
	}
}

func TestSystemdInstallUpgradeAndUninstallAreDeterministic(t *testing.T) {
	control := &controller{}
	installer, err := New(Config{Platform: "linux", ConfigRoot: t.TempDir(), Executable: executable(t), User: "test", Group: "test", Arguments: []string{"run", "--state", "/var/lib/paperboat"}, Environment: map[string]string{"HOME": "/home/test", "PATH": "/usr/bin:/bin"}, Controller: control})
	if err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(installer.DefinitionPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(first), "ExecStart=") || !strings.Contains(string(first), "NoNewPrivileges=false") || strings.Contains(string(first), "ProtectHome") {
		t.Fatalf("definition=%s", first)
	}
	info, _ := os.Stat(installer.DefinitionPath())
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%o", info.Mode().Perm())
	}
	if err := installer.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(installer.DefinitionPath())
	if string(first) != string(second) || len(control.applied) != 2 || control.applied[0] || control.applied[1] {
		t.Fatalf("applied=%v", control.applied)
	}
	if err := installer.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(installer.DefinitionPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("definition remains: %v", err)
	}
}

func TestServiceDefinitionsSafelyPreservePathsWithSpaces(t *testing.T) {
	control := &controller{}
	executable := executable(t)
	installer, err := New(Config{Platform: "linux", ConfigRoot: t.TempDir(), Executable: executable, User: "test", Group: "test", Arguments: []string{"run", "--state", "/home/test/Application Support/Paperboat"}, Environment: map[string]string{"HOME": "/home/test/Application Support"}, Controller: control})
	if err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	definition, err := os.ReadFile(installer.DefinitionPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(definition), `Environment="HOME=/home/test/Application Support"`) || !strings.Contains(string(definition), `"/home/test/Application Support/Paperboat"`) {
		t.Fatalf("definition did not quote spaced values: %s", definition)
	}
}

func TestServiceDefinitionRejectsControlCharacters(t *testing.T) {
	_, err := New(Config{Platform: "linux", ConfigRoot: t.TempDir(), Executable: executable(t), User: "test", Group: "test", Arguments: []string{"run\nExecStart=/tmp/other"}, Environment: map[string]string{"HOME": "/home/test"}, Controller: &controller{}})
	if !errors.Is(err, ErrInvalidDefinition) {
		t.Fatalf("error=%v", err)
	}
}

// withoutNativeServiceLogs lets a darwin definition be installed on any host: the real preparation
// chowns files under /var/log to the enrolled account.
func withoutNativeServiceLogs(t *testing.T) {
	t.Helper()
	old := prepareServiceLogs
	prepareServiceLogs = func(Config, []byte) error { return nil }
	t.Cleanup(func() { prepareServiceLogs = old })
}

func TestLaunchdDefinitionIsEscapedValidXML(t *testing.T) {
	withoutNativeServiceLogs(t)
	root := t.TempDir()
	installer, err := New(Config{Platform: "darwin", ConfigRoot: root, Executable: executable(t), User: "test", Group: "test", Arguments: []string{"run"}, Environment: map[string]string{"HOME": "/Users/test"}, Controller: &controller{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(installer.DefinitionPath())
	decoder := xml.NewDecoder(strings.NewReader(string(data)))
	for {
		if _, err := decoder.Token(); err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			break
		}
	}
	if !strings.Contains(string(data), "<key>ProgramArguments</key>") || !strings.Contains(string(data), Label) {
		t.Fatalf("plist=%s", data)
	}
	if !strings.Contains(string(data), "<key>StandardOutPath</key>") || !strings.Contains(string(data), "<string>/var/log/"+Label+".log</string>") || !strings.Contains(string(data), "<key>UserName</key>") {
		t.Fatalf("plist must use a durable bounded diagnostic path and an explicit user: %s", data)
	}
}

func TestHostServiceDefinitionsRunAsRootInBootDomain(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		t.Run(platform, func(t *testing.T) {
			withoutNativeServiceLogs(t)
			root := t.TempDir()
			installer, err := New(Config{Platform: platform, Kind: HostKind, ConfigRoot: root, Executable: executable(t), User: "root", Group: "root", Arguments: []string{"--uid", "501", "--gid", "20"}, Controller: &controller{}})
			if err != nil {
				t.Fatal(err)
			}
			if err := installer.Install(context.Background()); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(installer.DefinitionPath())
			if err != nil {
				t.Fatal(err)
			}
			definition := string(body)
			if platform == "linux" {
				if !strings.HasSuffix(installer.DefinitionPath(), "/etc/systemd/system/paperboat-runtime-privileged.service") || !strings.Contains(definition, "User=root\nGroup=root") || !strings.Contains(definition, "NoNewPrivileges=true") || !strings.Contains(definition, "WantedBy=multi-user.target") {
					t.Fatalf("path=%s definition=%s", installer.DefinitionPath(), definition)
				}
			} else if !strings.HasSuffix(installer.DefinitionPath(), "/Library/LaunchDaemons/"+HostLabel+".plist") || !strings.Contains(definition, "<string>"+HostLabel+"</string>") || !strings.Contains(definition, "<key>UserName</key>") {
				t.Fatalf("path=%s definition=%s", installer.DefinitionPath(), definition)
			}
			if platform == "darwin" && (!strings.Contains(definition, "<key>StandardErrorPath</key>") || !strings.Contains(definition, "/var/log/"+HostLabel+".log")) {
				t.Fatalf("launchd service lacks durable diagnostics: %s", definition)
			}
		})
	}
}

func TestConfigServiceDefinitionsUseSystemDomains(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			installer, err := New(Config{Platform: platform, Kind: ConfigKind, ConfigRoot: t.TempDir(), Executable: executable(t), User: "test", Group: "test", Arguments: []string{"__runtime-config"}, Controller: &controller{}})
			if err != nil {
				t.Fatal(err)
			}
			if err := installer.Install(context.Background()); err != nil {
				t.Fatal(err)
			}
			body, _ := os.ReadFile(installer.DefinitionPath())
			if platform == "darwin" {
				if !strings.HasSuffix(installer.DefinitionPath(), "/Library/LaunchDaemons/"+ConfigLabel+".plist") || !strings.Contains(string(body), "<string>"+ConfigLabel+"</string>") || !strings.Contains(string(body), "<key>UserName</key>") {
					t.Fatalf("path=%s body=%s", installer.DefinitionPath(), body)
				}
			} else if !strings.HasSuffix(installer.DefinitionPath(), "/etc/systemd/system/paperboat-runtime-config.service") || !strings.Contains(string(body), "WantedBy=multi-user.target") || !strings.Contains(string(body), "User=test") {
				t.Fatalf("path=%s body=%s", installer.DefinitionPath(), body)
			}
		})
	}
}

func TestLocalDaemonDefinitionsUseSystemDomains(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			installer, err := New(Config{Platform: platform, Kind: DaemonKind, ConfigRoot: t.TempDir(), Executable: executable(t), User: "test", Group: "test", Arguments: []string{"__local-daemon"}, Controller: &controller{}})
			if err != nil {
				t.Fatal(err)
			}
			if err := installer.Install(context.Background()); err != nil {
				t.Fatal(err)
			}
			body, _ := os.ReadFile(installer.DefinitionPath())
			definition := string(body)
			if platform == "darwin" {
				if !strings.HasSuffix(installer.DefinitionPath(), "/Library/LaunchDaemons/"+DaemonLabel+".plist") || !strings.Contains(definition, "<string>"+DaemonLabel+"</string>") || !strings.Contains(definition, "<key>UserName</key>") {
					t.Fatalf("path=%s body=%s", installer.DefinitionPath(), body)
				}
			} else if !strings.HasSuffix(installer.DefinitionPath(), "/etc/systemd/system/paperboatd.service") || !strings.Contains(definition, "Description=Paperboat local daemon") || !strings.Contains(definition, "WantedBy=multi-user.target") || !strings.Contains(definition, "User=test") {
				t.Fatalf("path=%s body=%s", installer.DefinitionPath(), body)
			}
		})
	}
}

func TestDaemonAndConfigServicesAreSystemUnits(t *testing.T) {
	for _, kind := range []string{DaemonKind, ConfigKind} {
		t.Run(kind, func(t *testing.T) {
			unitName := map[string]string{DaemonKind: "paperboatd.service", ConfigKind: ConfigUnit}[kind]
			root, runner := t.TempDir(), &commandRunner{}
			installer, err := New(Config{Platform: "linux", Kind: kind, ConfigRoot: root, Executable: executable(t), User: "root", Group: "root", Arguments: []string{"daemon"}, Controller: SystemdController{Runner: runner, Unit: unitName}})
			if err != nil {
				t.Fatal(err)
			}
			if err := installer.Install(context.Background()); err != nil {
				t.Fatal(err)
			}
			if want := filepath.Join(root, "etc", "systemd", "system", unitName); installer.DefinitionPath() != want {
				t.Fatalf("path=%s want %s", installer.DefinitionPath(), want)
			}
			body, _ := os.ReadFile(installer.DefinitionPath())
			if !strings.Contains(string(body), "WantedBy=multi-user.target") || strings.Contains(string(body), "default.target") {
				t.Fatalf("body=%s", body)
			}
			if err := installer.Uninstall(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(installer.DefinitionPath()); !os.IsNotExist(err) {
				t.Fatalf("definition remains: %v", err)
			}
			for _, call := range runner.calls {
				if slices.Contains(call, "--user") {
					t.Fatalf("used the user manager: %v", runner.calls)
				}
			}
			if len(runner.calls) == 0 {
				t.Fatal("no systemctl calls")
			}
		})
	}
}

func TestAccountNamesAllowSafelyPlacedDots(t *testing.T) {
	for _, value := range []string{"tester.pm", "first.last-1", "user_name"} {
		if !safeAccount(value) {
			t.Fatalf("safe account %q was rejected", value)
		}
	}
	for _, value := range []string{".user", "user.", "user..name", "user/name"} {
		if safeAccount(value) {
			t.Fatalf("unsafe account %q was accepted", value)
		}
	}
}

func TestControllerFailureIsNotReportedAsSuccess(t *testing.T) {
	control := &controller{applyErr: errors.New("manager failed")}
	installer, err := New(Config{Platform: "linux", ConfigRoot: t.TempDir(), Executable: executable(t), User: "test", Group: "test", Arguments: []string{"run"}, Controller: control})
	if err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(context.Background()); !errors.Is(err, control.applyErr) {
		t.Fatalf("install err=%v", err)
	}
	if _, err := os.Stat(installer.DefinitionPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed fresh definition remains: %v", err)
	}
	control.applyErr = nil
	if err := installer.Install(context.Background()); err != nil {
		t.Fatalf("install retry: %v", err)
	}
	if len(control.applied) != 2 || control.applied[0] || control.applied[1] {
		t.Fatalf("apply modes=%v", control.applied)
	}
	control.removeErr = errors.New("stop failed")
	if err := installer.Uninstall(context.Background()); !errors.Is(err, control.removeErr) {
		t.Fatalf("uninstall err=%v", err)
	}
	if _, err := os.Stat(installer.DefinitionPath()); err != nil {
		t.Fatalf("definition removed despite controller failure: %v", err)
	}
	control.removeErr = nil
	if err := installer.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	previous, err := os.ReadFile(installer.DefinitionPath())
	if err != nil {
		t.Fatal(err)
	}
	control.applyErr = errors.New("upgrade failed")
	if err := installer.Install(context.Background()); !errors.Is(err, control.applyErr) {
		t.Fatalf("upgrade err=%v", err)
	}
	restored, err := os.ReadFile(installer.DefinitionPath())
	if err != nil || string(restored) != string(previous) {
		t.Fatalf("previous definition was not restored: err=%v", err)
	}
}

func TestDefinitionQuotesExecutablePathWithSpaces(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable permission semantics are not applicable on Windows")
	}
	directory := filepath.Join(t.TempDir(), "with space")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "pb")
	if err := os.WriteFile(path, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	installer, err := New(Config{Platform: "linux", ConfigRoot: t.TempDir(), Executable: path, User: "test", Group: "test", Arguments: []string{"run"}, Controller: &controller{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	definition, err := os.ReadFile(installer.DefinitionPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(definition), `ExecStart="`+path+`" "run"`) {
		t.Fatalf("definition=%s", definition)
	}
}

func TestInstallDoesNotRewriteExistingConfigRootPermissions(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o750); err != nil {
		t.Fatal(err)
	}
	installer, err := New(Config{Platform: "linux", ConfigRoot: root, Executable: executable(t), User: "test", Group: "test", Arguments: []string{"run"}, Controller: &controller{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(root)
	if err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("mode=%v err=%v", info.Mode().Perm(), err)
	}
}

func TestInstallSecuresExistingServiceDefinitionDirectory(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("only root's system declaration directory is reset to 0755; a user's own directory is left as it is")
	}
	root := t.TempDir()
	directory := filepath.Join(root, "etc", "systemd", "system")
	if err := os.MkdirAll(directory, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0o775); err != nil {
		t.Fatal(err)
	}
	installer, err := New(Config{Platform: "linux", ConfigRoot: root, Executable: executable(t), User: "test", Group: "test", Arguments: []string{"run"}, Controller: &controller{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(directory)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Fatalf("service definition directory mode = %o, want 755", got)
	}
}

type commandRunner struct {
	calls       [][]string
	errAt       int
	customError error
}

func (r *commandRunner) Run(_ context.Context, name string, args ...string) error {
	call := append([]string{name}, args...)
	r.calls = append(r.calls, call)
	if r.errAt == len(r.calls) {
		if r.customError != nil {
			return r.customError
		}
		return errors.New("command failed")
	}
	return nil
}

func TestNativeControllerCommandSequences(t *testing.T) {
	runner := &commandRunner{}
	systemd := SystemdController{Runner: runner}
	if err := systemd.Apply(context.Background(), "", false); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 3 || strings.Join(runner.calls[1], " ") != "systemctl enable --now paperboat-runtime-host.service" || strings.Join(runner.calls[2], " ") != "systemctl is-active --quiet paperboat-runtime-host.service" {
		t.Fatalf("calls=%v", runner.calls)
	}
	runner = &commandRunner{}
	systemd.Runner = runner
	if err := systemd.Apply(context.Background(), "", true); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 4 || strings.Join(runner.calls[2], " ") != "systemctl restart paperboat-runtime-host.service" || strings.Join(runner.calls[3], " ") != "systemctl is-active --quiet paperboat-runtime-host.service" {
		t.Fatalf("upgrade calls=%v", runner.calls)
	}
	runner = &commandRunner{errAt: 2, customError: errors.New("Could not find service")}
	launchd := LaunchdController{Runner: runner, UID: 501}
	if err := launchd.Apply(context.Background(), "/tmp/helper.plist", true); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 5 || strings.Join(runner.calls[0], " ") != "launchctl bootout system/"+Label || strings.Join(runner.calls[2], " ") != "launchctl bootstrap system /tmp/helper.plist" || strings.Join(runner.calls[4], " ") != "launchctl print system/"+Label {
		t.Fatalf("calls=%v", runner.calls)
	}
	runner = &commandRunner{errAt: 3}
	if err := (SystemdController{Runner: runner}).Apply(context.Background(), "", false); err == nil {
		t.Fatal("inactive systemd service reported success")
	}
	runner = &commandRunner{errAt: 3}
	if err := (LaunchdController{Runner: runner, UID: 501}).Apply(context.Background(), "/tmp/helper.plist", false); err == nil {
		t.Fatal("inactive launchd service reported success")
	}
}

func TestSystemdRemoveIgnoresOnlyAbsentUnitReset(t *testing.T) {
	definition := filepath.Join(t.TempDir(), "paperboat.service")
	if err := os.WriteFile(definition, []byte("unit"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &commandRunner{errAt: 3}
	runnerError := &CommandError{Tool: "systemctl", Cause: errors.New("exit status 1"), Output: "Failed to reset failed state of unit paperboat.service: Unit paperboat.service not loaded."}
	runner.customError = runnerError
	if err := (SystemdController{Runner: runner}).Remove(context.Background(), definition); err != nil {
		t.Fatalf("absent unit reset error=%v", err)
	}
	if _, err := os.Stat(definition); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("definition still exists: %v", err)
	}
	runner = &commandRunner{errAt: 3, customError: &CommandError{Tool: "systemctl", Cause: errors.New("exit status 1"), Output: "Access denied"}}
	if err := (SystemdController{Runner: runner}).Remove(context.Background(), filepath.Join(t.TempDir(), "missing.service")); err == nil {
		t.Fatal("non-absent reset failure was ignored")
	}
}

func TestLaunchdControllerHandlesBootstrapTransition(t *testing.T) {
	loadedAfterError := &commandRunner{errAt: 1}
	controller := LaunchdController{Runner: loadedAfterError, UID: 501}
	if err := controller.Apply(context.Background(), "/tmp/helper.plist", false); err != nil {
		t.Fatal(err)
	}
	if len(loadedAfterError.calls) != 4 || strings.Join(loadedAfterError.calls[1], " ") != "launchctl print system/"+Label {
		t.Fatalf("loaded-after-error calls=%v", loadedAfterError.calls)
	}

	reservedLabel := &launchdTransitionRunner{failures: 2}
	controller.Runner = reservedLabel
	if err := controller.Apply(context.Background(), "/tmp/helper.plist", false); err != nil {
		t.Fatal(err)
	}
	if len(reservedLabel.calls) != 5 || strings.Join(reservedLabel.calls[2], " ") != "launchctl bootstrap system /tmp/helper.plist" {
		t.Fatalf("reserved-label calls=%v", reservedLabel.calls)
	}
}

type launchdTransitionRunner struct {
	calls    [][]string
	failures int
}

func (r *launchdTransitionRunner) Run(_ context.Context, name string, args ...string) error {
	r.calls = append(r.calls, append([]string{name}, args...))
	if len(r.calls) <= r.failures {
		return errors.New("launchd transition in progress")
	}
	return nil
}

func TestExecRunnerReturnsBoundedNativeDiagnostics(t *testing.T) {
	tool := "/bin/sh"
	arguments := []string{"-c", "printf native-diagnostic >&2; exit 7"}
	if runtime.GOOS == "windows" {
		tool = filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
		arguments = []string{"/d", "/s", "/c", "echo native-diagnostic 1>&2 & exit /b 7"}
	}
	err := (ExecRunner{}).Run(context.Background(), tool, arguments...)
	var commandErr *CommandError
	if !errors.As(err, &commandErr) || commandErr.Tool != tool || !strings.Contains(commandErr.Output, "native-diagnostic") {
		t.Fatalf("err=%v", err)
	}
	output := &boundedCommandOutput{limit: 8}
	data := []byte("0123456789abcdef")
	if written, err := output.Write(data); err != nil || written != len(data) || output.String() != "01234567" {
		t.Fatalf("written=%d output=%q err=%v", written, output.String(), err)
	}
}

func TestRemoveMissingExecutablePreservesDefinitionOnManagerFailure(t *testing.T) {
	root := t.TempDir()
	managerErr := errors.New("fixture manager unavailable")
	control := &controller{removeErr: managerErr}
	cfg := Config{Platform: "linux", Kind: DaemonKind, ConfigRoot: root, Executable: filepath.Join(root, "missing-pb"), Arguments: []string{"daemon"}, User: "test", Group: "staff", Controller: control}
	definition := filepath.Join(root, "etc", "systemd", "system", "paperboatd.service")
	if err := os.MkdirAll(filepath.Dir(definition), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(definition, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Remove(context.Background(), cfg); !errors.Is(err, managerErr) {
		t.Fatalf("remove error=%v", err)
	}
	if _, err := os.Stat(definition); err != nil {
		t.Fatalf("lost definition after manager failure: %v", err)
	}
	if len(control.applied) != 0 || control.removed != 1 {
		t.Fatalf("unexpected manager calls: %+v", control)
	}
}

func TestRemoveRejectsSymlinkDefinitionWithMissingExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix symlink fixture")
	}
	root := t.TempDir()
	control := &controller{}
	cfg := Config{Platform: "linux", Kind: DaemonKind, ConfigRoot: root, Executable: filepath.Join(root, "missing-pb"), Arguments: []string{"daemon"}, User: "test", Group: "staff", Controller: control}
	definition := filepath.Join(root, "etc", "systemd", "system", "paperboatd.service")
	if err := os.MkdirAll(filepath.Dir(definition), 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "other-service")
	if err := os.WriteFile(target, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, definition); err != nil {
		t.Fatal(err)
	}
	if err := Remove(context.Background(), cfg); !errors.Is(err, ErrInvalidDefinition) {
		t.Fatalf("symlink removal=%v", err)
	}
	if control.removed != 0 {
		t.Fatal("unsafe declaration reached service manager")
	}
	if body, err := os.ReadFile(target); err != nil || string(body) != "preserve" {
		t.Fatalf("changed unrelated declaration: %v", err)
	}
}

func TestSystemdUpdaterYieldsToInteractiveRuntime(t *testing.T) {
	for _, kind := range []string{UpdaterKind, HostdKind, CarrierKind, SessionOwnerKind, DaemonKind} {
		body, err := renderSystemd(Config{Kind: kind, User: "paperboat", Group: "paperboat", Executable: "/opt/pb"})
		if err != nil {
			t.Fatal(err)
		}
		for _, setting := range []string{"Nice=10\n", "IOSchedulingClass=idle\n"} {
			if strings.Contains(string(body), setting) != (kind == UpdaterKind) {
				t.Fatalf("%s scheduling contract %q incorrect", kind, setting)
			}
		}
	}
}

// pb shells and exec run in the session owner: they share the machine's /tmp with ssh sessions.
func TestSystemdSessionOwnerSharesTheMachinesTmp(t *testing.T) {
	generation := strings.Repeat("a", 32)
	body, err := renderSystemd(Config{Kind: SessionOwnerKind, Instance: "u501", Generation: generation, User: "alice", Group: "alice", Executable: "/opt/pb", Arguments: []string{"daemon", "__runtime-session-owner", "--generation", generation}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "PrivateTmp=false") || strings.Contains(string(body), "PrivateTmp=true") {
		t.Fatalf("session owner shells would get a private /tmp:\n%s", body)
	}
	worker, err := renderSystemd(Config{Kind: WorkerKind, User: "paperboat", Group: "paperboat", Executable: "/opt/pb", Arguments: []string{"run"}})
	if err != nil || !strings.Contains(string(worker), "PrivateTmp=true") {
		t.Fatalf("other units keep their private /tmp: %v\n%s", err, worker)
	}
}
