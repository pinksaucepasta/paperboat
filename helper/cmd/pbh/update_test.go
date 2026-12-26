package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/nodemetrics"
)

type updateRecord struct {
	states             []string
	detail, reference  string
	backedUp, restored bool
	installed          bool
	settled            []bool
}

func fakeUpdate(record *updateRecord, verifyErr, installErr error) updateSteps {
	return updateSteps{
		report: func(state, detail, reference string) {
			record.states = append(record.states, state)
			if detail != "" {
				record.detail, record.reference = detail, reference
			}
		},
		download: func(context.Context) (string, error) { return "/bundle", nil },
		verify:   func(context.Context, string) error { return verifyErr },
		extract:  func(string) (string, error) { return "/pbh", nil },
		backup: func() (func() error, error) {
			record.backedUp = true
			return func() error { record.restored = true; return nil }, nil
		},
		install: func(context.Context, string) error { record.installed = true; return installErr },
		clean:   func() {},
		settled: func(succeeded bool) error { record.settled = append(record.settled, succeeded); return nil },
	}
}

// An update reports every step; a new version that fails its health check is rolled back with the exact reason and
// a support reference; a release whose signature does not verify is refused before anything on the host changes.
func TestRunUpdateSucceedsRollsBackAndRefusesUnsigned(t *testing.T) {
	var ok updateRecord
	if err := runUpdate(context.Background(), fakeUpdate(&ok, nil, nil)); err != nil || strings.Join(ok.states, ",") != "downloading,verifying,swapping,checking,succeeded" || ok.restored || !slices.Equal(ok.settled, []bool{true}) {
		t.Fatalf("success: %v %+v", err, ok)
	}

	var unhealthy updateRecord
	err := runUpdate(context.Background(), fakeUpdate(&unhealthy, nil, errors.New("edge not ready in 120s")))
	if err == nil || !unhealthy.restored || len(unhealthy.settled) != 0 || unhealthy.states[len(unhealthy.states)-1] != "rolled_back" ||
		!strings.Contains(unhealthy.detail, "edge not ready in 120s") || !strings.HasPrefix(unhealthy.reference, "support_") {
		t.Fatalf("failed health check: %v %+v", err, unhealthy)
	}

	// A server install that failed after its new server took every request (exit servedExitCode) is not rolled back:
	// the previous files would make the service go back across post-deployment migrations.
	var served updateRecord
	err = runUpdate(context.Background(), fakeUpdate(&served, nil, fmt.Errorf("pbh install: %w: HTTPS late", errServed)))
	if err == nil || served.restored || !slices.Equal(served.settled, []bool{false}) || served.states[len(served.states)-1] != "failed" || !strings.Contains(served.detail, "nothing was rolled back") {
		t.Fatalf("served: %v %+v", err, served)
	}

	var unsigned updateRecord
	err = runUpdate(context.Background(), fakeUpdate(&unsigned, errors.New("sha256 differs"), nil))
	if err == nil || unsigned.backedUp || unsigned.installed || unsigned.states[len(unsigned.states)-1] != "failed" || !strings.Contains(unsigned.detail, "signature") {
		t.Fatalf("unsigned release: %v %+v", err, unsigned)
	}
}

// A failed server request printed by pbh itself (not returned to main) names the reference the server answered under;
// an error that never reached the server has none to name.
func TestShownNamesTheAnsweredReference(t *testing.T) {
	refused := fmt.Errorf("report: %w", containers.ResponseError{Step: "report the update", Status: 502, SupportReference: "support_00000000-0000-4000-8000-000000000002"})
	if got := shown(refused); !strings.HasSuffix(got, "(support reference support_00000000-0000-4000-8000-000000000002)") {
		t.Fatalf("shown = %q", got)
	}
	if got := shown(errors.New("dial failed")); got != "dial failed" {
		t.Fatalf("shown = %q", got)
	}
}

// A failed update check prints once an hour, and the update-floor refusal is its own kind: a transient failure printed
// first must not hide it for the rest of the hour.
func TestCheckFailuresPrintOncePerKindPerHour(t *testing.T) {
	var f checkFailures
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	transient := errors.New("connection reset")
	floor := containers.ResponseError{Status: 426}
	for _, step := range []struct {
		after time.Duration
		err   error
		want  bool
	}{
		{0, transient, true},
		{time.Minute, transient, false},
		{5 * time.Minute, floor, true},
		{6 * time.Minute, floor, false},
		{59 * time.Minute, transient, false},
		{61 * time.Minute, transient, true},
		{66 * time.Minute, floor, true},
	} {
		if got := f.due(step.err, now.Add(step.after)); got != step.want {
			t.Fatalf("after %v, %v: due = %v, want %v", step.after, step.err, got, step.want)
		}
	}
}

// Only a machine Paperboat runs says how full it is; a self-hosted one is its owner's business.
func TestOnlyManagedMachinesReportUsage(t *testing.T) {
	for scope, want := range map[string]bool{"global": true, "customer": false, "": false} {
		dir := t.TempDir()
		if scope != "" {
			state := `{"version":1,"claim":{"scope_type":"` + scope + `"}}`
			if err := os.WriteFile(filepath.Join(dir, "selfhost.json"), []byte(state), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if usage := managedUsage(dir, &nodemetrics.HostSampler{}, io.Discard); (usage != nil) != want {
			t.Errorf("scope %q: usage %+v", scope, usage)
		}
	}
}

// onSmallDisk runs the test that calls it once more, as root of a namespace of its own, with dir on a disk of 256 KiB.
func onSmallDisk(t *testing.T) (dir string) {
	t.Helper()
	if dir := os.Getenv("PBH_TEST_SMALL_DISK"); dir != "" {
		if err := syscall.Mount("small", dir, "tmpfs", 0, "size=256k"); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	again := []string{os.Args[0], "-test.run=^" + t.Name() + "$", "-test.v"}
	own := []string{"unshare", "--map-root-user", "--mount"}
	if exec.Command(own[0], "--map-root-user", "--mount", "true").Run() != nil { // refused to normal users: Ubuntu 24.04
		own = []string{"sudo", "-n", "--preserve-env=PBH_TEST_SMALL_DISK", "unshare", "--mount"}
		if exec.Command("sudo", "-n", "unshare", "--mount", "true").Run() != nil {
			t.Skip("this host allows no mount of a test's own")
		}
	}
	cmd := exec.Command(own[0], append(own[1:], again...)...)
	cmd.Env = append(os.Environ(), "PBH_TEST_SMALL_DISK="+t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return ""
}

func TestAFullDiskNeitherStopsTheServiceNorLeavesHalfAnUpdate(t *testing.T) {
	dir := onSmallDisk(t)
	if dir == "" {
		return
	}
	stubs, log := t.TempDir(), filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(filepath.Join(stubs, "systemctl"), []byte("#!/bin/sh\necho $1 >> "+log+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubs+":"+os.Getenv("PATH"))
	called := func() string { data, _ := os.ReadFile(log); return strings.Join(strings.Fields(string(data)), " ") }
	old, download := bytes.Repeat([]byte("o"), 80<<10), filepath.Join(dir, "bundle")
	pbh, list, added := filepath.Join(dir, "pbh"), filepath.Join(dir, "images.json"), filepath.Join(dir, "added")
	write := func(path string, data []byte) {
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	is := func(when, wantPBH, wantList string) {
		t.Helper()
		data, _ := os.ReadFile(pbh)
		names, _ := os.ReadFile(list)
		if len(data) == 0 || string(data[:1]) != wantPBH || string(names) != wantList {
			t.Fatalf("%s: pbh %.1q list %q", when, data, names)
		}
		if left, _ := filepath.Glob(filepath.Join(dir, "*.update-new")); len(left) != 0 {
			t.Fatalf("%s: left over %v", when, left)
		}
	}
	write(pbh, old)
	write(list, []byte("old"))
	write(download, bytes.Repeat([]byte("d"), 80<<10))
	unit := serviceUnitFile
	serviceUnitFile = list // any file that is there: this machine has the service
	t.Cleanup(func() { serviceUnitFile = unit })

	// The download took the room: the new files do not fit beside the old ones.
	var record updateRecord
	steps := fakeUpdate(&record, nil, nil)
	kept := t.TempDir()
	steps.backup = func() (func() error, error) {
		return func() error { return restorePrevious(kept) }, keepInstallation(kept, unfinishedUpdate{To: "2026.12.02.1"}, []string{pbh, list, added})
	}
	steps.clean = func() { _ = os.Remove(download) }
	stage := func() (func() error, error) {
		return stageFiles([]stagedFile{{list, []byte("new"), 0o644}, {pbh, bytes.Repeat([]byte("n"), 120<<10), 0o755}})
	}
	steps.install = func(context.Context, string) error {
		_, err := stage()
		return fmt.Errorf("%w: %w", errNotSwapped, err)
	}
	if err := runUpdate(t.Context(), steps); !errors.Is(err, syscall.ENOSPC) || !strings.Contains(record.detail, "nothing was changed") || called() != "" {
		t.Fatalf("no room for the new version: %v, systemctl %q", err, called())
	}
	is("after no room for the new version", "o", "old")
	if _, err := os.Stat(download); err == nil {
		t.Fatal("the download stayed")
	}

	// The new version starts, fills the disk and fails: without room to go back the running service is left alone.
	fill := filepath.Join(dir, "fill")
	steps.install = func(context.Context, string) error {
		swap, err := stage()
		if err == nil {
			err = swap()
		}
		if err != nil {
			t.Fatal(err)
		}
		write(added, []byte("x"))
		_ = os.WriteFile(fill, bytes.Repeat([]byte("f"), 1<<20), 0o600)
		return errors.New("not healthy")
	}
	if err := runUpdate(t.Context(), steps); !errors.Is(err, syscall.ENOSPC) || called() != "" {
		t.Fatalf("no room to go back: %v, systemctl %q", err, called())
	}
	is("after no room to go back", "n", "new")

	// The download that fills the disk is removed before going back, which is then what makes the room.
	write(pbh, old)
	_ = os.Remove(fill)
	_ = os.Remove(added)
	write(list, []byte("old"))
	steps.clean = func() { _ = os.Remove(fill) }
	if err := runUpdate(t.Context(), steps); err == nil || record.states[len(record.states)-1] != "rolled_back" || called() != "stop daemon-reload restart" {
		t.Fatalf("going back: %v %v, systemctl %q", err, record.states, called())
	}
	is("after going back", "o", "old")
	if _, err := os.Stat(added); err == nil {
		t.Fatal("a file the new version added stayed")
	}
}

func TestAServerAsksOnlyForANewerVersionOrTakesItsOwnUpdateBack(t *testing.T) {
	dir, now, installed := t.TempDir(), time.Now(), version
	t.Cleanup(func() { version = installed })
	may := func(runs, target string, at time.Time) bool {
		version = runs
		return serverMayAsk(dir, target, at) == nil
	}
	const v1, v2, v3 = "2026.12.01.1", "2026.12.02.1", "2026.12.03.1"
	for target, want := range map[string]bool{v3: true, v2: false, v1: false, "": false, "development": false, v3 + "\n": false, "2026.12.03.+1": false} {
		if may(v2, target, now) != want {
			t.Errorf("from %s to %q: want %v", v2, target, want)
		}
	}
	version = v2
	if err := keepWayBack(dir, v2, v3, now); err != nil {
		t.Fatal(err)
	}
	if !may(v3, v2, now.Add(time.Hour)) {
		t.Error("the server cannot take its own update back")
	}
	// The first of three nodes, when the third fails at the end of its watch.
	longest := containers.UpgradeRequest{Hold: 23*time.Hour + 59*time.Minute}
	if err := longest.Validate(); err != nil {
		t.Fatal(err)
	}
	if !may(v3, v2, now.Add(3*(longest.Hold+time.Hour))) {
		t.Error("with a hold of 23:59 the region cannot go back")
	}
	if may(v3, v1, now) || may(v3, v2, now.Add(wayBackFor+time.Minute)) || may(v2, v1, now) {
		t.Error("the way back leads further than the last update")
	}
	version = v3
	if err := keepWayBack(dir, v3, v2, now); err != nil {
		t.Fatal(err)
	}
	if may(v3, v2, now) {
		t.Error("the way back is there twice")
	}
	// The commands the server's requests run refuse it before anything is downloaded.
	useSettings(t, "")
	version = v2
	if err := run(t.Context(), []string{"update-task", "--state-dir", dir, "--id", "x", "--kind", "update", "--to", v1}, io.Discard); err == nil || !strings.Contains(err.Error(), "only ask for a newer one") {
		t.Errorf("update-task: %v", err)
	}
}
