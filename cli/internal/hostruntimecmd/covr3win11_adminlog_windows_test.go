//go:build windows

package hostruntimecmd

import (
	"bytes"
	"errors"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
)

// listenAdmin must join the service manager's ready error into the returned error while still returning the
// listener it created, and must return a clean error once no ready callback is stored. The admin pipe is
// SYSTEM-owned (adminapi's pipeSDDL), so creating it needs SeRestorePrivilege: paperboatd runs as SYSTEM,
// and this elevated test enables the privilege on an isolated thread token instead.
func TestCovR3Win11ListenAdminJoinsReadyError(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an elevated process")
	}
	listen := func() (net.Listener, error) {
		var listener net.Listener
		err := windowssecurity.WithRestorePrivilege(func() error {
			var err error
			listener, err = listenAdmin()
			return err
		})
		return listener, err
	}
	sentinel := errors.New("covr3win11 ready sentinel")
	calls := 0 // called synchronously by listenAdmin on this goroutine
	ready := func() error { calls++; return sentinel }
	previous := windowsServiceReady.Load()
	windowsServiceReady.Store(&ready)
	t.Cleanup(func() { windowsServiceReady.Store(previous) })

	listener, err := listen()
	if !errors.Is(err, sentinel) {
		if listener != nil {
			_ = listener.Close()
		}
		t.Fatalf("listenAdmin error = %v, want the ready sentinel joined in", err)
	}
	if listener == nil {
		t.Fatalf("listenAdmin error = %v with no listener, want the created listener returned beside the joined ready error", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatalf("closing the first admin listener: %v", err)
	}
	if calls != 1 {
		t.Fatalf("ready callback ran %d times, want 1", calls)
	}

	windowsServiceReady.Store(nil)
	listener, err = listen()
	if err != nil {
		if listener != nil {
			_ = listener.Close()
		}
		t.Fatalf("listenAdmin with no ready callback: %v", err)
	}
	if listener == nil {
		t.Fatal("listenAdmin with no ready callback returned no listener")
	}
	if err := listener.Close(); err != nil {
		t.Fatalf("closing the second admin listener: %v", err)
	}
	if calls != 1 {
		t.Fatalf("ready callback ran %d times after being cleared, want still 1", calls)
	}
}

// started hands the installer's enrollment to every host child until one confirms it: the file stays after a
// handover, enrollmentConfirmed removes it and later calls get nothing; a malformed file is removed, logged as
// unusable and handed over as nothing.
func TestCovR3Win11StartedHandsEnrollmentUntilConfirmed(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	enrollmentFile := hostinstall.WindowsEnrollmentFile()
	valid := []byte(`{"enrollment_credential":"pbe_covr3win11","machine_id":"m-covr3win11",` +
		`"owner_account_id":"user_covr3win11","owner_email":"ana@example.test"}`)
	if err := os.WriteFile(enrollmentFile, valid, 0o600); err != nil {
		t.Fatal(err)
	}
	log := &bytes.Buffer{}
	p := &windowsPlatform{log: log}
	install := statedir.Install{SID: "S-1-5-21-1-2-3-1001"}

	if got := p.started(t.Context(), install); string(got) != string(valid) {
		t.Fatalf("started() = %q, want the enrollment bytes %q", got, valid)
	}
	if got := p.started(t.Context(), install); string(got) != string(valid) {
		t.Fatalf("started() before a confirmation = %q, want the enrollment bytes again", got)
	}
	p.enrollmentConfirmed()
	if _, err := os.Lstat(enrollmentFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("enrollment file after the confirmation: err = %v, want it gone", err)
	}
	if got := p.started(t.Context(), install); got != nil {
		t.Fatalf("started() after the confirmation = %q, want nil", got)
	}
	if log.Len() != 0 {
		t.Fatalf("log after clean handovers = %q, want empty", log.String())
	}

	if err := os.WriteFile(enrollmentFile, []byte(`{"enrollment_credential":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := p.started(t.Context(), install); got != nil {
		t.Fatalf("started() on a malformed enrollment = %q, want nil", got)
	}
	if !strings.Contains(log.String(), "unusable") {
		t.Fatalf("log = %q, want an 'unusable' enrollment notice", log.String())
	}
	if _, err := os.Lstat(enrollmentFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("malformed enrollment file: err = %v, want it removed", err)
	}
}

// Without a plain, trusted root\logs (here: a junction in its place, and then no logs folder at all) the log
// writer must discard: nothing is written through the junction or into a fresh file.
func TestCovR3Win11OpenPaperboatdLogDiscardsWithoutTrustedLogs(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	junction := filepath.Join(statedir.RootDir(), "logs")
	covR3win11MakeJunction(t, junction, target)
	marker := []byte("covr3win11-discarded-marker\n")

	writer, closeLog := openPaperboatdLog()
	if writer == nil {
		t.Fatal("openPaperboatdLog returned a nil writer")
	}
	if n, err := writer.Write(marker); err != nil || n != len(marker) {
		t.Fatalf("discarded write: n = %d, err = %v", n, err)
	}
	closeLog()
	if _, err := os.Lstat(filepath.Join(target, "paperboatd.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("log reached through a junction at root\\logs: err = %v, want no file", err)
	}
	if err := os.Remove(junction); err != nil {
		t.Fatal(err)
	}

	writer, closeLog = openPaperboatdLog()
	if writer == nil {
		t.Fatal("openPaperboatdLog (no logs folder) returned a nil writer")
	}
	if n, err := writer.Write(marker); err != nil || n != len(marker) {
		t.Fatalf("discarded write (no logs folder): n = %d, err = %v", n, err)
	}
	closeLog()
	if _, err := os.Lstat(windowsChildLog("paperboatd")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("log file created with no root\\logs: err = %v, want none", err)
	}
}

// Under a trusted root\logs (prepared as the installer prepares it) an oversized paperboatd.log is cut before
// appending, while a small log keeps its earlier contents.
func TestCovR3Win11OpenPaperboatdLogTruncatesOversizedTrustedLog(t *testing.T) {
	trustedRootForTest(t) // elevated only; sets the statedir base and prepares root\
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	install := statedir.Install{LoginUser: account.Username, UID: -1, GID: -1, SID: account.Uid}
	if err := hostinstall.PrepareWindowsStateDirs(install); err != nil {
		t.Fatal(err)
	}
	path := windowsChildLog("paperboatd")
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), (4<<20)+1), 0o600); err != nil {
		t.Fatal(err)
	}

	writer, closeLog := openPaperboatdLog()
	if writer == nil {
		t.Fatal("openPaperboatdLog returned a nil writer")
	}
	marker := []byte("covr3win11-marker\n")
	if n, err := writer.Write(marker); err != nil || n != len(marker) {
		t.Fatalf("writing the marker: n = %d, err = %v", n, err)
	}
	closeLog()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != string(marker) {
		t.Fatalf("oversized log after open = %d bytes starting %q, want the marker only (cut at open)", len(body), body[:min(len(body), 32)])
	}

	writer, closeLog = openPaperboatdLog()
	second := []byte("covr3win11-second\n")
	if n, err := writer.Write(second); err != nil || n != len(second) {
		t.Fatalf("writing the second line: n = %d, err = %v", n, err)
	}
	closeLog()
	body, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := string(marker) + string(second); string(body) != want {
		t.Fatalf("small log after reopen = %q, want %q (append, not cut)", body, want)
	}
}

// newWindowsPlatform wires the installed binary path and every collaborator the daemon drives: a log writer
// with its closer, the keep-awake applier and the authorized-keys store.
func TestCovR3Win11NewWindowsPlatformWiring(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	p, err := newWindowsPlatform()
	if err != nil {
		t.Fatal(err)
	}
	if p.closeLog == nil {
		t.Fatal("newWindowsPlatform left closeLog nil")
	}
	defer p.closeLog()
	if p.executable != hostinstall.WindowsBinaryPath() {
		t.Fatalf("executable = %q, want the installed binary path %q", p.executable, hostinstall.WindowsBinaryPath())
	}
	if p.log == nil {
		t.Fatal("newWindowsPlatform left log nil")
	}
	if p.keepAwake == nil {
		t.Fatal("newWindowsPlatform left keepAwake nil")
	}
	if p.authorizedKeys == nil {
		t.Fatal("newWindowsPlatform left authorizedKeys nil")
	}
	if _, err := p.log.Write([]byte("covr3win11\n")); err != nil {
		t.Fatalf("the platform log refused a write: %v", err)
	}
}
