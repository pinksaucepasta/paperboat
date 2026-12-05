package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSplitSystemdWordsReversesEscape(t *testing.T) {
	words := []string{"/opt/pb", "daemon", `a "quoted" \ value`, "100%", "$HOME"}
	line := ""
	for i, word := range words {
		if i > 0 {
			line += " "
		}
		line += systemdEscape(word)
	}
	got, err := splitSystemdWords(line)
	if err != nil || !reflect.DeepEqual(got, words) {
		t.Fatalf("splitSystemdWords(%q) = %q, %v; want %q", line, got, err, words)
	}
	if _, err := splitSystemdWords(`/bin/sh -c x`); err == nil {
		t.Fatal("unquoted ExecStart accepted")
	}
}

// A non-root user's daemon on a host without systemd: started from its unit file in its own session, one instance
// however often it is applied, and stopped by Remove.
func TestDetachedControllerStartsOneDaemonFromTheUnitAndStopsIt(t *testing.T) {
	directory := t.TempDir()
	// The daemon is this test binary, copied (a multi-call /bin/sleep would not run under another name), in a
	// helper mode that only sleeps.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(directory, "pb")
	if err := os.WriteFile(executable, body, 0o755); err != nil {
		t.Fatal(err)
	}
	definition := filepath.Join(directory, "paperboatd.service")
	unitBody := "[Service]\nExecStart=" + systemdEscape(executable) + " " + systemdEscape("-test.run=^TestDetachedHelperDaemon$") +
		"\nEnvironment=" + systemdEscape("PB_DETACHED_HELPER=1") + "\n"
	if err := os.WriteFile(definition, []byte(unitBody), 0o644); err != nil {
		t.Fatal(err)
	}
	controller := DetachedController{Definition: definition}
	ctx := context.Background()
	if err := controller.Apply(ctx, definition, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Stop(ctx, "") })
	first := detachedPID(definition)
	if first == 0 {
		t.Fatal("no daemon running after Apply")
	}
	if err := controller.Start(ctx, ""); err != nil || detachedPID(definition) != first {
		t.Fatalf("second start: %v, pid %d; want the running daemon %d kept", err, detachedPID(definition), first)
	}
	if status, _ := controller.Inspect(ctx, ""); !status.Running || !status.Registered {
		t.Fatalf("Inspect = %+v; want registered and running", status)
	}
	// This test process is the daemon's parent and never reaps it: Remove must not wait out its limit on the zombie.
	started := time.Now()
	if err := controller.Remove(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("Remove took %s, want under 5s", took)
	}
	if detachedPID(definition) != 0 {
		t.Fatal("daemon still running after Remove")
	}
	if _, err := os.Stat(definition); !os.IsNotExist(err) {
		t.Fatalf("unit file left after Remove: %v", err)
	}
}

// A caller that gives up does not wait out the check for a daemon that dies at once.
func TestDetachedControllerStartReturnsWhenTheCallerGivesUp(t *testing.T) {
	directory := t.TempDir()
	definition := filepath.Join(directory, "paperboatd.service")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(directory, "pb")
	if err := os.WriteFile(executable, body, 0o755); err != nil {
		t.Fatal(err)
	}
	unitBody := "[Service]\nExecStart=" + systemdEscape(executable) + " " + systemdEscape("-test.run=^TestDetachedHelperDaemon$") +
		"\nEnvironment=" + systemdEscape("PB_DETACHED_HELPER=1") + "\n"
	if err := os.WriteFile(definition, []byte(unitBody), 0o644); err != nil {
		t.Fatal(err)
	}
	controller := DetachedController{Definition: definition}
	t.Cleanup(func() { _ = controller.Stop(context.Background(), "") })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := controller.Start(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start = %v, want context.Canceled", err)
	}
}

func TestDetachedControllerRefusesAWritableUnit(t *testing.T) {
	definition := filepath.Join(t.TempDir(), "paperboatd.service")
	if err := os.WriteFile(definition, []byte("[Service]\nExecStart=\"/bin/sleep\" \"1\"\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(definition, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := (DetachedController{}).Start(context.Background(), definition); err == nil {
		t.Fatal("started a daemon from a group/world-writable unit")
	}
}

// TestDetachedHelperDaemon is the daemon the controller test starts: it only waits to be stopped.
func TestDetachedHelperDaemon(t *testing.T) {
	if os.Getenv("PB_DETACHED_HELPER") != "1" {
		t.Skip("helper process for TestDetachedControllerStartsOneDaemonFromTheUnitAndStopsIt")
	}
	time.Sleep(5 * time.Minute)
}

// Root without systemd (a container) has no units: its per-user services live under its home like any user's, so
// the daemon definition is written and read at the same path (review of the whoever-installs change).
func TestRootServiceRootWithoutSystemdIsItsHome(t *testing.T) {
	old := SystemdAvailable
	t.Cleanup(func() { SystemdAvailable = old })
	SystemdAvailable = func() bool { return false }
	if got := UserServiceRoot("linux", "/root", 0); got != "/root" {
		t.Fatalf("root without systemd: service root %q, want /root", got)
	}
	SystemdAvailable = func() bool { return true }
	if got := UserServiceRoot("linux", "/root", 0); got != "/" {
		t.Fatalf("root with systemd: service root %q, want /", got)
	}
}
