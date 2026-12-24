package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// A crash can come at any moment after the first change. Whatever pbh starts then, the update ends with the new version serving or
// with every file of the previous one back, and until then this machine says that it runs the previous version.
func TestAnUpdateThatStoppedHalfwayIsSettled(t *testing.T) {
	const v1, v2 = "2026.12.01.1", "2026.12.02.1"
	digest := "@sha256:" + strings.Repeat("a", 64)
	listOf := func(version string) string {
		return fmt.Sprintf(`{"version":%q,"images":{"server":"r.example.test/server%[2]s","relay":"r.example.test/relay%[2]s","edge":"r.example.test/edge%[2]s","console":"r.example.test/console%[2]s","admin":"r.example.test/admin%[2]s","caddy":"r.example.test/caddy%[2]s"}}`, version, digest)
	}
	for name, test := range map[string]struct {
		swapped     bool  // the crash came after the new pbh was put in place
		tookOver    bool  // and after the new server had
		back        bool  // or while going back
		err         error // what the new pbh finds
		wantState   string
		wantForward bool
	}{
		"before the swap":                       {wantState: installation.TaskRolledBack},
		"the new version serves":                {swapped: true, wantState: installation.TaskSucceeded, wantForward: true},
		"the new version does not work":         {swapped: true, err: errors.New("not ready"), wantState: installation.TaskRolledBack},
		"the new server had taken over already": {swapped: true, tookOver: true, err: errors.New("not ready"), wantState: installation.TaskFailed, wantForward: true},
		"its later migrations fail":             {swapped: true, err: fmt.Errorf("x: %w", errServed), wantState: installation.TaskFailed, wantForward: true},
		"while going back":                      {swapped: true, back: true, wantState: installation.TaskRolledBack},
	} {
		t.Run(name, func(t *testing.T) {
			dir, files, stubs := t.TempDir(), t.TempDir(), t.TempDir()
			installed, listed := version, releaseImagesFile
			t.Cleanup(func() { version, releaseImagesFile = installed, listed })
			version, releaseImagesFile = v1, filepath.Join(files, "images.json")
			if err := os.WriteFile(filepath.Join(stubs, "systemctl"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", stubs+":"+os.Getenv("PATH"))
			pbh, added := filepath.Join(files, "pbh"), filepath.Join(files, "added")
			write := func(path, data string) {
				t.Helper()
				if err := containers.WritePrivateFile(path, []byte(data)); err != nil {
					t.Fatal(err)
				}
			}
			write(pbh, "old")
			write(releaseImagesFile, listOf(v1))
			write(filepath.Join(dir, containers.ServerConfigFile), "{}")
			u := unfinishedUpdate{From: v1, To: v2, Task: "task"}
			if err := keepInstallation(dir, u, []string{pbh, releaseImagesFile, added}); err != nil {
				t.Fatal(err)
			}
			if test.swapped {
				version = v2
				write(pbh, "new")
				write(releaseImagesFile, listOf(v2))
				write(added, "new")
			}
			if test.tookOver {
				write(filepath.Join(dir, "server", "slot"), "b\n")
			}
			if !interrupted(dir) || installedVersion(dir) != v1 {
				t.Fatalf("after the crash: interrupted %v, says it runs %s", interrupted(dir), installedVersion(dir))
			}
			if _, err := beginUpdate(dir); err == nil {
				t.Fatal("another update started on top of it")
			}
			kept, err := readUnfinished(dir)
			if err != nil || kept == nil {
				t.Fatalf("what was kept: %+v %v", kept, err)
			}
			kept.Back = test.back
			var state string
			tried := false
			err = settleUpdate(t.Context(), dir, *kept, func(said, _, _ string) { state = said }, func(context.Context) error { tried = true; return test.err })
			if state != test.wantState || (err == nil) != (state == installation.TaskSucceeded) || tried != (test.swapped && !test.back) {
				t.Fatalf("it says %s, %v; the new version was tried: %v", state, err, tried)
			}
			want := map[bool]string{true: "new", false: "old"}[test.wantForward]
			if data, _ := os.ReadFile(pbh); string(data) != want {
				t.Errorf("pbh is the %s one, want the %s one", data, want)
			}
			if _, err := os.Stat(added); (err == nil) != test.wantForward {
				t.Errorf("a file of the new version: %v", err)
			}
			if left, err := readUnfinished(dir); left != nil || err != nil {
				t.Errorf("still unfinished: %+v %v", left, err)
			}
		})
	}
}

func TestOneUpdateAtATime(t *testing.T) {
	dir := t.TempDir()
	unlock, err := beginUpdate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := keepInstallation(dir, unfinishedUpdate{To: "2026.12.02.1"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := beginUpdate(dir); !errors.Is(err, errUpdateRuns) || interrupted(dir) {
		t.Fatalf("a second update beside a running one: %v, interrupted %v", err, interrupted(dir))
	}
	if err := forgetUpdate(dir); err != nil {
		t.Fatal(err)
	}
	unlock()
	if unlock, err = beginUpdate(dir); err != nil {
		t.Fatalf("after it ended: %v", err)
	}
	unlock()
}
