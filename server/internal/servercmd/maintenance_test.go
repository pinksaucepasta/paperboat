package servercmd

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
)

// With the database gone, on writes the machine's own file and says what else to do, status shows it, off removes it.
func TestMaintenanceCommandWithoutADatabase(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAPERBOAT_STATE_DIRECTORY", dir)
	t.Setenv("PAPERBOAT_DATABASE_DSN", "postgres://nobody@127.0.0.1:1/none?sslmode=disable")
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runMaintenance(args, &out, &out)
		return out.String(), err
	}
	if out, err := run("on", "-text", "Restoring.", "-until", "2h"); err != nil || !strings.Contains(out, "this machine only") {
		t.Fatalf("on = %q, %v", out, err)
	}
	file, err := maintenance.ReadFile(dir)
	if err != nil || file == nil || file.Text != "Restoring." || time.Until(*file.ExpectedEnd) < time.Hour {
		t.Fatalf("file = %+v, %v", file, err)
	}
	if out, err := run("status"); err == nil || !strings.Contains(out, "This machine is in maintenance by its own file") {
		t.Fatalf("status = %q, %v", out, err)
	}
	if _, err = run("off"); err == nil || !strings.Contains(err.Error(), "this machine's own maintenance is over") {
		t.Fatalf("off = %v", err)
	}
	if file, err = maintenance.ReadFile(dir); err != nil || file != nil {
		t.Fatalf("file after off = %+v, %v", file, err)
	}
	for _, bad := range [][]string{nil, {"sometimes"}, {"off", "-text", "x"}, {"on", "-until", "yesterday"}, {"on", "now"}} {
		if _, err = run(bad...); err == nil {
			t.Errorf("maintenance %v was accepted", bad)
		}
	}
	t.Setenv("PAPERBOAT_STATE_DIRECTORY", "")
	if _, err = run("on"); err == nil || !strings.Contains(err.Error(), "state directory") {
		t.Fatalf("without a state directory = %v", err)
	}
}
