package config

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// A changed copy is flushed at once; changes that follow within the interval share one flush at its end, and a file nobody
// changes is not flushed again.
func TestPeerCopiesAreFlushedOncePerIntervalAndOnlyWhenChanged(t *testing.T) {
	const every = 400 * time.Millisecond
	var flushes atomic.Int32
	flusher := &copyFlusher{every: every, next: map[string]time.Time{}, waiting: map[string]bool{}, flush: func(string) error {
		flushes.Add(1)
		return nil
	}}
	wait := func(want int32) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); flushes.Load() != want; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d flushes, want %d", flushes.Load(), want)
			}
		}
	}
	flusher.schedule("copy")
	wait(1)
	first := time.Now()
	for range 20 {
		flusher.schedule("copy")
	}
	wait(2)
	if waited := time.Since(first); waited < every/2 {
		t.Fatalf("flushed again after %v", waited)
	}
	time.Sleep(2 * every)
	wait(2)
}

func TestAnUnchangedTrustIsNotWrittenAgain(t *testing.T) {
	store := ProfileStore{Path: t.TempDir()}
	path, err := store.peerLocalTrustPath("https://api.example.test", "account_1", "endpoint_1")
	if err != nil {
		t.Fatal(err)
	}
	save := func(content string) os.FileInfo {
		t.Helper()
		if err := store.SavePeerLocalTrust("https://api.example.test", "account_1", "endpoint_1", []byte(content)); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if data, _ := os.ReadFile(path); err != nil || string(data) != content {
			t.Fatalf("%s holds %q, %v", filepath.Base(path), data, err)
		}
		return info
	}
	first := save("one")
	if !os.SameFile(first, save("one")) {
		t.Fatal("the same trust was written again")
	}
	if os.SameFile(first, save("two")) {
		t.Fatal("a changed trust was not replaced")
	}
	save("longer than before")
	save("short")
}
