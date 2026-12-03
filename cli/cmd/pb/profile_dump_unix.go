//go:build unix

package main

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	profileDumpGap  = 10 * time.Second // SIGUSR1 sent sooner than this after a dump is ignored
	profileDumpKeep = 20               // newest files kept in the directory
)

// startProfileDumps is the memory-growth diagnostic: with PAPERBOAT_PROFILE_DIR=<existing directory> set in a service's
// environment, SIGUSR1 makes this process run a GC and write <dir>/<pid>-<role>-<unix-seconds>.heap (inuse) and
// .goroutines. `go tool pprof -base a.heap b.heap` diffs two dumps. Profiles hold paths, so the directory must exist and
// be private (no group or other access) or nothing is installed. It returns the stop function, nil when not installed.
func startProfileDumps() func() {
	directory := os.Getenv("PAPERBOAT_PROFILE_DIR")
	if info, err := os.Stat(directory); directory == "" || err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR1)
	done := make(chan struct{})
	dumper := &profileDumper{directory: directory, role: profileRole(), now: time.Now}
	go func() {
		for {
			select {
			case <-signals:
				dumper.dump()
			case <-done:
				return
			}
		}
	}()
	return func() { signal.Stop(signals); close(done) }
}

type profileDumper struct {
	directory, role string
	now             func() time.Time
	last            time.Time
}

// dump writes both profiles, then prunes; a failure is reported on stderr (the service journal) and never stops the process.
func (d *profileDumper) dump() {
	now := d.now()
	if !d.last.IsZero() && now.Sub(d.last) < profileDumpGap {
		return
	}
	d.last = now
	runtime.GC() // the heap profile then shows live objects only
	base := filepath.Join(d.directory, fmt.Sprintf("%d-%s-%d", os.Getpid(), d.role, now.Unix()))
	for suffix, name := range map[string]string{".heap": "heap", ".goroutines": "goroutine"} {
		if err := writeProfile(base+suffix, name); err != nil {
			fmt.Fprintf(os.Stderr, "pb: profile dump %s failed: %v\n", base+suffix, err)
			return
		}
	}
	fmt.Fprintf(os.Stderr, "pb: profile dump %s goroutines=%d\n", base, runtime.NumGoroutine())
	pruneProfiles(d.directory, profileDumpKeep)
}

// writeProfile writes to a temp file in the directory and renames it into place, so a reader never sees a partial or
// empty <name>.heap / .goroutines. The temp name matches neither suffix, so pruning ignores it. CreateTemp is mode 0600.
func writeProfile(path, name string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".dump-*.tmp")
	if err != nil {
		return err
	}
	err = pprof.Lookup(name).WriteTo(file, 0)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		_ = os.Remove(file.Name())
	}
	return err
}

// pruneProfiles removes the oldest .heap and .goroutines files beyond keep.
func pruneProfiles(directory string, keep int) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return
	}
	type dumped struct {
		path string
		at   time.Time
	}
	var files []dumped
	for _, entry := range entries {
		info, err := entry.Info()
		if err == nil && info.Mode().IsRegular() && (strings.HasSuffix(entry.Name(), ".heap") || strings.HasSuffix(entry.Name(), ".goroutines")) {
			files = append(files, dumped{filepath.Join(directory, entry.Name()), info.ModTime()})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].at.After(files[j].at) })
	for i := keep; i < len(files); i++ {
		_ = os.Remove(files[i].path)
	}
}
