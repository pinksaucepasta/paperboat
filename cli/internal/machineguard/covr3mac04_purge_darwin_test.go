//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// covR3mac04PurgeRecorder records every external effect purgeDarwin attempts.
type covR3mac04PurgeRecorder struct {
	covR3mac04RunCalls     []string
	covR3mac04RestoreCalls int
}

func (covR3mac04Recorder *covR3mac04PurgeRecorder) covR3mac04Run(_ context.Context, covR3mac04Name string, covR3mac04Args ...string) ([]byte, error) {
	covR3mac04Recorder.covR3mac04RunCalls = append(covR3mac04Recorder.covR3mac04RunCalls, strings.Join(append([]string{covR3mac04Name}, covR3mac04Args...), " "))
	return nil, nil
}

func (covR3mac04Recorder *covR3mac04PurgeRecorder) covR3mac04Restore(context.Context) error {
	covR3mac04Recorder.covR3mac04RestoreCalls++
	return nil
}

func (covR3mac04Recorder *covR3mac04PurgeRecorder) covR3mac04Purge(covR3mac04Ctx context.Context, covR3mac04StateDir, covR3mac04SocketDir string) error {
	return purgeDarwin(covR3mac04Ctx, darwinPurge{
		Paths:        darwinPurgePaths{StateDir: covR3mac04StateDir, SocketDir: covR3mac04SocketDir, Anchor: "com.apple/000.paperboat-machineguard"},
		Run:          covR3mac04Recorder.covR3mac04Run,
		RestoreProxy: covR3mac04Recorder.covR3mac04Restore,
	})
}

func covR3mac04AssertPurgeRecorderSilent(t *testing.T, covR3mac04Recorder *covR3mac04PurgeRecorder) {
	t.Helper()
	if len(covR3mac04Recorder.covR3mac04RunCalls) != 0 || covR3mac04Recorder.covR3mac04RestoreCalls != 0 {
		t.Fatalf("purge attempted external effects before refusing: run calls=%v restore calls=%d", covR3mac04Recorder.covR3mac04RunCalls, covR3mac04Recorder.covR3mac04RestoreCalls)
	}
}

func covR3mac04PlantPurgeSocket(t *testing.T, covR3mac04Root string) (string, string) {
	t.Helper()
	covR3mac04SocketDir := filepath.Join(covR3mac04Root, "machineguard-control")
	if err := os.MkdirAll(covR3mac04SocketDir, 0o755); err != nil {
		t.Fatal(err)
	}
	covR3mac04Planted := filepath.Join(covR3mac04SocketDir, "socket-marker")
	if err := os.WriteFile(covR3mac04Planted, []byte("socket-keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return covR3mac04SocketDir, covR3mac04Planted
}

func covR3mac04AssertKept(t *testing.T, covR3mac04Path, covR3mac04Want string) {
	t.Helper()
	covR3mac04Data, err := os.ReadFile(covR3mac04Path)
	if err != nil {
		t.Fatalf("planted file %s was removed or changed: %v", covR3mac04Path, err)
	}
	if string(covR3mac04Data) != covR3mac04Want {
		t.Fatalf("planted file %s changed: got %q want %q", covR3mac04Path, covR3mac04Data, covR3mac04Want)
	}
}

// TestCovR3Mac04PurgeDarwinRefusesUnsafeStateDir covers the branches of
// purgeDarwin that return before lockGuardLifecycle, so they need no root.
func TestCovR3Mac04PurgeDarwinRefusesUnsafeStateDir(t *testing.T) {
	t.Run("nilContext", func(t *testing.T) {
		covR3mac04Root := t.TempDir()
		covR3mac04SocketDir, covR3mac04Planted := covR3mac04PlantPurgeSocket(t, covR3mac04Root)
		covR3mac04StateDir := filepath.Join(covR3mac04Root, "missing-state")
		covR3mac04Recorder := &covR3mac04PurgeRecorder{}
		//lint:ignore SA1012 This test verifies that a nil context is refused.
		covR3mac04Err := covR3mac04Recorder.covR3mac04Purge(nil, covR3mac04StateDir, covR3mac04SocketDir)
		if covR3mac04Err == nil || covR3mac04Err.Error() != "machine guard purge context is missing" {
			t.Fatalf("nil context error = %v, want missing-context refusal", covR3mac04Err)
		}
		covR3mac04AssertPurgeRecorderSilent(t, covR3mac04Recorder)
		covR3mac04AssertKept(t, covR3mac04Planted, "socket-keep\n")
		if _, err := os.Lstat(covR3mac04StateDir); !os.IsNotExist(err) {
			t.Fatalf("nil-context purge created state dir: %v", err)
		}
	})

	t.Run("canceledContext", func(t *testing.T) {
		covR3mac04Root := t.TempDir()
		covR3mac04SocketDir, covR3mac04Planted := covR3mac04PlantPurgeSocket(t, covR3mac04Root)
		covR3mac04StateDir := filepath.Join(covR3mac04Root, "missing-state")
		covR3mac04Recorder := &covR3mac04PurgeRecorder{}
		covR3mac04Ctx, covR3mac04Cancel := context.WithCancel(context.Background())
		covR3mac04Cancel()
		covR3mac04Err := covR3mac04Recorder.covR3mac04Purge(covR3mac04Ctx, covR3mac04StateDir, covR3mac04SocketDir)
		if !errors.Is(covR3mac04Err, context.Canceled) {
			t.Fatalf("canceled context error = %v, want context.Canceled", covR3mac04Err)
		}
		covR3mac04AssertPurgeRecorderSilent(t, covR3mac04Recorder)
		covR3mac04AssertKept(t, covR3mac04Planted, "socket-keep\n")
		if _, err := os.Lstat(covR3mac04StateDir); !os.IsNotExist(err) {
			t.Fatalf("canceled purge created state dir: %v", err)
		}
	})

	t.Run("regularFileStateDir", func(t *testing.T) {
		covR3mac04Root := t.TempDir()
		covR3mac04SocketDir, covR3mac04Planted := covR3mac04PlantPurgeSocket(t, covR3mac04Root)
		covR3mac04StateDir := filepath.Join(covR3mac04Root, "state-file")
		if err := os.WriteFile(covR3mac04StateDir, []byte("state-file-keep\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		covR3mac04Recorder := &covR3mac04PurgeRecorder{}
		covR3mac04Err := covR3mac04Recorder.covR3mac04Purge(context.Background(), covR3mac04StateDir, covR3mac04SocketDir)
		if covR3mac04Err == nil || covR3mac04Err.Error() != "machine guard state directory is unsafe; preserved" {
			t.Fatalf("regular-file state error = %v, want unsafe refusal", covR3mac04Err)
		}
		covR3mac04AssertPurgeRecorderSilent(t, covR3mac04Recorder)
		covR3mac04AssertKept(t, covR3mac04StateDir, "state-file-keep\n")
		covR3mac04AssertKept(t, covR3mac04Planted, "socket-keep\n")
	})

	t.Run("symlinkStateDir", func(t *testing.T) {
		covR3mac04Root := t.TempDir()
		covR3mac04SocketDir, covR3mac04Planted := covR3mac04PlantPurgeSocket(t, covR3mac04Root)
		covR3mac04TargetDir := filepath.Join(covR3mac04Root, "real-state")
		if err := os.MkdirAll(covR3mac04TargetDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(covR3mac04TargetDir, 0o700); err != nil {
			t.Fatal(err)
		}
		covR3mac04TargetFile := filepath.Join(covR3mac04TargetDir, "keep")
		if err := os.WriteFile(covR3mac04TargetFile, []byte("target-keep\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		covR3mac04StateDir := filepath.Join(covR3mac04Root, "state-link")
		if err := os.Symlink(covR3mac04TargetDir, covR3mac04StateDir); err != nil {
			t.Fatal(err)
		}
		covR3mac04Recorder := &covR3mac04PurgeRecorder{}
		covR3mac04Err := covR3mac04Recorder.covR3mac04Purge(context.Background(), covR3mac04StateDir, covR3mac04SocketDir)
		if covR3mac04Err == nil || covR3mac04Err.Error() != "machine guard state directory is unsafe; preserved" {
			t.Fatalf("symlink state error = %v, want unsafe refusal", covR3mac04Err)
		}
		covR3mac04AssertPurgeRecorderSilent(t, covR3mac04Recorder)
		covR3mac04AssertKept(t, covR3mac04TargetFile, "target-keep\n")
		covR3mac04AssertKept(t, covR3mac04Planted, "socket-keep\n")
		if covR3mac04Info, err := os.Lstat(covR3mac04StateDir); err != nil || covR3mac04Info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink state dir was replaced or removed: info=%v err=%v", covR3mac04Info, err)
		}
	})

	t.Run("mode0755StateDir", func(t *testing.T) {
		covR3mac04Root := t.TempDir()
		covR3mac04SocketDir, covR3mac04Planted := covR3mac04PlantPurgeSocket(t, covR3mac04Root)
		covR3mac04StateDir := filepath.Join(covR3mac04Root, "state-0755")
		if err := os.MkdirAll(covR3mac04StateDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(covR3mac04StateDir, 0o755); err != nil {
			t.Fatal(err)
		}
		covR3mac04StateFile := filepath.Join(covR3mac04StateDir, "keep")
		if err := os.WriteFile(covR3mac04StateFile, []byte("mode-keep\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		covR3mac04Recorder := &covR3mac04PurgeRecorder{}
		covR3mac04Err := covR3mac04Recorder.covR3mac04Purge(context.Background(), covR3mac04StateDir, covR3mac04SocketDir)
		if covR3mac04Err == nil || covR3mac04Err.Error() != "machine guard state directory is unsafe; preserved" {
			t.Fatalf("0755 state error = %v, want unsafe refusal", covR3mac04Err)
		}
		covR3mac04AssertPurgeRecorderSilent(t, covR3mac04Recorder)
		covR3mac04AssertKept(t, covR3mac04StateFile, "mode-keep\n")
		covR3mac04AssertKept(t, covR3mac04Planted, "socket-keep\n")
	})
}
