//go:build linux || darwin

package hostruntimecmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// covR2SessionsLockedBuffer guards a shared stderr against the StartSessions
// wait goroutine and the test goroutine (run with -race).
type covR2SessionsLockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *covR2SessionsLockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *covR2SessionsLockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

var errCovR2SessionsAccount = errors.New("covR2Sessions: no such account")

func covR2SessionsAccount(dir string) func(statedir.Install) (childAccount, error) {
	return func(statedir.Install) (childAccount, error) {
		return childAccount{Name: "self", UID: uint32(os.Geteuid()), GID: uint32(os.Getegid()), Home: dir}, nil
	}
}

func covR2SessionsWriteScript(t *testing.T, dir, body string) string {
	t.Helper()
	script := filepath.Join(dir, "pb")
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return script
}

// covR2SessionsWaitReaped waits until the script's pid is gone, which for
// paperboatd's direct child means its Wait goroutine has reaped it.
func covR2SessionsWaitReaped(t *testing.T, pidPath string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	pid := 0
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(pidPath); err == nil {
			if fields := strings.Fields(string(data)); len(fields) == 1 {
				if value, err := strconv.Atoi(fields[0]); err == nil && value > 0 {
					pid = value
					break
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("the sessions script never wrote its pid")
	}
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the sessions child %d was never reaped", pid)
}

func covR2SessionsAssertArgs(t *testing.T, argsPath, want string) {
	t.Helper()
	data, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != want {
		t.Fatalf("child args = %q, want %q", got, want)
	}
}

func TestCovR2SessionsStartSessions(t *testing.T) {
	for _, c := range []struct {
		name    string
		code    int
		wantLog string
	}{
		{"exit 3 is silent", 3, ""},
		{"exit 7 is logged", 7, "paperboatd: the sessions child ended: exit status 7"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			pidPath := filepath.Join(dir, "pid")
			argsPath := filepath.Join(dir, "args")
			body := "#!/bin/sh\necho $$ > " + pidPath + "\nprintf '%s\\n' \"$@\" > " + argsPath + "\nexit " + strconv.Itoa(c.code) + "\n"
			script := covR2SessionsWriteScript(t, dir, body)
			stderr := &covR2SessionsLockedBuffer{}
			platform := &unixPlatform{executable: script, stdout: io.Discard, stderr: stderr, account: covR2SessionsAccount(dir)}
			if err := platform.StartSessions(context.Background(), statedir.Install{LoginUser: "self", Home: dir}); err != nil {
				t.Fatal(err)
			}
			covR2SessionsWaitReaped(t, pidPath)
			covR2SessionsAssertArgs(t, argsPath, "daemon\n__sessions\n")
			if c.wantLog == "" {
				// Give a wrongly-logging wait goroutine a bounded chance to appear.
				for range 5 {
					if got := stderr.String(); got != "" {
						t.Fatalf("exit 3 was logged: %q", got)
					}
					time.Sleep(20 * time.Millisecond)
				}
			} else {
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					if strings.Contains(stderr.String(), c.wantLog) {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				if got := stderr.String(); !strings.Contains(got, c.wantLog) {
					t.Fatalf("stderr = %q, want it to contain %q", got, c.wantLog)
				}
			}
		})
	}

	t.Run("account error starts nothing", func(t *testing.T) {
		dir := t.TempDir()
		argsPath := filepath.Join(dir, "args")
		body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsPath + "\nexit 0\n"
		script := covR2SessionsWriteScript(t, dir, body)
		platform := &unixPlatform{executable: script, stdout: io.Discard, stderr: io.Discard,
			account: func(statedir.Install) (childAccount, error) { return childAccount{}, errCovR2SessionsAccount }}
		err := platform.StartSessions(context.Background(), statedir.Install{LoginUser: "self", Home: dir})
		if !errors.Is(err, errCovR2SessionsAccount) {
			t.Fatalf("StartSessions error = %v, want the account error", err)
		}
		if _, err := os.Stat(argsPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the script ran despite the account error (stat err = %v)", err)
		}
	})

	t.Run("missing executable is an error", func(t *testing.T) {
		dir := t.TempDir()
		platform := &unixPlatform{executable: filepath.Join(dir, "no-such-pb"), stdout: io.Discard, stderr: io.Discard, account: covR2SessionsAccount(dir)}
		if err := platform.StartSessions(context.Background(), statedir.Install{LoginUser: "self", Home: dir}); err == nil {
			t.Fatal("StartSessions with a missing executable reported success")
		}
	})
}

func TestCovR2SessionsStopSessions(t *testing.T) {
	for _, c := range []struct {
		name string
		code int
	}{
		{"exit 0", 0},
		{"exit 7", 7},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			argsPath := filepath.Join(dir, "args")
			body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsPath + "\nexit " + strconv.Itoa(c.code) + "\n"
			script := covR2SessionsWriteScript(t, dir, body)
			platform := &unixPlatform{executable: script, stdout: io.Discard, stderr: io.Discard, account: covR2SessionsAccount(dir)}
			err := platform.StopSessions(context.Background(), statedir.Install{LoginUser: "self", Home: dir})
			covR2SessionsAssertArgs(t, argsPath, "daemon\n__sessions\n--stop\n")
			if c.code == 0 {
				if err != nil {
					t.Fatalf("StopSessions error = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("StopSessions with exit %d reported success", c.code)
			}
			var procExit interface{ ExitCode() int }
			if !errors.As(err, &procExit) || procExit.ExitCode() != c.code {
				t.Fatalf("StopSessions error = %v (%T), want exit status %d", err, err, c.code)
			}
		})
	}

	t.Run("account error runs nothing", func(t *testing.T) {
		dir := t.TempDir()
		argsPath := filepath.Join(dir, "args")
		body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsPath + "\nexit 0\n"
		script := covR2SessionsWriteScript(t, dir, body)
		platform := &unixPlatform{executable: script, stdout: io.Discard, stderr: io.Discard,
			account: func(statedir.Install) (childAccount, error) { return childAccount{}, errCovR2SessionsAccount }}
		err := platform.StopSessions(context.Background(), statedir.Install{LoginUser: "self", Home: dir})
		if !errors.Is(err, errCovR2SessionsAccount) {
			t.Fatalf("StopSessions error = %v, want the account error", err)
		}
		if _, err := os.Stat(argsPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the script ran despite the account error (stat err = %v)", err)
		}
	})
}

func TestCovR2SessionsLimitedBufferWrite(t *testing.T) {
	buf := &limitedBuffer{limit: 8}
	for _, chunk := range []string{"1234", "5678"} {
		n, err := buf.Write([]byte(chunk))
		if err != nil || n != len(chunk) {
			t.Fatalf("write %q = %d, %v; want %d, nil", chunk, n, err, len(chunk))
		}
		if buf.over {
			t.Fatalf("exactly at the limit after %q: over = true", string(buf.Bytes()))
		}
	}
	if got := string(buf.Bytes()); got != "12345678" {
		t.Fatalf("stored = %q, want %q", got, "12345678")
	}
	// One byte past the limit: lie success, discard, remember.
	n, err := buf.Write([]byte("9"))
	if err != nil || n != 1 {
		t.Fatalf("over-limit write = %d, %v; want 1, nil (the child must not be blocked)", n, err)
	}
	if !buf.over {
		t.Fatal("over-limit write did not set over")
	}
	if got := string(buf.Bytes()); got != "12345678" {
		t.Fatalf("over-limit write changed the stored output to %q", got)
	}
	// Further writes stay discarded.
	if n, err := buf.Write([]byte("ab")); err != nil || n != 2 {
		t.Fatalf("post-over write = %d, %v; want 2, nil", n, err)
	}
	if got := string(buf.Bytes()); got != "12345678" {
		t.Fatalf("post-over write changed the stored output to %q", got)
	}

	// A single oversized first write stores nothing at all.
	fresh := &limitedBuffer{limit: 8}
	n, err = fresh.Write([]byte("123456789"))
	if err != nil || n != 9 {
		t.Fatalf("oversized first write = %d, %v; want 9, nil", n, err)
	}
	if !fresh.over || len(fresh.Bytes()) != 0 {
		t.Fatalf("oversized first write: over=%v len=%d, want true, 0", fresh.over, len(fresh.Bytes()))
	}
}

func covR2SessionsStubNoSystemdFalse(t *testing.T) {
	t.Helper()
	old := NoSystemd
	t.Cleanup(func() { NoSystemd = old })
	NoSystemd = func() bool { return false }
}

func TestCovR2SessionsStarted(t *testing.T) {
	t.Run("container gets the enrollment credential", func(t *testing.T) {
		covR2SessionsStubNoSystemdFalse(t)
		t.Setenv("PAPERBOAT_ENROLLMENT_CREDENTIAL", " pbe_test_credential ")
		t.Setenv("PAPERBOAT_MACHINE_ID", " m_test ")
		platform := &unixPlatform{container: true, stderr: io.Discard, hostEnv: map[string]string{"sentinel": "x"}}
		data := platform.started(context.Background(), statedir.Install{})
		if platform.hostEnv != nil {
			t.Fatalf("hostEnv = %v, want it replaced by startContainerSSHD's nil", platform.hostEnv)
		}
		var got HostEnrollment
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("started returned %q: %v", data, err)
		}
		if got.Credential != "pbe_test_credential" || got.MachineID != "m_test" {
			t.Fatalf("enrollment = %+v", got)
		}
	})

	t.Run("non-container never gets the credential", func(t *testing.T) {
		covR2SessionsStubNoSystemdFalse(t)
		t.Setenv("PAPERBOAT_ENROLLMENT_CREDENTIAL", "pbe_test_credential")
		t.Setenv("PAPERBOAT_MACHINE_ID", "m_test")
		platform := &unixPlatform{container: false, stderr: io.Discard, hostEnv: map[string]string{"sentinel": "x"}}
		if data := platform.started(context.Background(), statedir.Install{}); data != nil {
			t.Fatalf("started on a non-container returned %q, want nil", data)
		}
		if platform.hostEnv != nil {
			t.Fatalf("hostEnv = %v, want it replaced by startContainerSSHD's nil", platform.hostEnv)
		}
	})

	t.Run("container without a credential returns nil", func(t *testing.T) {
		covR2SessionsStubNoSystemdFalse(t)
		t.Setenv("PAPERBOAT_ENROLLMENT_CREDENTIAL", "")
		t.Setenv("PAPERBOAT_MACHINE_ID", "m_test")
		platform := &unixPlatform{container: true, stderr: io.Discard}
		if data := platform.started(context.Background(), statedir.Install{}); data != nil {
			t.Fatalf("started without a credential returned %q, want nil", data)
		}
	})
}
