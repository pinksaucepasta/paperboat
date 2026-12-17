//go:build linux || darwin

package hostinstall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Restored from main 15fc66e584 (task39_native_unix_test.go:510
// TestTask39CustomNativeInstalledLifecycle): a failed candidate changes neither installed bytes nor the
// protected declaration, and the original installation recovers. Main's gate needed a real enrolled custom
// installation (PAPERBOAT_TASK39_NATIVE_UID, root, a pb39 account); the one-service installer runs the same
// transaction against a fake service manager here with the REAL supplied-executable verification
// (suppliedExecutableProblem + length/SHA-256, supplied_executable_unix.go:53-88) and the real install undo
// (paperboatd_unix.go:287-302, 522-556). Guards: supplied_executable_unix.go:81 (approved-bytes check),
// paperboatd_unix.go:287-302 (undo on failure), paperboatd_unix.go:539-545 (previous file restored).
func TestTask39CustomNativeInstalledLifecycle(t *testing.T) {
	h, _ := testHost(t, runtime.GOOS)
	h.copyExecutable = copySuppliedExecutable
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		uid, gid = 1000, 1000 // the record never gives the login user root's id: the next install refuses such a record
	}
	account := LoginUser{Name: "alice", UID: uid, GID: gid, Home: "/home/alice"}

	// A custom installation: the bytes and the approved source the caller verified for them.
	goodPath, goodBytes, goodSource := suppliedCopy(t)
	goodSource.Version = "1"
	if err := h.install(t.Context(), ServiceRequest{Executable: goodPath, ControlURL: "https://pprbt.example", Source: goodSource}, account, nil); err != nil {
		t.Fatalf("custom install: %v", err)
	}
	binaryBefore, err := os.ReadFile(h.binary)
	if err != nil {
		t.Fatal(err)
	}
	recordBefore, err := os.ReadFile(statedir.InstallFile())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(binaryBefore, goodBytes) {
		t.Fatal("fixture: installed bytes are not the supplied bytes")
	}
	preserved := func(what string) {
		t.Helper()
		body, readErr := os.ReadFile(h.binary)
		if readErr != nil || !bytes.Equal(body, binaryBefore) {
			t.Errorf("%s: installed bytes changed: err=%v", what, readErr)
		}
		record, readErr := os.ReadFile(statedir.InstallFile())
		if readErr != nil || !bytes.Equal(record, recordBefore) {
			t.Errorf("%s: protected installation declaration changed: err=%v", what, readErr)
		}
	}

	candidate := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// A candidate whose bytes differ from the approved source is refused before anything is written.
	corrupt := append([]byte(nil), goodBytes...)
	corrupt[len(corrupt)-1] ^= 0xff
	corruptSource := goodSource
	corruptSource.Version = "2" // the approved source still names the original bytes
	if err := h.install(t.Context(), ServiceRequest{Executable: candidate("pb-corrupt", corrupt), ControlURL: "https://pprbt.example", Source: corruptSource}, account, nil); err == nil {
		t.Error("a candidate whose bytes differ from the approved source was accepted")
	}
	preserved("corrupt candidate")

	// A candidate the approved source does match, whose service never becomes ready, is undone: previous
	// bytes and declaration restored, previous service started again and waited for.
	activating := append([]byte(nil), goodBytes...)
	activating[len(activating)-1] ^= 0x01
	sum := sha256.Sum256(activating)
	failedSource := goodSource
	failedSource.Version, failedSource.SHA256 = "3", hex.EncodeToString(sum[:])
	readyOK := true
	h.ready = func(context.Context) error {
		if readyOK {
			return nil
		}
		return errors.New("host child not ready")
	}
	restarts := 0
	run := h.run
	h.run = func(ctx context.Context, name string, args ...string) error {
		joined := strings.Join(args, " ")
		if joined == "restart paperboatd.service" || (name == "/bin/launchctl" && len(args) > 0 && args[0] == "bootstrap") {
			restarts++
			if restarts == 2 {
				readyOK = true // the undo starts the previous service, which then answers
			}
		}
		return run(ctx, name, args...)
	}
	readyOK = false
	if err := h.install(t.Context(), ServiceRequest{Executable: candidate("pb-failed-activation", activating), ControlURL: "https://pprbt.example", Source: failedSource}, account, nil); err == nil {
		t.Error("a candidate whose service never became ready was accepted")
	}
	preserved("failed activation")
	if !readyOK {
		t.Error("the previous service was not started again after the failed candidate")
	}
}
