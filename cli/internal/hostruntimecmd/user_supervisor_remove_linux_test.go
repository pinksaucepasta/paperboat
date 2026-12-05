package hostruntimecmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// golden G-07 userbox (non-root, no systemd): `pb uninstall` reported success while the detached user supervisor and
// the hostd, worker and session owner under it kept running and kept the user's state. Removing the supervisor ends
// its whole process group and removes its directory.
func TestRemoveUserSupervisorEndsItsProcessGroup(t *testing.T) {
	home := t.TempDir()
	environ := func(key string) string {
		if key == "HOME" {
			return home
		}
		return ""
	}
	path, err := userSupervisorPath(environ)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	childFile := filepath.Join(home, "child.pid")
	// The supervisor stands in for `pb daemon --foreground`: a child in its process group (hostd); the shell itself stays
	// the leader (no exec: the controller tracks the pid by its executable).
	script := "sleep 300 & echo $! > " + childFile + "; wait"
	// The definition must name a regular file: /bin/sh is a symlink on Debian/Ubuntu (dash).
	shell, err := filepath.EvalSymlinks("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[Service]\nExecStart=\""+shell+"\" \"-c\" \""+script+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (service.DetachedController{Definition: path}).Start(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	var child int
	for deadline := time.Now().Add(5 * time.Second); child == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if value, err := os.ReadFile(childFile); err == nil {
			child, _ = strconv.Atoi(strings.TrimSpace(string(value)))
		}
	}
	if child == 0 {
		t.Fatal("the supervisor's child did not start")
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })

	started := time.Now()
	if err := removeUserSupervisor(context.Background(), environ); err != nil {
		t.Fatal(err)
	}
	// A leader-only SIGTERM waited out the 30 s stop limit while the shell deferred it in `wait`.
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("removing the supervisor took %s, want under 5s", took)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if errors.Is(syscall.Kill(child, 0), syscall.ESRCH) {
			break
		}
		var status syscall.WaitStatus
		_, _ = syscall.Wait4(child, &status, syscall.WNOHANG, nil) // not our child; harmless
	}
	if err := syscall.Kill(child, 0); !errors.Is(err, syscall.ESRCH) {
		if state, readErr := os.ReadFile("/proc/" + strconv.Itoa(child) + "/stat"); readErr != nil || !strings.Contains(string(state), ") Z ") {
			t.Fatalf("the supervisor's child (hostd's stand-in) survived its removal: %v", err)
		}
	}
	if _, err := os.Lstat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the supervisor's directory stayed: %v", err)
	}
	if err := removeUserSupervisor(context.Background(), environ); err != nil {
		t.Fatalf("second removal: %v", err)
	}
}
