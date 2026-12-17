//go:build windows

package hostruntimecmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

func covR3win13CurrentSID(t *testing.T) string {
	t.Helper()
	sid, err := currentWindowsSID()
	if err != nil || sid == "" {
		t.Skipf("requires the current user token: %v", err)
	}
	return sid
}

func covR3win13CallBounded(t *testing.T, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("call did not return within 5s")
	}
	return nil
}

type covR3win13RecordingControl struct {
	mu       sync.Mutex
	writeErr error
	calls    int
	data     []byte
}

func (c *covR3win13RecordingControl) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	c.data = append(c.data, p...)
	return len(p), nil
}

func (c *covR3win13RecordingControl) Close() error { return nil }

func (c *covR3win13RecordingControl) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.data)
}

func (c *covR3win13RecordingControl) writeCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func covR3win13NonCanonicalSID() (string, bool) {
	for _, candidate := range []string{"s-1-5-18", "S-01-5-18", "SY", "S-1-5-18 "} {
		sid, err := windows.StringToSid(candidate)
		if err == nil && sid != nil && sid.IsValid() && sid.String() != candidate {
			return candidate, true
		}
	}
	return "", false
}

func TestCovR3Win13EnsureWindowsHostdStateDirectoryRefusesUnsafe(t *testing.T) {
	sidValue := covR3win13CurrentSID(t)
	sid, err := windows.StringToSid(sidValue)
	if err != nil || sid == nil {
		t.Fatalf("current SID %q does not parse: %v", sidValue, err)
	}
	wantDACL := "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + sidValue + ")"

	assertInvalid := func(t *testing.T, path, sidText, absent string) {
		t.Helper()
		err := ensureWindowsHostdStateDirectory(path, sidText)
		if err == nil || err.Error() != "hostd state directory configuration is invalid" {
			t.Fatalf("ensure(%q, %q) err = %v, want the invalid-config refusal", path, sidText, err)
		}
		if _, statErr := os.Stat(absent); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("ensure(%q, %q) left %q present (stat err %v)", path, sidText, absent, statErr)
		}
	}

	t.Run("bogus SID", func(t *testing.T) {
		temp := t.TempDir()
		path := filepath.Join(temp, "state")
		assertInvalid(t, path, "not-a-sid", path)
	})
	t.Run("empty SID", func(t *testing.T) {
		temp := t.TempDir()
		path := filepath.Join(temp, "state")
		assertInvalid(t, path, "", path)
	})
	t.Run("relative path", func(t *testing.T) {
		relative := "covr3win13-relative-state"
		_ = os.RemoveAll(relative)
		t.Cleanup(func() { _ = os.RemoveAll(relative) })
		assertInvalid(t, relative, sidValue, relative)
	})
	t.Run("non-clean path", func(t *testing.T) {
		temp := t.TempDir()
		raw := temp + string(filepath.Separator) + "sub" + string(filepath.Separator) + ".." + string(filepath.Separator) + "state"
		if filepath.Clean(raw) == raw {
			t.Fatalf("fixture path %q is already clean", raw)
		}
		assertInvalid(t, raw, sidValue, filepath.Join(temp, "state"))
	})
	t.Run("junction leaf", func(t *testing.T) {
		temp := t.TempDir()
		realDir := filepath.Join(temp, "real")
		if err := os.MkdirAll(realDir, 0o700); err != nil {
			t.Fatal(err)
		}
		leaf := filepath.Join(temp, "link")
		if out, err := exec.Command("cmd.exe", "/c", "mklink", "/J", leaf, realDir).CombinedOutput(); err != nil {
			t.Skipf("junction unavailable: %v (%s)", err, out)
		}
		t.Cleanup(func() { _ = os.Remove(leaf) })
		err := ensureWindowsHostdStateDirectory(leaf, sidValue)
		if err == nil || !strings.Contains(err.Error(), "hostd state directory is unsafe") {
			t.Fatalf("junction leaf: err = %v, want the unsafe-directory refusal", err)
		}
		if windowssecurity.ProtectedDACLMatches(realDir, wantDACL) {
			t.Fatalf("junction leaf: security was applied through the junction to %q", realDir)
		}
	})
	t.Run("valid self", func(t *testing.T) {
		temp := t.TempDir()
		path := filepath.Join(temp, "state")
		if err := ensureWindowsHostdStateDirectory(path, sidValue); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			t.Fatalf("state dir: info=%v err=%v", info, err)
		}
		attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
		if err != nil || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			t.Fatalf("state dir attributes=%#x err=%v, want a plain directory", attributes, err)
		}
		descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		owner, _, err := descriptor.Owner()
		if err != nil || owner == nil || !owner.Equals(sid) {
			t.Fatalf("state dir owner=%v err=%v, want %s", owner, err, sidValue)
		}
		control, _, err := descriptor.Control()
		if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
			t.Fatalf("state dir control=%#x err=%v, want a protected DACL", control, err)
		}
		if !windowssecurity.ProtectedDACLMatches(path, wantDACL) {
			t.Fatalf("state dir DACL does not match %q", wantDACL)
		}
	})
}

func TestCovR3Win13ReadWorkerControlToken(t *testing.T) {
	token := make([]byte, 32)
	for i := range token {
		token[i] = byte(i)
	}
	hexToken := hex.EncodeToString(token)

	t.Run("happy path leaves following lines unread", func(t *testing.T) {
		reader := strings.NewReader(hexToken + "\nactivate\nrest\n")
		got, err := readWorkerControlToken(reader)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, token) {
			t.Fatalf("token = %x, want %x", got, token)
		}
		remaining, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if string(remaining) != "activate\nrest\n" {
			t.Fatalf("remaining = %q, want the following control lines unread", remaining)
		}
	})
	t.Run("short input", func(t *testing.T) {
		got, err := readWorkerControlToken(strings.NewReader(hexToken[:40]))
		if got != nil || err == nil || !strings.Contains(err.Error(), "did not get its capability") {
			t.Fatalf("short input: token=%v err=%v, want the capability refusal", got, err)
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("short input: err=%v, want ErrUnexpectedEOF underneath", err)
		}
	})
	t.Run("byte 65 is not newline", func(t *testing.T) {
		got, err := readWorkerControlToken(strings.NewReader(hexToken + "Xactivate\n"))
		if got != nil || err == nil || !strings.Contains(err.Error(), "did not get its capability") {
			t.Fatalf("bad separator: token=%v err=%v, want the capability refusal", got, err)
		}
	})
	t.Run("non-hex token", func(t *testing.T) {
		got, err := readWorkerControlToken(strings.NewReader(strings.Repeat("z", 64) + "\n"))
		if got != nil || err == nil || !strings.Contains(err.Error(), "capability is invalid") {
			t.Fatalf("non-hex: token=%v err=%v, want the invalid-capability refusal", got, err)
		}
	})
}

func TestCovR3Win13WaitForWindowsHostdPipeRefusals(t *testing.T) {
	sidValue := covR3win13CurrentSID(t)
	token := bytes.Repeat([]byte{0x5a}, 32)
	pipe := `\\.\pipe\paperboat-covr3win13-nonexistent`

	t.Run("server exits before readiness", func(t *testing.T) {
		cause := errors.New("covr3win13 lifecycle server boom")
		done := make(chan error, 1)
		done <- cause
		// A pipe that accepts and never answers holds a dial for its whole 1 s probe (the flake's 5 s were such dials
		// on a loaded runner): an exited listener must be reported before any dial.
		silent := fmt.Sprintf(`\\.\pipe\paperboat-covr3win13-silent-%d`, os.Getpid())
		listener, err := winio.ListenPipe(silent, &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;SY)(A;;GA;;;" + sidValue + ")"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for {
				connection, err := listener.Accept()
				if err != nil {
					return
				}
				defer connection.Close()
			}
		}()
		started := time.Now()
		err = covR3win13CallBounded(t, func() error {
			return waitForWindowsHostdPipe(context.Background(), silent, sidValue, token, done)
		})
		if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
			t.Fatalf("an exited listener took %v to report: it was dialed first", elapsed)
		}
		if err == nil || !strings.Contains(err.Error(), "exited before readiness") {
			t.Fatalf("err = %v, want the exited-before-readiness refusal", err)
		}
		if !errors.Is(err, cause) {
			t.Fatalf("err = %v, want the server cause underneath", err)
		}
	})
	t.Run("context canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		done := make(chan error, 1)
		err := covR3win13CallBounded(t, func() error {
			return waitForWindowsHostdPipe(ctx, pipe, sidValue, token, done)
		})
		if err == nil || !strings.Contains(err.Error(), "readiness canceled") {
			t.Fatalf("err = %v, want the readiness-canceled refusal", err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled underneath", err)
		}
	})
}

func TestCovR3Win13StartWindowsRuntimeWorkerForReleaseRefusesInvalidParameters(t *testing.T) {
	validSID := "S-1-5-21-1-2-3-1001"
	if parsed, err := windows.StringToSid(validSID); err != nil || parsed == nil || parsed.String() != validSID {
		t.Fatalf("fixture SID %q is not canonical: %v", validSID, err)
	}
	executable := filepath.Join(t.TempDir(), "pb.exe")
	socket := `\\.\pipe\paperboat-covr3win13-nonexistent`
	token := bytes.Repeat([]byte{0x5a}, 32)

	assertRefused := func(t *testing.T, sidText, version string, apiMin, apiMax uint16) {
		t.Helper()
		worker, err := startWindowsRuntimeWorkerForRelease(context.Background(), executable, socket, token, sidText, "covr3win13-worker", version, apiMin, apiMax)
		if worker != nil {
			t.Fatalf("worker = %+v, want nil for refused parameters", worker)
		}
		if err == nil || !strings.Contains(err.Error(), "release parameters are invalid") {
			t.Fatalf("err = %v, want the release-parameters refusal", err)
		}
	}

	for _, tc := range []struct {
		name    string
		sid     string
		version string
		apiMin  uint16
		apiMax  uint16
	}{
		{name: "bogus SID", sid: "not-a-sid", version: "1.0.0", apiMin: 1, apiMax: 1},
		{name: "empty version", sid: validSID, version: "", apiMin: 1, apiMax: 1},
		{name: "apiMin zero", sid: validSID, version: "1.0.0", apiMin: 0, apiMax: 1},
		{name: "apiMin above apiMax", sid: validSID, version: "1.0.0", apiMin: 2, apiMax: 1},
		{name: "apiMax above limit", sid: validSID, version: "1.0.0", apiMin: 1, apiMax: 1025},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertRefused(t, tc.sid, tc.version, tc.apiMin, tc.apiMax)
		})
	}
	t.Run("non-canonical SID", func(t *testing.T) {
		candidate, ok := covR3win13NonCanonicalSID()
		if !ok {
			t.Skip("no parseable non-canonical SID spelling on this host")
		}
		assertRefused(t, candidate, "1.0.0", 1, 1)
	})
}

func TestCovR3Win13WindowsWorkerHandoverAnswers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	writeErr := errors.New("covr3win13 control write boom")

	t.Run("inactive worker", func(t *testing.T) {
		control := &covR3win13RecordingControl{}
		worker := &windowsRuntimeWorker{control: control, lines: bufio.NewReader(strings.NewReader("bound\n")), active: false}
		err := worker.handover(ctx, "bind\n", "bound\n")
		if err == nil || !strings.Contains(err.Error(), "not active") {
			t.Fatalf("inactive: err=%v, want the not-active refusal", err)
		}
		if control.text() != "" || control.writeCalls() != 0 {
			t.Fatalf("inactive: wrote %q in %d calls, want nothing", control.text(), control.writeCalls())
		}
	})
	t.Run("active worker without control", func(t *testing.T) {
		worker := &windowsRuntimeWorker{lines: bufio.NewReader(strings.NewReader("bound\n")), active: true}
		err := worker.handover(ctx, "bind\n", "bound\n")
		if err == nil || !strings.Contains(err.Error(), "not active") {
			t.Fatalf("no control: err=%v, want the not-active refusal", err)
		}
	})
	t.Run("wrong answer", func(t *testing.T) {
		control := &covR3win13RecordingControl{}
		worker := &windowsRuntimeWorker{control: control, lines: bufio.NewReader(strings.NewReader("denied\n")), active: true}
		err := worker.handover(ctx, "bind\n", "bound\n")
		if err == nil || err.Error() != "invalid Windows worker handover answer" {
			t.Fatalf("wrong answer: err=%v, want the invalid-answer refusal", err)
		}
		if control.text() != "bind\n" {
			t.Fatalf("wrong answer: wrote %q, want exactly the request line", control.text())
		}
	})
	t.Run("write failure", func(t *testing.T) {
		control := &covR3win13RecordingControl{writeErr: writeErr}
		worker := &windowsRuntimeWorker{control: control, lines: bufio.NewReader(strings.NewReader("bound\n")), active: true}
		err := worker.handover(ctx, "bind\n", "bound\n")
		if err == nil || !strings.Contains(err.Error(), "could not be written") {
			t.Fatalf("write failure: err=%v, want the could-not-be-written refusal", err)
		}
		if !errors.Is(err, writeErr) {
			t.Fatalf("write failure: err=%v, want the write cause underneath", err)
		}
		if control.writeCalls() != 1 {
			t.Fatalf("write failure: %d write calls, want 1 attempt", control.writeCalls())
		}
	})
	t.Run("read failure", func(t *testing.T) {
		control := &covR3win13RecordingControl{}
		worker := &windowsRuntimeWorker{control: control, lines: bufio.NewReader(strings.NewReader("")), active: true}
		err := worker.handover(ctx, "bind\n", "bound\n")
		if err == nil || !strings.Contains(err.Error(), "handover answer could not be read") {
			t.Fatalf("read failure: err=%v, want the could-not-be-read refusal", err)
		}
		if !errors.Is(err, io.EOF) {
			t.Fatalf("read failure: err=%v, want EOF underneath", err)
		}
		if control.text() != "bind\n" {
			t.Fatalf("read failure: wrote %q, want exactly the request line", control.text())
		}
	})
	t.Run("happy path consumes one answer line", func(t *testing.T) {
		control := &covR3win13RecordingControl{}
		worker := &windowsRuntimeWorker{control: control, lines: bufio.NewReader(strings.NewReader("bound\nnext\n")), active: true}
		if err := worker.handover(ctx, "bind\n", "bound\n"); err != nil {
			t.Fatal(err)
		}
		if control.text() != "bind\n" {
			t.Fatalf("happy path: wrote %q, want exactly the request line", control.text())
		}
		next, err := worker.lines.ReadString('\n')
		if err != nil || next != "next\n" {
			t.Fatalf("happy path: following line = %q err=%v, want only the answer consumed", next, err)
		}
	})
}

func TestCovR3Win13WindowsWorkerDrainWritesLineAndStops(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	writeErr := errors.New("covr3win13 drain write boom")

	t.Run("active worker", func(t *testing.T) {
		control := &covR3win13RecordingControl{}
		worker := &windowsRuntimeWorker{control: control, active: true}
		if err := worker.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		if control.text() != "drain\n" || control.writeCalls() != 1 {
			t.Fatalf("active drain: wrote %q in %d calls, want exactly drain\\n once", control.text(), control.writeCalls())
		}
	})
	t.Run("inactive worker", func(t *testing.T) {
		control := &covR3win13RecordingControl{}
		worker := &windowsRuntimeWorker{control: control, active: false}
		if err := worker.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		if control.text() != "" || control.writeCalls() != 0 {
			t.Fatalf("inactive drain: wrote %q in %d calls, want nothing", control.text(), control.writeCalls())
		}
	})
	t.Run("write failure is kept", func(t *testing.T) {
		control := &covR3win13RecordingControl{writeErr: writeErr}
		worker := &windowsRuntimeWorker{control: control, active: true}
		err := worker.Drain(ctx)
		if !errors.Is(err, writeErr) {
			t.Fatalf("drain write failure: err=%v, want the write cause kept", err)
		}
		if control.writeCalls() != 1 {
			t.Fatalf("drain write failure: %d write calls, want 1 attempt", control.writeCalls())
		}
	})
}
