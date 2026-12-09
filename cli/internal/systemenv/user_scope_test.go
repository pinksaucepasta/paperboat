//go:build !windows

package systemenv

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// A plain user (pb in a container as uid 1000) gets the ENV in their own startup files and config
// dir, never /etc; a file it cannot write is reported, not skipped.
func TestInstallUserScope(t *testing.T) {
	e := testEnv(t, "linux", map[string]string{"home/.bashrc": "case $- in *i*) ;; *) return;; esac\n"}, "etc", "run/systemd/system")
	e.Home = filepath.Join(e.Root, "home")
	written, err := e.Install(map[string]string{"API_KEY": "s3cret"}, HostManager(e))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rel(t, e, e.Files()), ","); got != "home/.config/paperboat/env.sh,home/.profile,home/.bashrc,home/.config/systemd/user.conf.d/paperboat-env.conf" {
		t.Fatalf("files = %s", got)
	}
	if len(written) != 4 {
		t.Fatalf("written = %v", written)
	}
	// The user's own systemd manager, never the system one (P-06); not running here, so nothing runs.
	if m, ok := HostManager(e).(userSystemdManager); !ok || m.runtimeDir != filepath.Join(e.Root, "run", "user", strconv.Itoa(os.Getuid())) || m.Set(map[string]string{"API_KEY": "s3cret"}) != nil {
		t.Fatalf("manager = %#v", HostManager(e))
	}
	if dropIn, _ := os.ReadFile(filepath.Join(e.Home, ".config", "systemd", "user.conf.d", "paperboat-env.conf")); !strings.Contains(string(dropIn), "[Manager]\nDefaultEnvironment=\"API_KEY=s3cret\"\n") {
		t.Fatalf("user manager drop-in = %q", dropIn)
	}
	exports := filepath.Join(e.Home, ".config", "paperboat", "env.sh")
	if info, err := os.Stat(exports); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("exports: %v %v", info, err)
	}
	if bashrc, _ := os.ReadFile(filepath.Join(e.Home, ".bashrc")); !strings.HasPrefix(string(bashrc), "[ -r '"+exports+"' ] && . ") {
		t.Fatalf("bashrc = %q", bashrc)
	}
	if entries, _ := os.ReadDir(filepath.Join(e.Root, "etc")); len(entries) != 0 {
		t.Fatalf("/etc touched: %v", entries)
	}
	if got := e.Values(); len(got) != 1 || got[0] != "API_KEY=s3cret" {
		t.Fatalf("values = %v", got)
	}
	if left := e.Leftovers(); len(left) != 5 {
		t.Fatalf("leftovers = %v", left)
	}
	if _, err := e.Remove(nil); err != nil || len(e.Leftovers()) != 0 {
		t.Fatalf("remove: %v, left %v", err, e.Leftovers())
	}

	if os.Geteuid() == 0 {
		t.Skip("root writes a read-only dir")
	}
	if err := os.Chmod(e.Home, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.Home, 0o755) })
	if _, err := e.Install(map[string]string{"API_KEY": "s3cret"}, nil); err == nil || !strings.Contains(err.Error(), ".profile") {
		t.Fatalf("a write failure must be reported, got %v", err)
	}
}

// A plain user on a machine where root installed the ENV reads the system record, never a copy.
func TestForUserKeepsSystemScope(t *testing.T) {
	e := testEnv(t, "linux", map[string]string{"etc/paperboat/env-hook.json": `{"schema":"x","files":[],"values":{"A":"1"}}`})
	if got := e.forUser(filepath.Join(e.Root, "home")); got.Home != "" || got.UserHome == "" || got.RecordPath() != e.RecordPath() {
		t.Fatalf("scope = %q, user home %q", got.Home, got.UserHome)
	}
	if got := testEnv(t, "linux", nil).forUser("/home/u"); got.Home != "/home/u" {
		t.Fatalf("no system record: scope = %q", got.Home)
	}
}

// The recipe line and a user's own `pb env hook` line share the marker; each removal keeps the other.
func TestRemoveMarkedLinesKeepsAccountHook(t *testing.T) {
	account := `[ -x '/usr/bin/pb' ] && eval "$('/usr/bin/pb' env hook --emit bash 2>/dev/null)"; pb() { :; } ` + Marker + "\n"
	recipe := "[ -r '/h/.config/paperboat/env.sh' ] && . '/h/.config/paperboat/env.sh' " + Marker + "\n"
	if kept, n := RemoveMarkedLines(recipe + account); kept != account || n != 1 {
		t.Fatalf("kept %q (%d)", kept, n)
	}
}

// A plain user's process chose its own scope; root installs machine-wide afterwards: readers see
// the machine values, and the user's own install never touches the machine files.
func TestUserScopeReadsLaterMachineInstall(t *testing.T) {
	e := testEnv(t, "linux", nil, "etc")
	user := e.forUser(filepath.Join(e.Root, "home"))
	if _, err := user.Install(map[string]string{"A": "mine"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Install(map[string]string{"A": "machine"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := user.Values(); len(got) != 1 || got[0] != "A=machine" {
		t.Fatalf("values = %v", got)
	}
	if _, err := user.Install(map[string]string{"A": "mine"}, nil); err != nil { // never rewrites /etc
		t.Fatal(err)
	}
	if _, err := user.Remove(nil); err != nil {
		t.Fatal(err)
	}
	if got := e.Values(); len(got) != 1 || got[0] != "A=machine" {
		t.Fatalf("user remove touched the machine record: %v", got)
	}
}

// Which processes a scope reaches, and the manager each scope may touch (P-06): a plain user on macOS
// gets no launchd manager (launchctl setenv from the user's daemon fails), a plain user without
// systemd (a container) gets none, root gets the system manager.
func TestScopeManagersAndReach(t *testing.T) {
	mac := testEnv(t, "darwin", nil, "etc")
	if HostManager(mac) == nil || !mac.MachineWide() || !strings.Contains(mac.Reach(), "launchd jobs") {
		t.Fatalf("root on macOS: %#v %q", HostManager(mac), mac.Reach())
	}
	mac.Home = filepath.Join(mac.Root, "home")
	if HostManager(mac) != nil || mac.MachineWide() || !strings.Contains(mac.Reach(), "not launchd jobs") {
		t.Fatalf("user on macOS: %#v %q", HostManager(mac), mac.Reach())
	}
	container := testEnv(t, "linux", nil, "etc")
	container.Home = filepath.Join(container.Root, "home")
	if HostManager(container) != nil {
		t.Fatalf("user without systemd: %#v", HostManager(container))
	}
	host := testEnv(t, "linux", nil, "etc", "run/systemd/system")
	if _, ok := HostManager(host).(systemdManager); !ok || !strings.Contains(host.Reach(), "systemd services") {
		t.Fatalf("root with systemd: %#v %q", HostManager(host), host.Reach())
	}
	host.Home = filepath.Join(host.Root, "home")
	if _, ok := HostManager(host).(userSystemdManager); !ok || !strings.Contains(host.Reach(), "systemctl --user") {
		t.Fatalf("user with systemd: %#v %q", HostManager(host), host.Reach())
	}
}

// The user's running systemd manager gets the values through systemctl's environment, never its
// arguments (other local users read those): import-environment NAME..., with XDG_RUNTIME_DIR set.
func TestUserSystemdManagerImportsFromItsEnvironment(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	runtimeDir := filepath.Join(dir, "run")
	log := filepath.Join(dir, "log")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(runtimeDir, "systemd"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "systemd", "private"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"args: $*\" >> " + log + "\necho \"runtime: $XDG_RUNTIME_DIR value: $API_KEY\" >> " + log + "\n"
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	m := userSystemdManager{runtimeDir: runtimeDir}
	if err := m.Set(map[string]string{"API_KEY": "it's $HOME"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Unset([]string{"API_KEY"}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(log)
	want := "args: --user import-environment API_KEY\nruntime: " + runtimeDir + " value: it's $HOME\nargs: --user unset-environment API_KEY\nruntime: " + runtimeDir + " value: \n"
	if string(got) != want {
		t.Fatalf("systemctl saw:\n%s\nwant:\n%s", got, want)
	}
}
