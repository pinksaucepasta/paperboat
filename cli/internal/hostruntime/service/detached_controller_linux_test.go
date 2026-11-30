package service

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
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
	sleep, err := os.ReadFile("/bin/sleep")
	if err != nil {
		t.Skip("no /bin/sleep")
	}
	executable := filepath.Join(directory, "pb")
	if err := os.WriteFile(executable, sleep, 0o755); err != nil {
		t.Fatal(err)
	}
	definition := filepath.Join(directory, "paperboatd.service")
	body := "[Service]\nExecStart=" + systemdEscape(executable) + " " + systemdEscape("300") + "\nEnvironment=" + systemdEscape("PB_TEST=1") + "\n"
	if err := os.WriteFile(definition, []byte(body), 0o644); err != nil {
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
	if err := controller.Remove(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if detachedPID(definition) != 0 {
		t.Fatal("daemon still running after Remove")
	}
	if _, err := os.Stat(definition); !os.IsNotExist(err) {
		t.Fatalf("unit file left after Remove: %v", err)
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
