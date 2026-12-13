//go:build unix

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProfileDumpsNotInstalledWithoutAPrivateDirectory(t *testing.T) {
	open := t.TempDir()
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"unset": "", "missing": filepath.Join(t.TempDir(), "absent"), "world-readable": open} {
		t.Setenv("PAPERBOAT_PROFILE_DIR", value)
		if stop := startProfileDumps(); stop != nil {
			stop()
			t.Fatalf("%s: a handler was installed", name)
		}
	}
}

func TestProfileDumpsWriteBothFilesOnSIGUSR1(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil { // TempDir's numbered subdirectory follows the umask
		t.Fatal(err)
	}
	t.Setenv("PAPERBOAT_PROFILE_DIR", directory)
	stop := startProfileDumps()
	if stop == nil {
		t.Fatal("no handler was installed")
	}
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	// One shot is not enough on a loaded runner: a dump is a GC plus two profile
	// writes, and a dump whose first write fails writes neither file. Signal again
	// once the dumper's rate-limit gap has passed, until one dump's pair (same base
	// name) is complete.
	deadline := time.Now().Add(45 * time.Second)
	lastSignal := time.Now()
	for {
		heap, _ := filepath.Glob(filepath.Join(directory, "*.heap"))
		goroutines, _ := filepath.Glob(filepath.Join(directory, "*.goroutines"))
		bases := make(map[string]bool, len(goroutines))
		for _, path := range goroutines {
			bases[strings.TrimSuffix(path, ".goroutines")] = true
		}
		for _, heapPath := range heap {
			base := strings.TrimSuffix(heapPath, ".heap")
			if !bases[base] {
				continue
			}
			for _, path := range []string{heapPath, base + ".goroutines"} {
				info, err := os.Stat(path)
				if err != nil || info.Size() == 0 || info.Mode().Perm() != 0o600 {
					t.Fatalf("%s: %v size/mode wrong: %v", path, err, info)
				}
			}
			return
		}
		now := time.Now()
		if now.After(deadline) {
			t.Fatalf("no complete dump after 45 s: heap %v goroutines %v", heap, goroutines)
		}
		if now.Sub(lastSignal) >= profileDumpGap+time.Second {
			if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
				t.Fatal(err)
			}
			lastSignal = now
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A dump file that exists under its final name is complete: a reader polling during dump() never sees it empty.
func TestProfileDumpFilesAreNeverVisibleEmpty(t *testing.T) {
	directory := t.TempDir()
	now := time.Unix(1_000_000, 0)
	dumper := &profileDumper{directory: directory, role: "test", now: func() time.Time { return now }}
	for round := 0; round < 20; round++ {
		now = now.Add(2 * profileDumpGap)
		finished := make(chan struct{})
		go func() { dumper.dump(); close(finished) }()
		for running := true; running; {
			select {
			case <-finished:
				running = false
			default:
			}
			files, _ := filepath.Glob(filepath.Join(directory, "*.*"))
			for _, path := range files {
				if info, err := os.Stat(path); err == nil && info.Size() == 0 && (strings.HasSuffix(path, ".heap") || strings.HasSuffix(path, ".goroutines")) {
					t.Fatalf("round %d: %s visible while empty", round, path)
				}
			}
		}
	}
}

func TestProfileDumperLimitsRateAndKeepsNewestFiles(t *testing.T) {
	directory := t.TempDir()
	now := time.Unix(1_000_000, 0)
	dumper := &profileDumper{directory: directory, role: "test", now: func() time.Time { return now }}
	dumper.dump()
	now = now.Add(profileDumpGap - time.Second)
	dumper.dump() // too soon: ignored
	if files, _ := filepath.Glob(filepath.Join(directory, "*.heap")); len(files) != 1 {
		t.Fatalf("dumps within the gap: %v", files)
	}
	for i := 0; i < 15; i++ { // 15 older pairs plus the dump above: 32 files, 20 kept
		for _, suffix := range []string{".heap", ".goroutines"} {
			path := filepath.Join(directory, fmt.Sprintf("old-%d%s", i, suffix))
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, time.Unix(int64(i+1), 0), time.Unix(int64(i+1), 0)); err != nil {
				t.Fatal(err)
			}
		}
	}
	now = now.Add(2 * profileDumpGap)
	dumper.dump()
	all, _ := filepath.Glob(filepath.Join(directory, "*.*"))
	if len(all) != profileDumpKeep {
		t.Fatalf("%d files kept, want %d: %v", len(all), profileDumpKeep, all)
	}
	if _, err := os.Stat(filepath.Join(directory, "old-0.heap")); err == nil {
		t.Fatal("the oldest file was kept")
	}
}
