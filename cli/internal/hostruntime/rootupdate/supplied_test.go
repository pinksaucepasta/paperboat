package rootupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/binarytarget"
)

const devVersion = "dev-ab12cd3"

// suppliedFile writes a candidate build owned by the test user (the daemon's own owner in user mode).
func suppliedFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(tempDir(t), "pb-supplied")
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	trustOwner(t, path)
	return path
}

// reports makes the staged candidate report version.
func (h *harness) reports(version string) {
	h.deps.VersionOf = func(context.Context, string) (string, error) { return version, nil }
}

// refuse applies the supplied file and requires err and an installed binary, update directory and installed
// directory that are exactly as before. A not-newer build attempts nothing: the last update's record stays as it was.
func (h *harness) refuse(path string, force bool, want error) {
	h.t.Helper()
	updated := Outcome{Result: "updated", From: "2026.12.8.1", To: h.deps.Version, At: time.Unix(1, 0).UTC()}
	if err := recordOutcome(updated); err != nil {
		h.t.Fatal(err)
	}
	if _, err := New(h.deps).ApplySupplied(context.Background(), path, force); !errors.Is(err, want) {
		h.t.Fatalf("err = %v, want %v", err, want)
	}
	if got := h.read(h.binary); got != "old binary" {
		h.t.Fatalf("installed binary changed: %q", got)
	}
	if exists(PreviousBinary()) || exists(updatePath(pendingName)) {
		h.t.Fatal("previous copy or pending record written for a refused build")
	}
	if entries, _ := os.ReadDir(filepath.Dir(h.binary)); len(entries) != 1 {
		h.t.Fatalf("staging left in the install directory: %v", entries)
	}
	last, _ := readLast()
	if errors.Is(want, ErrNotNewer) {
		if last == nil || last.Result != updated.Result || last.From != updated.From || last.To != updated.To || !last.At.Equal(updated.At) {
			h.t.Fatalf("a not-newer refusal replaced the last update's record: %+v", last)
		}
		return
	}
	if last == nil || last.Result != "failed" {
		h.t.Fatalf("last = %+v", last)
	}
	// Status is readable by every local account: the supplied path is not in it.
	if strings.Contains(last.Error, path) || strings.Contains(last.Error, filepath.Dir(path)) {
		h.t.Fatalf("last.json error names the supplied path: %q", last.Error)
	}
}

func TestApplySuppliedReplacesBinaryKeepsPreviousRecordsPendingAndRestarts(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(devVersion)
	path := suppliedFile(t, "supplied binary")
	raw, err := New(h.deps).ApplySupplied(context.Background(), path, false)
	if err != nil {
		t.Fatal(err)
	}
	var outcome Outcome
	if err := json.Unmarshal(raw, &outcome); err != nil || outcome.Result != "restarting" || outcome.From != oldVersion || outcome.To != devVersion {
		t.Fatalf("outcome %s, %v", raw, err)
	}
	if got := h.read(h.binary); got != "supplied binary" {
		t.Fatalf("installed binary = %q", got)
	}
	if got := h.read(PreviousBinary()); got != "old binary" {
		t.Fatalf("pb.previous = %q", got)
	}
	sum := sha256.Sum256([]byte("supplied binary"))
	pending, err := readPending()
	if err != nil || pending == nil || pending.From != oldVersion || pending.To != devVersion || pending.SHA256 != hex.EncodeToString(sum[:]) || pending.PreviousLength != int64(len("old binary")) {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if last, _ := readLast(); last == nil || last.Source != "supplied" || last.SHA256 != hex.EncodeToString(sum[:]) || strings.Contains(string(raw), path) {
		t.Fatalf("last = %+v (outcome %s)", last, raw)
	}
	if got := h.read(path); got != "supplied binary" || h.source.fetches() != 0 {
		t.Fatalf("supplied file %q, %d downloads", got, h.source.fetches())
	}
	h.waitExit()
}

func TestApplySuppliedRefusesAFileThatIsNotATrustedRegularFile(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(devVersion)
	h.refuse(t.TempDir(), false, ErrInvalidSupplied) // a directory
	h.refuse("pb-relative", false, ErrInvalidSupplied)
	h.refuse(filepath.Join(t.TempDir(), "missing"), false, ErrInvalidSupplied)
	empty := suppliedFile(t, "")
	h.refuse(empty, false, ErrInvalidSupplied)
	big := suppliedFile(t, "x")
	if err := os.Truncate(big, maxBinaryBytes+1); err != nil {
		t.Fatal(err)
	}
	h.refuse(big, false, ErrInvalidSupplied)
}

func TestApplySuppliedRefusesABuildThatFailsTheFormatCheck(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(devVersion)
	h.deps.Validate = func(string, string, string) error { return errors.New("not an ELF for this platform") }
	path := suppliedFile(t, "supplied binary")
	h.refuse(path, false, ErrInvalidSupplied)
	h.refuse(path, true, ErrInvalidSupplied) // force never skips the format check
}

func TestApplySuppliedRefusesABuildWhoseVersionCannotBeRead(t *testing.T) {
	h := setup(t, oldVersion)
	broken := errors.New("did not start")
	h.deps.VersionOf = func(context.Context, string) (string, error) { return "", broken }
	path := suppliedFile(t, "supplied binary")
	h.refuse(path, true, broken)
	h.reports("../etc/passwd")
	h.refuse(path, true, ErrInvalidSupplied) // not a label, with or without force
}

func TestApplySuppliedForceSkipsOnlyTheNativeSignatureAndLogsIt(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(devVersion)
	var log bytes.Buffer
	h.deps.Log = slog.New(slog.NewTextHandler(&log, nil))
	verified := 0
	h.deps.Verify = func(context.Context, string, Release) error { verified++; return errors.New("unsigned") }
	path := suppliedFile(t, "supplied binary")
	h.refuse(path, false, ErrInvalidSupplied)
	if verified != 1 || strings.Contains(log.String(), "forced") {
		t.Fatalf("verified %d times, log %q", verified, log.String())
	}
	if _, err := New(h.deps).ApplySupplied(context.Background(), path, true); err != nil {
		t.Fatal(err)
	}
	if verified != 1 || h.read(h.binary) != "supplied binary" {
		t.Fatalf("force ran the signature check (%d) or did not install", verified)
	}
	sum := sha256.Sum256([]byte("supplied binary"))
	if line := log.String(); !strings.Contains(line, "forced update") || !strings.Contains(line, hex.EncodeToString(sum[:])) || strings.Contains(line, filepath.Base(path)) {
		t.Fatalf("the forced use is not logged with its digest only (no path): %q", line)
	}
	h.waitExit()
}

func TestApplySuppliedRefusesTheRunningOrAnOlderReleaseUnlessForced(t *testing.T) {
	for name, tc := range map[string]struct{ running, reported string }{
		"same release":                     {oldVersion, oldVersion},
		"older release":                    {oldVersion, "2026.12.8.1"},
		"same label":                       {"dev-aaa1111", "dev-aaa1111"},
		"same release written another way": {oldVersion, "2026.12.09.1"},
	} {
		t.Run(name, func(t *testing.T) {
			h := setup(t, tc.running)
			h.reports(tc.reported)
			path := suppliedFile(t, "supplied binary")
			h.refuse(path, false, ErrNotNewer)
			if _, err := New(h.deps).ApplySupplied(context.Background(), path, true); err != nil {
				t.Fatal(err)
			}
			if h.read(h.binary) != "supplied binary" {
				t.Fatal("forced build not installed")
			}
			h.waitExit()
		})
	}
}

func TestApplySuppliedAcceptsABuildLabelOverAnotherLabel(t *testing.T) {
	h := setup(t, "dev-aaa1111")
	h.reports(devVersion)
	if _, err := New(h.deps).ApplySupplied(context.Background(), suppliedFile(t, "supplied binary"), false); err != nil {
		t.Fatal(err)
	}
	if pending, err := readPending(); err != nil || pending == nil || pending.From != "dev-aaa1111" || pending.To != devVersion {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	h.waitExit()
}

func TestPendingKeepsBuildLabelsAndRefusesUnsafeOnes(t *testing.T) {
	setup(t, oldVersion) // the update directory
	for to, ok := range map[string]bool{devVersion: true, "2026.12.10.1": true, "../x": false, "a/b": false, "": false, "-x": false, strings.Repeat("a", 65): false} {
		if err := writeJSON(pendingName, validPending(devVersion, to)); err != nil {
			t.Fatal(err)
		}
		if pending, err := readPending(); (err == nil) != ok || ok && pending.To != to || ok && pending.From != devVersion {
			t.Fatalf("to %q: %+v, %v (want ok=%v)", to, pending, err, ok)
		}
	}
	digest := strings.Repeat("A", 64)
	for _, tc := range []struct {
		source, sha256 string
		ok             bool
	}{{"", "", true}, {sourceSupplied, digest, true}, {"other", "", false}, {"", "not-a-digest", false}, {"", digest + "0", false}} {
		pending := validPending(oldVersion, devVersion)
		pending.Source, pending.SHA256 = tc.source, tc.sha256
		if err := writeJSON(pendingName, pending); err != nil {
			t.Fatal(err)
		}
		if _, err := readPending(); (err == nil) != tc.ok {
			t.Fatalf("source %q, sha256 %q: %v (want ok=%v)", tc.source, tc.sha256, err, tc.ok)
		}
	}
}

// A supplied build goes through the same stability window: ready, then gone inside the window, rolls back. Its
// label is not kept in bad.json: that list only gates the automatic updater, and an unreleased label marked bad
// would block the real release of that version.
func TestSuppliedBuildThatFailsAfterReadyRollsBack(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(devVersion)
	if _, err := New(h.deps).ApplySupplied(context.Background(), suppliedFile(t, "supplied binary"), false); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = devVersion
	next.StabilityWindow = time.Minute // never elapses: only the failing poll ends the window
	calls := 0
	ready := func(context.Context) bool { calls++; return calls <= 3 }
	if err := New(next).ConfirmOrRollback(context.Background(), ready); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("err = %v", err)
	}
	if last, _ := readLast(); last == nil || last.Result != "rolled_back" || last.To != devVersion || !strings.Contains(last.Error, "stopped within") {
		t.Fatalf("last = %+v", last)
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("binary = %q", got)
	}
	if bad := mustReadBad(t); len(bad.Versions) != 0 || exists(updatePath(pendingName)) {
		t.Fatalf("bad %v, pending left %v", bad.Versions, exists(updatePath(pendingName)))
	}
}

func TestSuppliedBuildThatStaysReadyIsConfirmed(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(devVersion)
	if _, err := New(h.deps).ApplySupplied(context.Background(), suppliedFile(t, "supplied binary"), false); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = devVersion
	if err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if last, _ := readLast(); last == nil || last.Result != "updated" || last.To != devVersion || exists(updatePath(pendingName)) {
		t.Fatalf("last = %+v", last)
	}
}

func TestApplySuppliedRefusedWhileAnUpdateIsPending(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(devVersion)
	if err := writeJSON(pendingName, validPending(oldVersion, newVersion)); err != nil {
		t.Fatal(err)
	}
	if _, err := New(h.deps).ApplySupplied(context.Background(), suppliedFile(t, "supplied binary"), true); !errors.Is(err, ErrInProgress) {
		t.Fatalf("err = %v", err)
	}
	if got := h.read(h.binary); got != "old binary" || exists(PreviousBinary()) {
		t.Fatalf("installed %q, previous kept %v", got, exists(PreviousBinary()))
	}
}

func TestApplySuppliedUnsupportedAndWithoutRestart(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(devVersion)
	path := suppliedFile(t, "supplied binary")
	unsupported := errors.New("unsupported")
	h.deps.Supported = func() error { return unsupported }
	if _, err := New(h.deps).ApplySupplied(context.Background(), path, true); !errors.Is(err, unsupported) {
		t.Fatalf("err = %v", err)
	}
	h.deps.Supported = func() error { return nil }
	h.deps.Restart = nil
	h.refuse(path, true, ErrNoRestart)
}

func mustReadBad(t *testing.T) Bad {
	t.Helper()
	bad, err := readBad()
	if err != nil {
		t.Fatal(err)
	}
	return bad
}

// stallSupplied makes the supplied file's open (stall "open") or its first read during the copy (stall "read") wait
// until answer is closed, as a stalled FUSE or network file system would. Each real open's file and error are sent
// on the returned channel.
func stallSupplied(t *testing.T, stall string, answer chan struct{}) <-chan error {
	t.Helper()
	opened := make(chan error, 4)
	open, read := openSuppliedFile, readSupplied
	t.Cleanup(func() { openSuppliedFile, readSupplied = open, read })
	openSuppliedFile = func(path string) (*os.File, error) {
		if stall == "open" {
			<-answer
		}
		file, err := open(path)
		opened <- err
		if err == nil {
			t.Cleanup(func() {
				if _, err := file.Stat(); err == nil { // os.ErrClosed on Unix, an invalid handle on Windows
					t.Error("the supplied file's handle was left open")
				}
			})
		}
		return file, err
	}
	if stall == "read" {
		readSupplied = func(file *os.File) io.Reader { return stalledReader{answer: answer, file: file} }
	}
	return opened
}

type stalledReader struct {
	answer chan struct{}
	file   *os.File
}

func (r stalledReader) Read(p []byte) (int, error) {
	<-r.answer
	return r.file.Read(p)
}

// waitReaderDone waits for an abandoned reader to return and clear the bound.
func waitReaderDone(t *testing.T, u *Updater) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); u.stuckReader.Load(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the abandoned reader did not finish after its file system answered")
		}
	}
}

// An open or a read that never answers (a stalled FUSE or network file system) fails the request with
// ErrFileSystemTimeout by its deadline, and the update lock is free again. While the abandoned reader is still
// blocked, a second supplied install is refused at once instead of starting another; once the file system answers,
// the reader closes its handle, removes its copy and clears the way, and the next install proceeds.
func TestApplySuppliedGivesUpOnAFileSystemThatDoesNotAnswer(t *testing.T) {
	for _, stall := range []string{"open", "read"} {
		t.Run(stall, func(t *testing.T) {
			h := setup(t, oldVersion)
			path := suppliedFile(t, "supplied binary")
			answer := make(chan struct{})
			opened := stallSupplied(t, stall, answer)
			u := New(h.deps)
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			started := time.Now()
			if _, err := u.ApplySupplied(ctx, path, true); !errors.Is(err, ErrFileSystemTimeout) {
				t.Fatalf("err = %v, want %v", err, ErrFileSystemTimeout)
			}
			if waited := time.Since(started); waited > 5*time.Second {
				t.Fatalf("the request took %v past its 200 ms deadline", waited)
			}
			if !u.mu.TryLock() {
				t.Fatal("the update lock is still held after the deadline")
			}
			u.mu.Unlock()
			if _, err := u.ApplySupplied(context.Background(), path, true); !errors.Is(err, ErrSuppliedStuck) {
				t.Fatalf("second request while the reader is blocked: err = %v, want %v", err, ErrSuppliedStuck)
			}
			close(answer)
			if err := <-opened; err != nil {
				t.Fatalf("the supplied file did not open: %v", err)
			}
			waitReaderDone(t, u)
			if entries, _ := os.ReadDir(filepath.Dir(h.binary)); len(entries) != 1 {
				t.Fatalf("the abandoned reader left its copy beside the binary: %v", entries)
			}
			if _, err := u.ApplySupplied(context.Background(), path, true); err != nil {
				t.Fatalf("the next request after the file system answered: %v", err)
			}
			if err := <-opened; err != nil {
				t.Fatalf("the next request's open: %v", err)
			}
			h.waitExit()
		})
	}
}

// A caller that cancels (the admin connection closed) gets the cancel, not ErrFileSystemTimeout: the file system did
// not miss a deadline.
func TestApplySuppliedReportsACancelAsACancel(t *testing.T) {
	h := setup(t, oldVersion)
	path := suppliedFile(t, "supplied binary")
	answer := make(chan struct{})
	stallSupplied(t, "open", answer)
	u := New(h.deps)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	if _, err := u.ApplySupplied(ctx, path, true); !errors.Is(err, context.Canceled) || errors.Is(err, ErrFileSystemTimeout) {
		t.Fatalf("err = %v, want %v", err, context.Canceled)
	}
	close(answer)
	waitReaderDone(t, u)
}

// A copy handed over after the request's context ended is removed and the request fails on the ended context, so
// nothing downstream reads the copy with a dead context (a bundle would report "signed proof does not verify").
func TestDeliveredDropsACopyFinishedAfterTheDeadline(t *testing.T) {
	copy := filepath.Join(tempDir(t), "copy")
	if err := os.WriteFile(copy, []byte("copied"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	if _, _, err := delivered(ctx, snapshot{path: copy, digest: "x"}); !errors.Is(err, ErrFileSystemTimeout) {
		t.Fatalf("err = %v, want %v", err, ErrFileSystemTimeout)
	}
	if _, err := os.Lstat(copy); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the late copy was kept: %v", err)
	}
	if path, _, err := delivered(context.Background(), snapshot{path: copy, digest: "x"}); err != nil || path != copy {
		t.Fatalf("a copy delivered in time: %q, %v", path, err)
	}
}

// A copy left in update/supplied by a reader that a crash or restart cut short is removed when the updater starts.
func TestRunRemovesStaleSuppliedCopies(t *testing.T) {
	h := setup(t, oldVersion)
	copies := updatePath(suppliedName)
	if err := ensureStateDir(copies); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(copies, ".pb.new-123")
	if err := os.WriteFile(stale, []byte("partial copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.deps.Supported = func() error { return errors.New("automatic updates are off in this test") } // Run returns at once
	t.Cleanup(func() { current.Store(nil) })
	if err := Run(context.Background(), h.deps); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the stale copy is still there: %v", err)
	}
}

// Restores main 15fc66e584 TestUpdateFromAFileThatIsNotAPaperboatBuildIsRefusedClearly: a text file, checked by the real
// format check, is refused as not a pb build, in words that do not leak the operating system's loader error or the path.
func TestApplySuppliedNamesAFileThatIsNotABuild(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(devVersion)
	h.deps.Validate = binarytarget.Validate
	path := suppliedFile(t, "hello\n")
	_, err := New(h.deps).ApplySupplied(context.Background(), path, false)
	if !errors.Is(err, ErrInvalidSupplied) || !strings.Contains(err.Error(), "not a valid pb build") ||
		strings.Contains(err.Error(), "exec format") || strings.Contains(err.Error(), filepath.Dir(path)) {
		t.Fatalf("a file that is not a build was refused as %v", err)
	}
}

// Restores the service half of main 15fc66e584 TestUpdateFromSaysWhenItIsAlreadyOnThatVersion: refusing the running
// version names both versions and the way to install it anyway.
func TestApplySuppliedNotNewerNamesBothVersionsAndForce(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(oldVersion)
	_, err := New(h.deps).ApplySupplied(context.Background(), suppliedFile(t, "supplied binary"), false)
	if !errors.Is(err, ErrNotNewer) || strings.Count(err.Error(), oldVersion) != 2 || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("the running version was refused as %v", err)
	}
}

// Restores main 15fc66e584 TestUpdateWhileAnActivationFinishesSaysSoAtOnce: an update asked while another one is still
// being verified is refused at once, naming the version that is finishing and what to run, not a bare refusal.
func TestUpdateWhileAnActivationFinishesNamesTheVersionAtOnce(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(devVersion)
	if err := writeJSON(pendingName, validPending(oldVersion, newVersion)); err != nil {
		t.Fatal(err)
	}
	for name, apply := range map[string]func() error{
		"pb update": func() error { _, err := New(h.deps).Now(context.Background()); return err },
		"pb update --from": func() error {
			_, err := New(h.deps).ApplySupplied(context.Background(), suppliedFile(t, "supplied binary"), true)
			return err
		},
	} {
		err := apply()
		if !errors.Is(err, ErrInProgress) || !strings.Contains(err.Error(), "version "+newVersion+" is installed and being verified") || !strings.Contains(err.Error(), "pb update status") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
