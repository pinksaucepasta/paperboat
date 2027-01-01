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

// purgeRecorder records every external effect purgeDarwin attempts.
type purgeRecorder struct {
	runCalls     []string
	restoreCalls int
}

func (testRecorder *purgeRecorder) testRun(_ context.Context, testName string, testArgs ...string) ([]byte, error) {
	testRecorder.runCalls = append(testRecorder.runCalls, strings.Join(append([]string{testName}, testArgs...), " "))
	return nil, nil
}

func (testRecorder *purgeRecorder) testRestore(context.Context) error {
	testRecorder.restoreCalls++
	return nil
}

func (testRecorder *purgeRecorder) testPurge(fixtureCtx context.Context, stubStateDir, socketDir string) error {
	return purgeDarwin(fixtureCtx, darwinPurge{
		Paths:        darwinPurgePaths{StateDir: stubStateDir, SocketDir: socketDir, Anchor: "com.apple/000.paperboat-machineguard"},
		Run:          testRecorder.testRun,
		RestoreProxy: testRecorder.testRestore,
	})
}

func assertPurgeRecorderSilent(t *testing.T, testRecorder *purgeRecorder) {
	t.Helper()
	if len(testRecorder.runCalls) != 0 || testRecorder.restoreCalls != 0 {
		t.Fatalf("purge attempted external effects before refusing: run calls=%v restore calls=%d", testRecorder.runCalls, testRecorder.restoreCalls)
	}
}

func plantPurgeSocket(t *testing.T, testRoot string) (string, string) {
	t.Helper()
	socketDir := filepath.Join(testRoot, "machineguard-control")
	if err := os.MkdirAll(socketDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testPlanted := filepath.Join(socketDir, "socket-marker")
	if err := os.WriteFile(testPlanted, []byte("socket-keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return socketDir, testPlanted
}

func assertKept(t *testing.T, testPath, fixtureWant string) {
	t.Helper()
	fixtureData, err := os.ReadFile(testPath)
	if err != nil {
		t.Fatalf("planted file %s was removed or changed: %v", testPath, err)
	}
	if string(fixtureData) != fixtureWant {
		t.Fatalf("planted file %s changed: got %q want %q", testPath, fixtureData, fixtureWant)
	}
}

// TestPurgeDarwinRefusesUnsafeStateDir covers the branches of
// purgeDarwin that return before lockGuardLifecycle, so they need no root.
func TestPurgeDarwinRefusesUnsafeStateDir(t *testing.T) {
	t.Run("nilContext", func(t *testing.T) {
		testRoot := t.TempDir()
		socketDir, testPlanted := plantPurgeSocket(t, testRoot)
		stubStateDir := filepath.Join(testRoot, "missing-state")
		testRecorder := &purgeRecorder{}
		//lint:ignore SA1012 This test verifies that a nil context is refused.
		fixtureErr := testRecorder.testPurge(nil, stubStateDir, socketDir)
		if fixtureErr == nil || fixtureErr.Error() != "machine guard purge context is missing" {
			t.Fatalf("nil context error = %v, want missing-context refusal", fixtureErr)
		}
		assertPurgeRecorderSilent(t, testRecorder)
		assertKept(t, testPlanted, "socket-keep\n")
		if _, err := os.Lstat(stubStateDir); !os.IsNotExist(err) {
			t.Fatalf("nil-context purge created state dir: %v", err)
		}
	})

	t.Run("canceledContext", func(t *testing.T) {
		testRoot := t.TempDir()
		socketDir, testPlanted := plantPurgeSocket(t, testRoot)
		stubStateDir := filepath.Join(testRoot, "missing-state")
		testRecorder := &purgeRecorder{}
		fixtureCtx, fixtureCancel := context.WithCancel(context.Background())
		fixtureCancel()
		fixtureErr := testRecorder.testPurge(fixtureCtx, stubStateDir, socketDir)
		if !errors.Is(fixtureErr, context.Canceled) {
			t.Fatalf("canceled context error = %v, want context.Canceled", fixtureErr)
		}
		assertPurgeRecorderSilent(t, testRecorder)
		assertKept(t, testPlanted, "socket-keep\n")
		if _, err := os.Lstat(stubStateDir); !os.IsNotExist(err) {
			t.Fatalf("canceled purge created state dir: %v", err)
		}
	})

	t.Run("regularFileStateDir", func(t *testing.T) {
		testRoot := t.TempDir()
		socketDir, testPlanted := plantPurgeSocket(t, testRoot)
		stubStateDir := filepath.Join(testRoot, "state-file")
		if err := os.WriteFile(stubStateDir, []byte("state-file-keep\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		testRecorder := &purgeRecorder{}
		fixtureErr := testRecorder.testPurge(context.Background(), stubStateDir, socketDir)
		if fixtureErr == nil || fixtureErr.Error() != "machine guard state directory is unsafe; preserved" {
			t.Fatalf("regular-file state error = %v, want unsafe refusal", fixtureErr)
		}
		assertPurgeRecorderSilent(t, testRecorder)
		assertKept(t, stubStateDir, "state-file-keep\n")
		assertKept(t, testPlanted, "socket-keep\n")
	})

	t.Run("symlinkStateDir", func(t *testing.T) {
		testRoot := t.TempDir()
		socketDir, testPlanted := plantPurgeSocket(t, testRoot)
		targetDir := filepath.Join(testRoot, "real-state")
		if err := os.MkdirAll(targetDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(targetDir, 0o700); err != nil {
			t.Fatal(err)
		}
		targetFile := filepath.Join(targetDir, "keep")
		if err := os.WriteFile(targetFile, []byte("target-keep\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		stubStateDir := filepath.Join(testRoot, "state-link")
		if err := os.Symlink(targetDir, stubStateDir); err != nil {
			t.Fatal(err)
		}
		testRecorder := &purgeRecorder{}
		fixtureErr := testRecorder.testPurge(context.Background(), stubStateDir, socketDir)
		if fixtureErr == nil || fixtureErr.Error() != "machine guard state directory is unsafe; preserved" {
			t.Fatalf("symlink state error = %v, want unsafe refusal", fixtureErr)
		}
		assertPurgeRecorderSilent(t, testRecorder)
		assertKept(t, targetFile, "target-keep\n")
		assertKept(t, testPlanted, "socket-keep\n")
		if fixtureInfo, err := os.Lstat(stubStateDir); err != nil || fixtureInfo.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink state dir was replaced or removed: info=%v err=%v", fixtureInfo, err)
		}
	})

	t.Run("mode0755StateDir", func(t *testing.T) {
		testRoot := t.TempDir()
		socketDir, testPlanted := plantPurgeSocket(t, testRoot)
		stubStateDir := filepath.Join(testRoot, "state-0755")
		if err := os.MkdirAll(stubStateDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(stubStateDir, 0o755); err != nil {
			t.Fatal(err)
		}
		testStateFile := filepath.Join(stubStateDir, "keep")
		if err := os.WriteFile(testStateFile, []byte("mode-keep\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		testRecorder := &purgeRecorder{}
		fixtureErr := testRecorder.testPurge(context.Background(), stubStateDir, socketDir)
		if fixtureErr == nil || fixtureErr.Error() != "machine guard state directory is unsafe; preserved" {
			t.Fatalf("0755 state error = %v, want unsafe refusal", fixtureErr)
		}
		assertPurgeRecorderSilent(t, testRecorder)
		assertKept(t, testStateFile, "mode-keep\n")
		assertKept(t, testPlanted, "socket-keep\n")
	})
}
