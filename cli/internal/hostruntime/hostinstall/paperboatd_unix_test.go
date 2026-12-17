//go:build linux || darwin

package hostinstall

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// testHost points statedir at short temporary directories (unix socket paths stay short) and returns a host whose
// unit, binary and commands are fakes.
func testHost(t *testing.T, platform string) (unixHost, *[]string) {
	t.Helper()
	root, err := os.MkdirTemp("", "p5")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	// The root install step runs with umask 022; CI runs tests with 002, which makes new folders group-writable and
	// trips checkBinaryLocation.
	oldUmask := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(oldUmask) })
	restore := statedir.SetBaseForTest(filepath.Join(root, "base"), filepath.Join(root, "run"))
	t.Cleanup(restore)
	oldOwner, oldTrusted := fileOwner, trustedUID
	fileOwner, trustedUID = -1, os.Geteuid
	t.Cleanup(func() { fileOwner, trustedUID = oldOwner, oldTrusted })
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "units"), 0o755); err != nil {
		t.Fatal(err)
	}
	var commands []string
	h := unixHost{
		platform:  platform,
		binary:    filepath.Join(root, "bin", "pb"),
		unitPath:  filepath.Join(root, "units", "paperboatd.service"),
		readyWait: time.Second,
		now:       func() time.Time { return time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC) },
		// statedir.Ensure (P1) needs root; its own tests cover it. The installer only needs the layout to exist.
		ensure: func(statedir.Install) error {
			for _, dir := range []string{statedir.RootDir(), statedir.ConfigDir(), statedir.RuntimeDir(), filepath.Dir(statedir.WorkSocket())} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					return err
				}
			}
			return nil
		},
		// The fake source is a script: copySuppliedExecutable has its own tests.
		copyExecutable: func(path string, _ int, _ installsource.Source, target string) error {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return atomicfile.Write(target, data, ownedBy(0o755))
		},
		// statedir.ReadInstall without its root-owner check (tests run unprivileged).
		readInstall: func() (statedir.Install, error) {
			data, err := os.ReadFile(statedir.InstallFile())
			if errors.Is(err, os.ErrNotExist) {
				return statedir.Install{}, statedir.ErrNotInstalled
			}
			if err != nil {
				return statedir.Install{}, err
			}
			return statedir.DecodeInstall(data)
		},
		run: func(_ context.Context, name string, args ...string) error {
			commands = append(commands, strings.Join(append([]string{name}, args...), " "))
			return nil
		},
		ready:           func(context.Context) error { return nil },
		launchdDisabled: func(context.Context) bool { return false },
		processes:       func(context.Context, string, int) ([]int, error) { return nil, nil },
		signal:          func(int, syscall.Signal) error { return errors.New("no such process") },
		stopWait:        time.Second,
	}
	return h, &commands
}

func sourceBinary(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pb-new")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho new\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

var loginAccount = LoginUser{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice"}

func TestResolveLoginUser(t *testing.T) {
	accounts := map[string]*user.User{
		"0":    {Uid: "0", Gid: "0", Username: "root", HomeDir: "/root"},
		"1000": {Uid: "1000", Gid: "1001", Username: "alice", HomeDir: "/home/alice"},
	}
	lookup := func(id string) (*user.User, error) {
		if account, ok := accounts[id]; ok {
			return account, nil
		}
		return nil, user.UnknownUserIdError(0)
	}
	env := func(values map[string]string) func(string) string { return func(k string) string { return values[k] } }

	got, err := ResolveLoginUser(0, env(map[string]string{"SUDO_UID": "1000", "SUDO_USER": "alice"}), lookup)
	if err != nil || got != (LoginUser{Name: "alice", UID: 1000, GID: 1001, Home: "/home/alice"}) {
		t.Fatalf("sudo caller: %+v %v", got, err)
	}
	got, err = ResolveLoginUser(0, env(nil), lookup)
	if err != nil || got.Name != "root" || got.UID != 0 {
		t.Fatalf("root without sudo: %+v %v", got, err)
	}
	if got, err = ResolveLoginUser(0, env(map[string]string{"SUDO_UID": "0", "SUDO_USER": "root"}), lookup); err != nil || got.Name != "root" {
		t.Fatalf("root through sudo: %+v %v", got, err)
	}
	if _, err := ResolveLoginUser(1000, env(map[string]string{"SUDO_UID": "1000"}), lookup); !errors.Is(err, ErrNotPrivileged) {
		t.Fatalf("not root: %v", err)
	}
	if _, err := ResolveLoginUser(0, env(map[string]string{"SUDO_UID": "1000", "SUDO_USER": "mallory"}), lookup); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("SUDO_USER disagreeing with SUDO_UID: %v", err)
	}
	if _, err := ResolveLoginUser(0, env(map[string]string{"SUDO_UID": "-1"}), lookup); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("bad SUDO_UID: %v", err)
	}
	if _, err := ResolveLoginUser(0, env(map[string]string{"SUDO_UID": "4242"}), lookup); err == nil {
		t.Fatal("unknown account accepted")
	}
}

func TestDecodeServiceRequestValidates(t *testing.T) {
	source := `{"version":"2026.12.9","platform":"` + runtime.GOOS + `","architecture":"` + runtime.GOARCH + `","distribution":"custom","sha256":"` + strings.Repeat("ab", 32) + `","length":10}`
	good := `{"executable":"/tmp/pb","control_url":"https://pprbt.example","source":` + source + `}`
	if _, err := DecodeServiceRequest(strings.NewReader(good)); err != nil {
		t.Fatal(err)
	}
	withPath := strings.Replace(good, `"source":`, `"path":"/home/alice/bin:/usr/bin","source":`, 1)
	if request, err := DecodeServiceRequest(strings.NewReader(withPath)); err != nil || request.Path != "/home/alice/bin:/usr/bin" {
		t.Fatalf("request with PATH: %+v %v", request, err)
	}
	other := strings.Replace(good, runtime.GOARCH, map[string]string{"amd64": "arm64", "arm64": "amd64"}[runtime.GOARCH], 1)
	for name, body := range map[string]string{
		"relative executable": `{"executable":"pb","control_url":"https://x.example"}`,
		"http remote":         `{"executable":"/tmp/pb","control_url":"http://x.example"}`,
		"credentials in url":  `{"executable":"/tmp/pb","control_url":"https://u:p@x.example"}`,
		"unknown field":       `{"executable":"/tmp/pb","control_url":"https://x.example","login_user":"root"}`,
		"too large":           `{"executable":"/tmp/pb","control_url":"https://x.example","version":"` + strings.Repeat("a", MaxServiceRequest) + `"}`,
		"no source":           `{"executable":"/tmp/pb","control_url":"https://pprbt.example"}`,
		"other architecture":  other,
		"multi-line PATH":     strings.Replace(good, `"source":`, `"path":"/usr/bin\nX=1","source":`, 1),
		"PATH too long":       strings.Replace(good, `"source":`, `"path":"/`+strings.Repeat("a", maxRecordedPath)+`","source":`, 1),
		// D15: every entry absolute and clean.
		"empty PATH entry":    strings.Replace(good, `"source":`, `"path":"/usr/bin::/bin","source":`, 1),
		"trailing empty":      strings.Replace(good, `"source":`, `"path":"/usr/bin:","source":`, 1),
		"relative PATH entry": strings.Replace(good, `"source":`, `"path":"bin:/usr/bin","source":`, 1),
		"dot PATH entry":      strings.Replace(good, `"source":`, `"path":".:/usr/bin","source":`, 1),
		"unclean PATH entry":  strings.Replace(good, `"source":`, `"path":"/usr/bin/:/usr/../bin","source":`, 1),
	} {
		if _, err := DecodeServiceRequest(strings.NewReader(body)); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInstallWritesOneUnitTheRecordAndStartsIt(t *testing.T) {
	h, commands := testHost(t, "linux")
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "2026.12.9"}, Path: "/home/alice/bin:/usr/bin"}
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(h.binary); err != nil || !strings.Contains(string(data), "echo new") {
		t.Fatalf("binary not copied: %v", err)
	}
	unit, err := os.ReadFile(h.unitPath)
	if err != nil || !strings.Contains(string(unit), "ExecStart=/usr/lib/paperboat/pb daemon") {
		t.Fatalf("unit: %s %v", unit, err)
	}
	data, err := os.ReadFile(statedir.InstallFile())
	if err != nil {
		t.Fatal(err)
	}
	var record statedir.Install
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if record.LoginUser != "alice" || record.UID != 1000 || record.GID != 1000 || record.Home != "/home/alice" || record.ControlURL != "https://pprbt.example" || record.Version != "2026.12.9" || record.Path != "/home/alice/bin:/usr/bin" {
		t.Fatalf("install record: %+v", record)
	}
	if info, err := os.Stat(statedir.InstallFile()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("install record mode: %v %v", info, err)
	}
	want := []string{"systemctl daemon-reload", "systemctl enable paperboatd.service", "systemctl restart paperboatd.service"}
	if strings.Join(*commands, "|") != strings.Join(want, "|") {
		t.Fatalf("commands %q, want %q", *commands, want)
	}
	// No kept previous copies after success.
	for _, path := range []string{h.binary, h.unitPath, statedir.InstallFile()} {
		if _, err := os.Lstat(filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".pb-install-previous")); err == nil {
			t.Fatalf("previous copy of %s left behind", path)
		}
	}
}

func TestReinstallKeepsTheRecordedLoginUser(t *testing.T) {
	h, _ := testHost(t, "linux")
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}, Path: "/home/alice/bin"}
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	request.Source.Version, request.Path = "2", "/root/bin"
	if err := h.install(context.Background(), request, LoginUser{Name: "root", UID: 0, GID: 0, Home: "/root"}, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(statedir.InstallFile())
	if !strings.Contains(string(data), `"login_user": "alice"`) || !strings.Contains(string(data), `"version": "2"`) || !strings.Contains(string(data), `"path": "/home/alice/bin"`) {
		t.Fatalf("reinstall by another account changed the login user or their PATH, or kept the old version: %s", data)
	}
	// The login user's own reinstall records their PATH now.
	request.Source.Version, request.Path = "3", "/home/alice/.cargo/bin"
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(statedir.InstallFile()); !strings.Contains(string(data), `"path": "/home/alice/.cargo/bin"`) {
		t.Fatalf("the login user's reinstall kept the old PATH: %s", data)
	}
}

// A reinstall without --server keeps the server the machine was installed (paired) with: the CLI only knows its own
// configured server, often the build's default, and the one-service install records the paired one only in
// install.json (2026-11-13, macOS: a second pb install moved a self-hosted machine to the default server). An
// explicit --server still moves it.
func TestReinstallKeepsThePairedServerUnlessOneIsSelected(t *testing.T) {
	h, _ := testHost(t, "linux")
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://self-hosted.example", ServerSelected: true, Source: installsource.Source{Version: "1"}}
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	request.ControlURL, request.ServerSelected, request.Source.Version = "https://default.example", false, "2"
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	if record, err := h.readInstall(); err != nil || record.ControlURL != "https://self-hosted.example" || record.Version != "2" {
		t.Fatalf("reinstall without --server: %+v %v", record, err)
	}
	request.ControlURL, request.ServerSelected = "https://other.example", true
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	if record, err := h.readInstall(); err != nil || record.ControlURL != "https://other.example" {
		t.Fatalf("reinstall with --server: %+v %v", record, err)
	}
}

// pb install records its menu bar choice (--no-menu-bar or not); an install that does not choose (pb login, pb pair)
// keeps the recorded one.
func TestInstallRecordsTheMenuBarChoiceAndOtherInstallsKeepIt(t *testing.T) {
	h, _ := testHost(t, "linux")
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://control.example", Source: installsource.Source{Version: "1"},
		NoMenuBar: true, MenuBarSelected: true}
	for _, step := range []struct {
		noMenuBar, selected, want bool
	}{{true, true, true}, {false, false, true}, {false, true, false}, {true, false, false}} {
		request.NoMenuBar, request.MenuBarSelected = step.noMenuBar, step.selected
		if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
			t.Fatal(err)
		}
		if record, err := h.readInstall(); err != nil || record.NoMenuBar != step.want {
			t.Fatalf("after %+v: %+v %v", step, record, err)
		}
	}
}

// An install record that cannot be read stops a reinstall before anything changes: treated as a fresh install, the
// machine silently took the caller's (often the default) server and the caller as its login user. The refusal names
// the file and the command that clears it, as uninstall's does.
func TestReinstallOverAnUnreadableRecordChangesNothing(t *testing.T) {
	h, commands := testHost(t, "linux")
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statedir.InstallFile(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://default.example", Source: installsource.Source{Version: "2"}}
	err := h.install(context.Background(), request, loginAccount, nil)
	var refusal *InstallRecordUnreadableError
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), statedir.InstallFile()) || !strings.Contains(err.Error(), "pb install changed nothing") ||
		!strings.Contains(err.Error(), "rm -f") || !strings.Contains(err.Error(), "--server") {
		t.Fatalf("reinstall over an unreadable record: %v", err)
	}
	if data, _ := os.ReadFile(statedir.InstallFile()); string(data) != "{" {
		t.Fatalf("the record was rewritten: %q", data)
	}
	if _, err := os.Lstat(h.binary); !errors.Is(err, os.ErrNotExist) || len(*commands) != 0 {
		t.Fatalf("the install went on: binary %v, commands %q", err, *commands)
	}
}

func TestFailedFirstInstallRemovesWhatItCreated(t *testing.T) {
	h, commands := testHost(t, "linux")
	h.ready = func(context.Context) error { return errors.New("host child not ready") }
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	err := h.install(context.Background(), request, loginAccount, nil)
	if err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("install did not fail on readiness: %v", err)
	}
	for _, path := range []string{h.binary, h.unitPath, statedir.InstallFile(), statedir.Base()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left behind after a failed first install: %v", path, err)
		}
	}
	joined := strings.Join(*commands, "|")
	if !strings.Contains(joined, "systemctl stop paperboatd.service") || !strings.HasSuffix(joined, "systemctl daemon-reload") {
		t.Fatalf("rollback did not stop and forget the unit: %q", *commands)
	}
}

func TestFailedReinstallRestoresThePreviousFiles(t *testing.T) {
	h, _ := testHost(t, "linux")
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	previousRecord, _ := os.ReadFile(statedir.InstallFile())
	newer := filepath.Join(t.TempDir(), "pb-newer")
	if err := os.WriteFile(newer, []byte("#!/bin/sh\necho newer\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.ready = func(context.Context) error { return errors.New("not ready") }
	if err := h.install(context.Background(), ServiceRequest{Executable: newer, ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "2"}}, loginAccount, nil); err == nil {
		t.Fatal("reinstall did not fail")
	}
	if data, _ := os.ReadFile(h.binary); !strings.Contains(string(data), "echo new\n") {
		t.Fatalf("previous binary not restored: %q", data)
	}
	if data, _ := os.ReadFile(statedir.InstallFile()); string(data) != string(previousRecord) {
		t.Fatalf("previous record not restored: %s", data)
	}
	if _, err := os.Stat(h.unitPath); err != nil {
		t.Fatalf("previous unit not restored: %v", err)
	}
}

func TestDarwinInstallBootstrapsTheLaunchDaemon(t *testing.T) {
	h, commands := testHost(t, "darwin")
	h.unitPath = filepath.Join(filepath.Dir(h.unitPath), "com.pinksaucepasta.paperboatd.plist")
	if err := h.install(context.Background(), ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example"}, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	want := "/bin/launchctl bootout system/com.pinksaucepasta.paperboatd|/bin/launchctl enable system/com.pinksaucepasta.paperboatd|/bin/launchctl bootstrap system " + h.unitPath
	if strings.Join(*commands, "|") != want {
		t.Fatalf("commands %q", *commands)
	}
	if data, _ := os.ReadFile(h.unitPath); !strings.Contains(string(data), "<key>AbandonProcessGroup</key>") {
		t.Fatalf("plist: %s", data)
	}
}

// L15 (macOS device run, also on main): pb install over a running machine failed with "starting the Paperboat
// service: exit status 5": bootstrap ran while launchd was still removing the job bootout had just stopped. startUnit
// now waits until launchctl print no longer finds the job before it bootstraps.
func TestDarwinInstallBootstrapsOnlyOnceTheOldJobIsGone(t *testing.T) {
	h, commands := testHost(t, "darwin")
	h.launchdGoneWait = 5 * time.Second
	present := 3
	h.run = func(_ context.Context, name string, args ...string) error {
		line := strings.Join(append([]string{name}, args...), " ")
		if args[0] == "print" {
			if present > 0 {
				present--
				return nil
			}
			return errors.New("exit status 113")
		}
		if args[0] == "bootstrap" && present > 0 {
			t.Errorf("bootstrap while the old job is still loaded")
		}
		*commands = append(*commands, line)
		return nil
	}
	if err := h.startUnit(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if present != 0 || len(*commands) != 3 {
		t.Fatalf("print polls left %d, commands %q", present, *commands)
	}
}

// S10/P1 (e2e update matrix): `pb install` over an installation the owner disabled (systemctl disable, launchctl
// disable) replaces the binary and restarts paperboatd but leaves it disabled, also when the reinstall fails and the
// previous service is started again; over an enabled one, and on a first install, it enables as before.
func TestReinstallKeepsTheOwnersDisable(t *testing.T) {
	for _, test := range []struct {
		platform  string
		disabled  bool
		ready     bool
		enables   bool
		redisable bool
	}{
		{"linux", true, true, false, false}, {"linux", true, false, false, false}, {"linux", false, true, true, false},
		{"darwin", true, true, true, true}, {"darwin", true, false, true, true}, {"darwin", false, true, true, false},
	} {
		h, commands := testHost(t, test.platform)
		request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
		if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
			t.Fatal(err)
		}
		run := h.run
		h.run = func(ctx context.Context, name string, args ...string) error {
			if strings.Join(args, " ") == "is-enabled --quiet paperboatd.service" && test.disabled {
				return errors.New("exit status 1")
			}
			return run(ctx, name, args...)
		}
		h.launchdDisabled = func(context.Context) bool { return test.disabled }
		if !test.ready {
			h.ready = func(context.Context) error { return errors.New("not ready") }
			h.readyWait = 50 * time.Millisecond
		}
		*commands = nil
		request.Source.Version = "2"
		if err := h.install(context.Background(), request, loginAccount, nil); (err == nil) != test.ready {
			t.Fatalf("%+v: reinstall: %v", test, err)
		}
		joined := strings.Join(*commands, "|")
		restart := map[string]string{"linux": "systemctl restart paperboatd.service", "darwin": "/bin/launchctl bootstrap system " + h.unitPath}[test.platform]
		enable := map[string]string{"linux": "systemctl enable paperboatd.service", "darwin": "/bin/launchctl enable system/com.pinksaucepasta.paperboatd"}[test.platform]
		last := (*commands)[len(*commands)-1]
		if strings.Contains(joined, enable) != test.enables || !strings.Contains(joined, restart) ||
			(last == "/bin/launchctl disable system/com.pinksaucepasta.paperboatd") != test.redisable {
			t.Fatalf("%+v: commands %q", test, *commands)
		}
	}
}

// installed lays out an installation plus files Paperboat does not own next to it.
func installed(t *testing.T, h unixHost) (outside string) {
	t.Helper()
	if err := h.install(context.Background(), ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example"}, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	outside = filepath.Join(t.TempDir(), "keep")
	if err := os.WriteFile(outside, []byte("not ours"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Links planted inside user/ (to a file and to a directory) must be removed, never followed.
	if err := os.Symlink(outside, filepath.Join(statedir.ConfigDir(), "planted")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(statedir.ConfigDir(), "planted-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(h.binary), "other-tool"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return outside
}

// Each platform's service manager gets its own commands: the enablement read (a refused uninstall restarts the unit
// as the owner left it), the stop, and on Linux the reload after the unit file is gone.
func TestUninstallRemovesExactlyTheOwnedPaths(t *testing.T) {
	for platform, want := range map[string][]string{
		"linux": {"systemctl is-enabled --quiet paperboatd.service", "systemctl disable paperboatd.service",
			"systemctl stop paperboatd.service", "systemctl daemon-reload"},
		"darwin": {"/bin/launchctl bootout system/com.pinksaucepasta.paperboatd"},
	} {
		t.Run(platform, func(t *testing.T) { uninstallRemovesExactlyTheOwnedPaths(t, platform, want) })
	}
}

func uninstallRemovesExactlyTheOwnedPaths(t *testing.T, platform string, want []string) {
	h, commands := testHost(t, platform)
	if platform == "darwin" {
		h.unitPath = filepath.Join(filepath.Dir(h.unitPath), "com.pinksaucepasta.paperboatd.plist")
	}
	outside := installed(t, h)
	*commands = nil
	var sessionsStopped bool
	h.stopSessions = func(_ context.Context, record statedir.Install) error {
		sessionsStopped = record.LoginUser == "alice"
		return nil
	}
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{h.binary, h.unitPath, statedir.Base(), statedir.RunDir()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left behind: %v", path, err)
		}
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "not ours" {
		t.Fatalf("a link inside user/ was followed: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(h.binary), "other-tool")); err != nil {
		t.Fatalf("a file beside pb was removed: %v", err)
	}
	if !sessionsStopped {
		t.Fatal("the sessions owners were not stopped as the login user")
	}
	if !slices.Equal(*commands, want) {
		t.Fatalf("commands %q, want %q", *commands, want)
	}
}

func TestUninstallWithoutAnInstallationIsANoOp(t *testing.T) {
	h, commands := testHost(t, "linux")
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*commands) != 0 {
		t.Fatalf("commands without a unit: %q", *commands)
	}
}

// An install record that exists but cannot be read hides whose processes and home uninstall must clean up, so
// uninstall refuses, typed, before it runs a command or removes a file (main's
// TestUninstallWithACorruptLifecycleFileReportsItTypedAndChangesNothing, 15fc66e584). An absent record stays a no-op
// (TestUninstallWithoutAnInstallationIsANoOp). User mode runs the same code; its remedy has no sudo.
func TestUninstallWithAnUnreadableInstallRecordRefusesAndRemovesNothing(t *testing.T) {
	for name, body := range map[string]string{
		"garbage":       "{corrupt\x00",
		"no login user": `{"login_user":"","uid":1000,"gid":1000,"home":"/home/alice"}`,
		"root id":       `{"login_user":"alice","uid":0,"gid":1000,"home":"/home/alice"}`,
	} {
		t.Run(name, func(t *testing.T) { uninstallRefusesOverAnUnreadableRecord(t, body, "", "`sudo rm -f ") })
	}
	t.Run("user mode", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("user mode is off for root")
		}
		uninstallRefusesOverAnUnreadableRecord(t, "{corrupt", "1", "`rm -f ")
	})
}

func uninstallRefusesOverAnUnreadableRecord(t *testing.T, body, userMode, remedy string) {
	h, commands := testHostUnderASpace(t)
	installed(t, h)
	t.Setenv(usermode.Env, userMode)
	if err := os.WriteFile(statedir.InstallFile(), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	refused := uninstallRefuses(t, h, commands)
	if want := remedy + "'" + statedir.InstallFile() + "'`"; !strings.Contains(refused.Error(), want) || !strings.Contains(refused.Error(), "removed nothing") {
		t.Fatalf("the refusal does not name the record and the quoted way out %q: %s", want, refused.Error())
	}
	if data, err := os.ReadFile(statedir.InstallFile()); err != nil || string(data) != body {
		t.Fatalf("the refused uninstall changed the install record: %q %v", data, err)
	}
}

// testHostUnderASpace is testHost with the state below a folder whose name has a space, as on macOS
// (/Library/Application Support/Paperboat): every command a refusal prints must quote its paths.
func testHostUnderASpace(t *testing.T) (unixHost, *[]string) {
	h, commands := testHost(t, "linux")
	root := filepath.Dir(statedir.Base())
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(root, "Application Support", "base"), statedir.RunDir()))
	return h, commands
}

// uninstallRefuses runs uninstall, which must refuse with InstallRecordUnreadableError before any command, login-user
// step or signal, leaving the binary, the unit and the state and socket folders in place.
func uninstallRefuses(t *testing.T, h unixHost, commands *[]string) *InstallRecordUnreadableError {
	t.Helper()
	*commands = nil
	var acted []string
	h.stopSessions = func(context.Context, statedir.Install) error { acted = append(acted, "sessions"); return nil }
	h.cleanHome = func(context.Context, statedir.Install) error { acted = append(acted, "home"); return nil }
	h.processes = func(context.Context, string, int) ([]int, error) { return []int{4242}, nil }
	h.signal = func(int, syscall.Signal) error { acted = append(acted, "signal"); return nil }

	err := h.uninstall(t.Context())
	var refused *InstallRecordUnreadableError
	if !errors.As(err, &refused) || refused.Path != statedir.InstallFile() {
		t.Fatalf("an unreadable install record was reported as %v, not InstallRecordUnreadableError", err)
	}
	if !strings.Contains(err.Error(), "`"+refused.Fix+"`") {
		t.Fatalf("the refusal does not show its fix %q: %s", refused.Fix, err)
	}
	if len(*commands) != 0 || len(acted) != 0 {
		t.Fatalf("a refused uninstall ran commands %q and steps %q", *commands, acted)
	}
	for _, path := range []string{h.binary, h.unitPath, statedir.RootDir(), statedir.ConfigDir(), statedir.RuntimeDir(), filepath.Dir(statedir.WorkSocket())} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s removed by a refused uninstall: %v", path, err)
		}
	}
	return refused
}

// What is wrong with the record's place gets the one command that clears it, with the real trusted read (owner
// checks through statedir's seam, so this runs unprivileged): a directory where the record belongs is removed with
// its contents, a root/ owned by another account or open to others is fixed in place and keeps the record, and a
// file where root/ belongs is removed.
func TestUninstallRefusalFixesWhatIsWrongWithTheRecordsPlace(t *testing.T) {
	quote := func(path string) string { return "'" + path + "'" }
	for name, test := range map[string]struct {
		setup func(t *testing.T) (trusted func(uint32) bool)
		fix   func() string
		keeps bool
	}{
		"directory at the record": {
			setup: func(t *testing.T) func(uint32) bool {
				if err := os.Remove(statedir.InstallFile()); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(statedir.InstallFile(), 0o700); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			fix: func() string { return "sudo rm -rf " + quote(statedir.InstallFile()) },
		},
		"root folder owned by another account": {
			setup: func(*testing.T) func(uint32) bool { return func(uint32) bool { return false } },
			fix:   func() string { return "sudo chown root " + quote(statedir.RootDir()) },
			keeps: true,
		},
		"root folder open to others": {
			setup: func(t *testing.T) func(uint32) bool {
				if err := os.Chmod(statedir.RootDir(), 0o777); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			fix:   func() string { return "sudo chmod go-w " + quote(statedir.RootDir()) },
			keeps: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if os.Geteuid() != 0 {
				t.Setenv(usermode.Env, "") // system mode: the fixes use sudo
			}
			h, commands := testHostUnderASpace(t)
			installed(t, h)
			trusted := test.setup(t)
			if trusted == nil {
				trusted = func(uid uint32) bool { return int(uid) == os.Geteuid() }
			}
			t.Cleanup(statedir.SetTrustedOwnerForTest(trusted))
			h.readInstall = statedir.ReadInstall
			refused := uninstallRefuses(t, h, commands)
			if refused.Fix != test.fix() || refused.KeepsRecord != test.keeps {
				t.Fatalf("fix %q (keeps the record: %v), want %q (%v)", refused.Fix, refused.KeepsRecord, test.fix(), test.keeps)
			}
			var custody *statedir.CustodyError
			if !errors.As(refused.Err, &custody) {
				t.Fatalf("the cause is not a typed custody error: %v", refused.Err)
			}
		})
	}
}

func listen(t *testing.T, path string) net.Listener {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

// P-01: the socket check runs only after every process was told to stop. A daemon that is stopped by the sweep
// must not fail the uninstall with "socket still present".
func TestUninstallStopsEveryProcessBeforeCheckingTheSockets(t *testing.T) {
	h, _ := testHost(t, "linux")
	installed(t, h)
	listener := listen(t, statedir.WorkSocket())
	if l, ok := listener.(*net.UnixListener); ok {
		l.SetUnlinkOnClose(false) // a killed daemon leaves its socket file behind
	}
	var order []string
	h.stopSessions = func(context.Context, statedir.Install) error { order = append(order, "sessions"); return nil }
	alive := true
	h.processes = func(context.Context, string, int) ([]int, error) {
		if alive {
			return []int{4242}, nil
		}
		return nil, nil
	}
	h.signal = func(pid int, sig syscall.Signal) error {
		if sig == syscall.SIGTERM && alive {
			order = append(order, "term")
			_ = listener.Close()
			alive = false
		}
		if alive {
			return nil
		}
		return syscall.ESRCH
	}
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatalf("uninstall failed after stopping the daemon: %v", err)
	}
	if strings.Join(order, ",") != "sessions,term" {
		t.Fatalf("stop order %q", order)
	}
	if _, err := os.Lstat(statedir.RunDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale socket directory left: %v", err)
	}
}

func TestUninstallRefusesWhileASocketStillAnswersAndRemovesNothing(t *testing.T) {
	h, _ := testHost(t, "linux")
	installed(t, h)
	listen(t, statedir.WorkSocket())
	err := h.uninstall(context.Background())
	if !errors.Is(err, ErrStillAnswering) {
		t.Fatalf("uninstall with a live socket: %v", err)
	}
	for _, path := range []string{h.binary, statedir.InstallFile(), statedir.WorkSocket()} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s removed although a process still answered: %v", path, err)
		}
	}
}

func TestUninstallRemovesAStaleSocketNobodyAnswersOn(t *testing.T) {
	h, _ := testHost(t, "linux")
	installed(t, h)
	listener := listen(t, statedir.AdminSocket())
	listener.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = listener.Close()
	if info, err := os.Lstat(statedir.AdminSocket()); err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("fixture: stale socket missing: %v", err)
	}
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(statedir.RunDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale socket left: %v", err)
	}
}

// P-10 property: below an ancestor another account can change, nothing is removed, and the step fails only when
// something still answers.
func TestUninstallRemovesNothingBelowAnUntrustedAncestor(t *testing.T) {
	h, _ := testHost(t, "linux")
	installed(t, h)
	trustedUID = func() int { return 0 } // our own temporary directories are now "another account's"
	if os.Geteuid() == 0 {
		t.Skip("as root the temporary directories are trusted")
	}
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatalf("a silent installation below an untrusted ancestor failed: %v", err)
	}
	if _, err := os.Stat(statedir.InstallFile()); err != nil {
		t.Fatalf("removed below an untrusted ancestor: %v", err)
	}
	listen(t, statedir.WorkSocket())
	if err := h.uninstall(context.Background()); !errors.Is(err, ErrStillAnswering) {
		t.Fatalf("a live socket below an untrusted ancestor: %v", err)
	}
}

// A failed reinstall starts the previous service only after its binary and record are back (DeepSeek P5 #1).
func TestFailedReinstallStartsThePreviousServiceOnItsOwnFiles(t *testing.T) {
	h, commands := testHost(t, "linux")
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	newer := filepath.Join(t.TempDir(), "pb-newer")
	if err := os.WriteFile(newer, []byte("#!/bin/sh\necho newer\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	failing := false
	var startedOn []string
	run := h.run
	h.run = func(ctx context.Context, name string, args ...string) error {
		if failing && strings.Join(args, " ") == "restart paperboatd.service" {
			data, _ := os.ReadFile(h.binary)
			record, _ := os.ReadFile(statedir.InstallFile())
			startedOn = append(startedOn, string(data)+string(record))
		}
		return run(ctx, name, args...)
	}
	readyAfterRestart := false
	h.ready = func(context.Context) error {
		if failing && len(startedOn) > 0 {
			readyAfterRestart = true // B5: the restored service is waited for
		}
		failing = true
		return errors.New("not ready")
	}
	h.readyWait = 300 * time.Millisecond
	*commands = nil
	if err := h.install(context.Background(), ServiceRequest{Executable: newer, ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "2"}}, loginAccount, nil); err == nil {
		t.Fatal("reinstall did not fail")
	}
	if len(startedOn) != 1 || strings.Contains(startedOn[0], "newer") || !strings.Contains(startedOn[0], `"version": "1"`) {
		t.Fatalf("the previous service was started on %q", startedOn)
	}
	if last := (*commands)[len(*commands)-1]; last != "systemctl restart paperboatd.service" || !readyAfterRestart {
		t.Fatalf("rollback did not end by starting the previous service and waiting for it (waited %v): %q", readyAfterRestart, *commands)
	}
}

// A refused uninstall leaves the service running again, not stopped and disabled (DeepSeek P5 #5).
func TestRefusedUninstallStartsTheServiceAgain(t *testing.T) {
	h, commands := testHost(t, "linux")
	installed(t, h)
	if err := os.WriteFile(h.unitPath, []byte("unit"), 0o644); err != nil {
		t.Fatal(err)
	}
	listen(t, statedir.WorkSocket())
	*commands = nil
	if err := h.uninstall(context.Background()); !errors.Is(err, ErrStillAnswering) {
		t.Fatalf("uninstall with a live socket: %v", err)
	}
	if last := (*commands)[len(*commands)-1]; last != "systemctl restart paperboatd.service" {
		t.Fatalf("the service was not started again: %q", *commands)
	}
}

// KILL goes only to pids a fresh scan still finds running pb: a pid reused by another program is left alone
// (DeepSeek P5 #4).
func TestStopProcessesNeverKillsAReusedPid(t *testing.T) {
	h, _ := testHost(t, "linux")
	h.stopWait = 300 * time.Millisecond
	scans := 0
	h.processes = func(context.Context, string, int) ([]int, error) {
		scans++
		if scans == 1 {
			return []int{100, 200}, nil
		}
		return []int{200}, nil // 100 exited (its pid may now be anyone's); 200 ignores TERM
	}
	var killed []int
	h.signal = func(pid int, sig syscall.Signal) error {
		if sig == syscall.SIGKILL {
			killed = append(killed, pid)
		}
		return nil
	}
	if err := h.stopProcesses(context.Background(), 1000); err != nil {
		t.Fatal(err)
	}
	if len(killed) != 1 || killed[0] != 200 {
		t.Fatalf("killed %v, want [200]", killed)
	}
}

// G-59 (release 2026.12.11.0): on GitHub's Linux runner images a folder above /usr/local/bin/pb is writable by
// others, and the root service ran that file, so pb install refused. /opt is 777 there too. The service binary is
// below the distribution's root-only /usr/lib on Linux, and /usr/local/bin/pb is only the command's link to it.
func TestLinuxServiceBinaryIsNotTheCommandOnPath(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux layout")
	}
	h := defaultUnixHost()
	if h.binary != "/usr/lib/paperboat/pb" || h.link != "/usr/local/bin/pb" {
		t.Fatalf("service binary %q, command link %q; want /usr/lib/paperboat/pb linked from /usr/local/bin/pb", h.binary, h.link)
	}
	if !strings.Contains(string(service.PaperboatdSystemdUnitText()), "ExecStart="+h.binary+" daemon") {
		t.Fatal("the unit does not run the service binary")
	}
}

// A command folder other accounts can write (like the runner image's) no longer blocks the install: root never runs
// the link, and uninstall removes the link and the folders install created.
func TestLinuxInstallAllowsACommandFolderOthersCanWrite(t *testing.T) {
	h, _ := testHost(t, "linux")
	root := filepath.Dir(filepath.Dir(h.binary))
	h.binary = filepath.Join(root, "usr-lib", "paperboat", "pb")
	h.link = filepath.Join(root, "usr-local", "bin", "pb")
	if err := os.MkdirAll(filepath.Dir(h.link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(h.link), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := h.install(context.Background(), ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example"}, loginAccount, nil); err != nil {
		t.Fatalf("install with a writable command folder: %v", err)
	}
	if target, err := os.Readlink(h.link); err != nil || target != h.binary {
		t.Fatalf("link %q -> %q (%v), want %q", h.link, target, err, h.binary)
	}
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{h.link, filepath.Dir(h.binary)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left after uninstall: %v", path, err)
		}
	}
}

// Linux: pb runs as root from the service binary, so a folder there that others can write is refused before anything
// is written (L9 decision, same rule as rootupdate's checkBinaryLocation).
func TestInstallRefusesABinaryFolderOthersCanWrite(t *testing.T) {
	h, _ := testHost(t, "linux")
	if err := os.Chmod(filepath.Dir(h.binary), 0o775); err != nil {
		t.Fatal(err)
	}
	err := h.install(context.Background(), ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example"}, loginAccount, nil)
	if !errors.Is(err, ErrUnsafeBinaryLocation) || !strings.Contains(err.Error(), "chmod go-w") {
		t.Fatalf("install into a group-writable folder: %v", err)
	}
	for _, path := range []string{h.binary, h.unitPath, statedir.InstallFile()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s written although the binary folder is unsafe: %v", path, err)
		}
	}
}

// macOS: the real binary sits below root-only folders and the pb command on PATH is a link to it. A missing link
// folder is created; an older pb copied there is replaced; uninstall removes the link only while it is ours.
func TestDarwinInstallLinksTheCommandToTheServiceBinary(t *testing.T) {
	h, _ := testHost(t, "darwin")
	h.unitPath = filepath.Join(filepath.Dir(h.unitPath), "com.pinksaucepasta.paperboatd.plist")
	h.binary = filepath.Join(filepath.Dir(filepath.Dir(h.binary)), "Library", "Paperboat", "bin", "pb")
	h.link = filepath.Join(filepath.Dir(filepath.Dir(h.unitPath)), "usr-local", "bin", "pb")
	if err := h.install(context.Background(), ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example"}, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(h.link); err != nil || target != h.binary {
		t.Fatalf("link %q -> %q (%v), want %q", h.link, target, err, h.binary)
	}
	if data, err := os.ReadFile(h.link); err != nil || !strings.Contains(string(data), "echo new") {
		t.Fatalf("the command does not run the installed binary: %v", err)
	}
	// An older pb copied at the command path is replaced by the link, and no copy of it is kept.
	if err := os.Remove(h.link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.link, []byte("old pb"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := h.install(context.Background(), ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example"}, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	if target, _ := os.Readlink(h.link); target != h.binary {
		t.Fatalf("older pb not replaced by the link: %q", target)
	}
	if entries, _ := os.ReadDir(filepath.Dir(h.link)); len(entries) != 1 {
		t.Fatalf("leftovers next to the link: %v", entries)
	}
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(h.link); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("our link left after uninstall: %v", err)
	}
	// Someone else's pb command is never removed.
	if err := os.Symlink("/opt/elsewhere/pb", h.link); err != nil {
		t.Fatal(err)
	}
	if err := removeOurLink(h.link, h.binary); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(h.link); err != nil {
		t.Fatalf("a foreign pb link was removed: %v", err)
	}
}

func TestFailedDarwinFirstInstallRemovesTheLinkAndTheFoldersItCreated(t *testing.T) {
	h, _ := testHost(t, "darwin")
	h.unitPath = filepath.Join(filepath.Dir(h.unitPath), "com.pinksaucepasta.paperboatd.plist")
	top := filepath.Join(filepath.Dir(filepath.Dir(h.binary)), "Library")
	h.binary = filepath.Join(top, "Paperboat", "bin", "pb")
	h.link = filepath.Join(filepath.Dir(filepath.Dir(h.unitPath)), "usr-local", "bin", "pb")
	h.ready = func(context.Context) error { return errors.New("not ready") }
	if err := h.install(context.Background(), ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example"}, loginAccount, nil); err == nil {
		t.Fatal("install did not fail")
	}
	for _, path := range []string{h.link, top} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left after a failed first install: %v", path, err)
		}
	}
}

// B3 (L6 e2e plan): an offline machine (the owner's `pb service stop`, signed out) has no host child to wait for;
// paperboatd answering is ready enough, or pb install over it could never succeed.
func TestReadyAcceptsAnOfflineMachine(t *testing.T) {
	if err := readyFrom(adminapi.Status{Online: false}); err != nil {
		t.Fatalf("an offline machine is never ready: %v", err)
	}
	if err := readyFrom(adminapi.Status{Online: true}); err == nil {
		t.Fatal("an online machine without a ready host child counted as ready")
	}
	if err := readyFrom(adminapi.Status{Online: true, HostReady: true}); err != nil {
		t.Fatal(err)
	}
}

// The state directory as its own volume (a container's /var/lib/paperboat): its rmdir is busy, so uninstall empties
// it and leaves the mount point, and that is success.
func TestRemoveTreeEmptiesAStateDirectoryThatIsAMountPoint(t *testing.T) {
	base := filepath.Join(t.TempDir(), "base")
	outside := filepath.Join(t.TempDir(), "keep")
	if err := os.MkdirAll(filepath.Join(base, "user", "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "user", "config", "c"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("not ours"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(base, "planted")); err != nil {
		t.Fatal(err)
	}
	rmdir = func(string) error { return syscall.EBUSY }
	t.Cleanup(func() { rmdir = syscall.Rmdir })
	if err := removeTree(context.Background(), base); err != nil {
		t.Fatalf("removeTree = %v, want success once the mount point is empty", err)
	}
	if left, err := os.ReadDir(base); err != nil || len(left) != 0 {
		t.Fatalf("the mount point was not emptied: %v %v", left, err)
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "not ours" {
		t.Fatalf("a link inside was followed: %q %v", data, err)
	}
}
