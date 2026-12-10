//go:build !windows

package systemenv

import (
	"context"
	"os"
	"path/filepath"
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
	if got := strings.Join(rel(t, e, e.Files()), ","); got != "home/.config/paperboat/env.sh,home/.profile,home/.bashrc" {
		t.Fatalf("files = %s", got)
	}
	if len(written) != 3 {
		t.Fatalf("written = %v", written)
	}
	if HostManager(e) != nil {
		t.Fatal("a plain user must not touch the systemd manager")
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
	if left := e.Leftovers(); len(left) != 4 {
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

// Only a machine-wide (root) install touches a service manager (P-06): a plain user on macOS gets no
// launchd manager (launchctl setenv from the user's daemon fails, which failed the recipe's env
// section), and pb names which processes each scope reaches.
func TestScopeManagersAndReach(t *testing.T) {
	mac := testEnv(t, "darwin", nil, "etc")
	if HostManager(mac) == nil || !mac.MachineWide() || !strings.Contains(mac.Reach(), "launchd daemons") {
		t.Fatalf("root on macOS: %#v %q", HostManager(mac), mac.Reach())
	}
	mac.Home = filepath.Join(mac.Root, "home")
	if HostManager(mac) != nil || mac.MachineWide() || !strings.Contains(mac.Reach(), "not services") {
		t.Fatalf("user on macOS: %#v %q", HostManager(mac), mac.Reach())
	}
	host := testEnv(t, "linux", nil, "etc", "run/systemd/system")
	if _, ok := HostManager(host).(systemdManager); !ok || !strings.Contains(host.Reach(), "systemd services") {
		t.Fatalf("root with systemd: %#v %q", HostManager(host), host.Reach())
	}
	host.Home = filepath.Join(host.Root, "home")
	if HostManager(host) != nil {
		t.Fatalf("user with systemd: %#v", HostManager(host))
	}
}

// The block markers count only as whole lines: a value that contains the end marker text must not
// end the block early, or the rest of the block stays in /etc/environment after the uninstall.
func TestRemoveBlockMatchesWholeLines(t *testing.T) {
	content := "KEEP=1\n" + BlockBegin + "\nA=\"x " + BlockEnd + " y\"\nB=\"2\"\n" + BlockEnd + "\nAFTER=1\n"
	got, removed := RemoveBlock(content)
	if !removed || got != "KEEP=1\nAFTER=1\n" {
		t.Fatalf("RemoveBlock = %q %v", got, removed)
	}
	if got, removed := RemoveBlock("X=\"" + BlockBegin + "\"\n"); removed || got != "X=\""+BlockBegin+"\"\n" {
		t.Fatalf("a begin marker inside a value started a block: %q", got)
	}
}

type foreignManager struct {
	foreign map[string]bool
	set     map[string]string
}

func (m *foreignManager) Set(_ context.Context, values map[string]string) error {
	m.set = values
	return nil
}
func (m *foreignManager) Unset(context.Context, []string) error { return nil }
func (m *foreignManager) Foreign(name string) bool              { return m.foreign[name] }

// A name someone else already set in the machine environment (Windows' own, an administrator's) is
// never taken over, so a later removal cannot delete it; a name an earlier install set stays ours.
func TestInstallLeavesForeignManagerNames(t *testing.T) {
	e := testEnv(t, "linux", nil, "etc")
	m := &foreignManager{foreign: map[string]bool{"JAVA_HOME": true}}
	if _, err := e.Install(map[string]string{"JAVA_HOME": "/x", "API_KEY": "1"}, m); err == nil || !strings.Contains(err.Error(), "left JAVA_HOME alone") {
		t.Fatalf("a skipped name must be reported: %v", err)
	}
	if _, taken := m.set["JAVA_HOME"]; taken || m.set["API_KEY"] != "1" {
		t.Fatalf("set = %v", m.set)
	}
	if record, _ := e.ReadRecord(); record.Values["JAVA_HOME"] != "" {
		t.Fatalf("record claims a foreign name: %v", record.Values)
	}
	m.foreign["API_KEY"], m.foreign["api_key"] = true, true // now in the manager because we set it
	if _, err := e.Install(map[string]string{"api_key": "1"}, m); err != nil || m.set["api_key"] != "1" {
		t.Fatalf("a recased name of ours was dropped (the Windows environment ignores case): %v %v", m.set, err)
	}
	if _, err := e.Install(map[string]string{"API_KEY": "2"}, m); err != nil || m.set["API_KEY"] != "2" {
		t.Fatalf("our own name was dropped: %v %v", m.set, err)
	}
}

// Windows' own machine names are reserved on Windows only; elsewhere OS or USERNAME is an app's value.
func TestWindowsReservedNamesOnlyOnWindows(t *testing.T) {
	values := map[string]string{"OS": "linux-app", "API_KEY": "1"}
	if got := (Env{GOOS: "linux"}).Filter(values); got["OS"] != "linux-app" || got["API_KEY"] != "1" {
		t.Fatalf("linux filter = %v", got)
	}
	if got := (Env{GOOS: "windows"}).Filter(values); got["OS"] != "" || got["API_KEY"] != "1" {
		t.Fatalf("windows filter = %v", got)
	}
}
