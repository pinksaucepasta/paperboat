//go:build linux

package hostruntimecmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// sshdBuffer is a mutex-guarded stderr sink: the supervised child's copy goroutine and the supervisor's own
// "sshd exited" line write it concurrently.
type sshdBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *sshdBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *sshdBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestSshdSuperviseForegroundSSHD(t *testing.T) {
	sshdUseDelay := func(t *testing.T, delay time.Duration) {
		t.Helper()
		previous := foregroundSSHDRestartDelay
		t.Cleanup(func() { foregroundSSHDRestartDelay = previous })
		foregroundSSHDRestartDelay = delay
	}
	sshdScript := func(t *testing.T, dir string) string {
		t.Helper()
		script := filepath.Join(dir, "fake-sshd")
		body := "#!/bin/sh\ndate +%s%N >> \"$1\"\nexit 3\n"
		if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		return script
	}
	sshdStamps := func(marker string) []int64 {
		data, err := os.ReadFile(marker)
		if err != nil {
			return nil
		}
		var stamps []int64
		for _, field := range strings.Fields(string(data)) {
			if stamp, err := strconv.ParseInt(field, 10, 64); err == nil {
				stamps = append(stamps, stamp)
			}
		}
		return stamps
	}
	sshdLaunch := func(ctx context.Context, script, marker string, stderr *sshdBuffer) chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			superviseForegroundSSHD(ctx, []string{script, marker}, stderr)
		}()
		return done
	}

	t.Run("pre-cancelled context runs nothing", func(t *testing.T) {
		sshdUseDelay(t, 10*time.Millisecond)
		dir := t.TempDir()
		marker := filepath.Join(dir, "runs")
		script := sshdScript(t, dir)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		stderr := &sshdBuffer{}
		done := sshdLaunch(ctx, script, marker, stderr)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("superviseForegroundSSHD did not return on a pre-cancelled context")
		}
		if stamps := sshdStamps(marker); len(stamps) != 0 {
			t.Fatalf("runs = %d; want 0 on a pre-cancelled context", len(stamps))
		}
		if got := stderr.String(); got != "" {
			t.Fatalf("stderr = %q; want empty", got)
		}
	})

	t.Run("restarts after the delay and stops on cancel", func(t *testing.T) {
		sshdUseDelay(t, 100*time.Millisecond)
		dir := t.TempDir()
		marker := filepath.Join(dir, "runs")
		script := sshdScript(t, dir)
		ctx, cancel := context.WithCancel(context.Background())
		stderr := &sshdBuffer{}
		done := sshdLaunch(ctx, script, marker, stderr)
		defer func() {
			cancel()
			<-done
		}()
		waitFor(t, "two sshd runs", func() bool { return len(sshdStamps(marker)) >= 2 })
		stamps := sshdStamps(marker)
		if gap := time.Duration(stamps[1] - stamps[0]); gap < 90*time.Millisecond {
			t.Fatalf("restart gap = %s; want at least ~100ms restart delay (stamps %v)", gap, stamps[:2])
		}
		waitFor(t, "sshd exited log", func() bool {
			log := stderr.String()
			return strings.Contains(log, "sshd exited (exit status 3)") &&
				strings.Contains(log, "starting it again in 100ms")
		})
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("superviseForegroundSSHD did not stop on cancel")
		}
		if stamps := sshdStamps(marker); len(stamps) < 2 {
			t.Fatalf("runs = %d; want at least 2", len(stamps))
		}
	})

	t.Run("cancel during the restart delay returns promptly without another run", func(t *testing.T) {
		sshdUseDelay(t, 2*time.Second)
		dir := t.TempDir()
		marker := filepath.Join(dir, "runs")
		script := sshdScript(t, dir)
		ctx, cancel := context.WithCancel(context.Background())
		stderr := &sshdBuffer{}
		done := sshdLaunch(ctx, script, marker, stderr)
		defer func() {
			cancel()
			<-done
		}()
		waitFor(t, "first sshd exit", func() bool { return strings.Contains(stderr.String(), "sshd exited") })
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("superviseForegroundSSHD waited out the 2s restart delay instead of returning on cancel")
		}
		if stamps := sshdStamps(marker); len(stamps) != 1 {
			t.Fatalf("runs = %d; want 1 (no restart after cancel during the delay)", len(stamps))
		}
	})
}
