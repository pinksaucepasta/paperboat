//go:build !windows

package rootupdate

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const covRootUpCStagedVersion = "2099.12.31.7"

const covRootUpCPrintEnvelope = `printf '%s\n' '{"schema_version":"1.0","ok":true,"data":{"command":"pb","version":"` + covRootUpCStagedVersion + `"}}'` + "\n"

func covRootUpCWriteStagedScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCovRootUpCReadStagedVersionRunsTheStagedBinary(t *testing.T) {
	argsGuard := `[ "$1" = "--version" ] && [ "$2" = "--json" ] || exit 9` + "\n"
	path := covRootUpCWriteStagedScript(t, argsGuard+covRootUpCPrintEnvelope)
	got, err := readStagedVersion(context.Background(), path)
	if err != nil {
		t.Fatalf("readStagedVersion(staged pb) error = %v, want the reported version", err)
	}
	if got != covRootUpCStagedVersion {
		t.Errorf("readStagedVersion(staged pb) = %q, want %q", got, covRootUpCStagedVersion)
	}

	garbage := covRootUpCWriteStagedScript(t, "printf 'not-really-json\\n'\n")
	got, err = readStagedVersion(context.Background(), garbage)
	if err == nil || !strings.Contains(err.Error(), "did not report its version") {
		t.Errorf("garbage output: got %q, err %v; want a did-not-report error", got, err)
	}
	if got != "" {
		t.Errorf("garbage output: got version %q, want empty", got)
	}

	exited := covRootUpCWriteStagedScript(t, covRootUpCPrintEnvelope+"exit 3\n")
	got, err = readStagedVersion(context.Background(), exited)
	if err == nil || !strings.Contains(err.Error(), "the staged binary did not start") {
		t.Errorf("exit 3 after a valid envelope: got %q, err %v; want a did-not-start error (a failed start must refuse the swap even if bytes were printed)", got, err)
	}
	if got != "" {
		t.Errorf("exit 3: got version %q, want empty", got)
	}

	missing := filepath.Join(t.TempDir(), "pb-missing")
	got, err = readStagedVersion(context.Background(), missing)
	if err == nil || !strings.Contains(err.Error(), "the staged binary did not start") {
		t.Errorf("missing binary: got %q, err %v; want a did-not-start error", got, err)
	}
	if got != "" {
		t.Errorf("missing binary: got version %q, want empty", got)
	}
}

func TestCovRootUpCReadStagedVersionScrubsEnvAndUsesStagedDir(t *testing.T) {
	t.Setenv("COVROOTUPC_SECRET_SENTINEL", "covrootupc-secret-must-not-leak")
	t.Setenv("LD_PRELOAD", "/covrootupc/evil.so")
	t.Setenv("PATH", "/covrootupc/evil-path")
	t.Setenv("TEMP", "covrootupc-staged-temp")

	dir := t.TempDir()
	dump := filepath.Join(dir, "env.txt")
	path := filepath.Join(dir, "pb")
	body := covRootUpCPrintEnvelope +
		"pwd > " + dump + "\n" +
		"env >> " + dump + "\n"
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := readStagedVersion(context.Background(), path)
	if err != nil {
		t.Fatalf("readStagedVersion(staged pb) error = %v, want the reported version", err)
	}
	if got != covRootUpCStagedVersion {
		t.Errorf("readStagedVersion(staged pb) = %q, want %q", got, covRootUpCStagedVersion)
	}

	data, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	lines := strings.Split(content, "\n")
	wantDir := dir
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		wantDir = resolved
	}
	if len(lines) == 0 || lines[0] != wantDir {
		t.Errorf("staged binary ran in %q, want its own directory %q", lines[0], wantDir)
	}
	for _, leaked := range []string{"covrootupc-secret-must-not-leak", "COVROOTUPC_SECRET_SENTINEL", "LD_PRELOAD", "/covrootupc/evil.so", "/covrootupc/evil-path"} {
		if strings.Contains(content, leaked) {
			t.Errorf("staged binary environment leaked %q", leaked)
		}
	}
	for _, want := range []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "TEMP=covrootupc-staged-temp"} {
		if !strings.Contains(content, want) {
			t.Errorf("staged binary environment missing %q", want)
		}
	}
}

func TestCovRootUpCReadStagedVersionTimesOutOnHungBinary(t *testing.T) {
	path := covRootUpCWriteStagedScript(t, "exec sleep 3\n")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	got, err := readStagedVersion(ctx, path)
	elapsed := time.Since(start)

	if err == nil || !strings.Contains(err.Error(), "the staged binary did not start") {
		t.Errorf("hung binary: got %q, err %v; want a did-not-start error", got, err)
	}
	if got != "" {
		t.Errorf("hung binary: got version %q, want empty", got)
	}
	if elapsed >= 2*time.Second {
		t.Errorf("hung binary held the version check for %v, want prompt cancellation well before its 3s sleep ends", elapsed)
	}
}

func TestCovRootUpCReadStagedVersionWaitDelayReleasesStdoutHolder(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "sleeper.pid")
	path := filepath.Join(dir, "pb")
	body := "sh -c 'echo $$ > " + pidFile + "; exec sleep 3' &\n" + covRootUpCPrintEnvelope
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			return
		}
		if proc, err := os.FindProcess(pid); err == nil {
			_ = proc.Kill()
		}
	})

	start := time.Now()
	got, err := readStagedVersion(context.Background(), path)
	elapsed := time.Since(start)

	if err == nil || !strings.Contains(err.Error(), "the staged binary did not start") {
		t.Errorf("descendant holding stdout: got %q, err %v; want a did-not-start error once WaitDelay expires", got, err)
	}
	if got != "" {
		t.Errorf("descendant holding stdout: got version %q, want empty", got)
	}
	if elapsed >= 2*time.Second {
		t.Errorf("descendant holding stdout held the version check for %v, want release at WaitDelay well before its 3s sleep ends", elapsed)
	}
}
