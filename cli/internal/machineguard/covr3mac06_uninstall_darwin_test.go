//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// covR3mac06RecordingRunner records calls without touching the real keychain.
type covR3mac06RecordingRunner struct {
	calls []string
}

func (r *covR3mac06RecordingRunner) run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	return nil, nil
}

// covR3mac06WriteSecurityScript writes a fake `security` executable covering the
// find-certificate and delete-certificate shapes runDarwinTrustRemoval drives.
func covR3mac06WriteSecurityScript(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "security")
	script := `#!/bin/sh
case "$1" in
find-certificate)
if [ "$2" = "overflow" ]; then dd if=/dev/zero bs=1024 count=4100 2>/dev/null; exit 0; fi
if [ "$2" = "fail" ]; then printf 'partial\n'; exit 3; fi
printf 'SHA-1 hash: AA\n'
exit 0
;;
delete-certificate)
if [ "$2" = "ok" ]; then printf 'deleted\n'; exit 0; fi
printf 'boom-delete\n' >&2
exit 3
;;
esac
exit 9
`
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCovR3Mac06DarwinHasCertificateFingerprint(t *testing.T) {
	const fingerprint = "00112233445566778899AABBCCDDEEFF00112233"
	const lowerFingerprint = "00112233445566778899aabbccddeeff00112233"
	const otherFingerprint = "FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF"
	for _, test := range []struct {
		name        string
		output      string
		fingerprint string
		want        bool
	}{
		{name: "exact line", output: "SHA-1 hash: " + fingerprint + "\n", fingerprint: fingerprint, want: true},
		{name: "among other certs", output: "SHA-1 hash: " + otherFingerprint + "\nSHA-1 hash: " + fingerprint + "\nlabel: x\n", fingerprint: fingerprint, want: true},
		{name: "lowercase label 0x value spaces CR", output: "  sha-1 hash:   0x" + lowerFingerprint + "  \r\n", fingerprint: fingerprint, want: true},
		{name: "0X prefix", output: "SHA-1 hash: 0X" + fingerprint + "\n", fingerprint: fingerprint, want: true},
		{name: "empty output", output: "", fingerprint: fingerprint, want: false},
		{name: "sha256 label same value", output: "SHA-256 hash: " + fingerprint + "\n", fingerprint: fingerprint, want: false},
		{name: "different fingerprint", output: "SHA-1 hash: " + otherFingerprint + "\n", fingerprint: fingerprint, want: false},
		{name: "target is prefix of longer value", output: "SHA-1 hash: " + fingerprint + "FF\n", fingerprint: fingerprint, want: false},
		// The caller upper-cases the argument (uninstall_darwin.go:118-119); the
		// function itself does not, so a lowercase argument must not match.
		{name: "lowercase argument", output: "SHA-1 hash: " + fingerprint + "\n", fingerprint: lowerFingerprint, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := darwinHasCertificateFingerprint(test.output, test.fingerprint); got != test.want {
				t.Fatalf("darwinHasCertificateFingerprint(%q, %q) = %v, want %v", test.output, test.fingerprint, got, test.want)
			}
		})
	}
}

func TestCovR3Mac06RunDarwinTrustRemovalFindCertificateBound(t *testing.T) {
	program := covR3mac06WriteSecurityScript(t)

	t.Run("small inventory returned verbatim", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, err := runDarwinTrustRemoval(ctx, program, "find-certificate", "-a", "-Z", darwinSystemKeychain)
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != "SHA-1 hash: AA\n" {
			t.Fatalf("output = %q, want the script output verbatim", out)
		}
	})

	t.Run("overflow rejects promptly with no output", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		start := time.Now()
		out, err := runDarwinTrustRemoval(ctx, program, "find-certificate", "overflow")
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("overflow took %v; the child must be killed at the bound, not drained", elapsed)
		}
		if err == nil || !strings.Contains(err.Error(), "exceeds its bound") {
			t.Fatalf("err = %v, want the bound error", err)
		}
		if len(out) != 0 {
			t.Fatalf("overflow returned %d bytes, want none", len(out))
		}
	})

	t.Run("nonzero exit keeps body and reports wait error", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, err := runDarwinTrustRemoval(ctx, program, "find-certificate", "fail")
		if string(out) != "partial\n" {
			t.Fatalf("output = %q, want the body read before the failed wait", out)
		}
		if err == nil || !strings.Contains(err.Error(), "exit status 3") {
			t.Fatalf("err = %v, want exit status 3", err)
		}
	})

	t.Run("missing program is a start error", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "no-such-program")
		out, err := runDarwinTrustRemoval(context.Background(), missing, "find-certificate", "-a")
		if err == nil || !strings.Contains(err.Error(), "no-such-program") {
			t.Fatalf("err = %v, want a start error naming the program", err)
		}
		if len(out) != 0 {
			t.Fatalf("returned %d bytes for a program that never started", len(out))
		}
	})
}

func TestCovR3Mac06RunDarwinTrustRemovalDeleteCertificate(t *testing.T) {
	program := covR3mac06WriteSecurityScript(t)

	t.Run("exit zero returns output", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, err := runDarwinTrustRemoval(ctx, program, "delete-certificate", "ok")
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != "deleted\n" {
			t.Fatalf("output = %q, want the script output", out)
		}
	})

	t.Run("exit three surfaces stderr through darwinRun", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, err := runDarwinTrustRemoval(ctx, program, "delete-certificate", "-Z", "AA11", darwinSystemKeychain)
		if len(out) != 0 {
			t.Fatalf("failed delete returned %d bytes, want none", len(out))
		}
		if err == nil || !strings.Contains(err.Error(), "machine guard security failed") || !strings.Contains(err.Error(), "boom-delete") {
			t.Fatalf("err = %v, want machine guard security failed carrying the stderr text", err)
		}
	})
}

// The branches before protectedDirectory (uninstall_darwin.go:61) run
// unelevated: they must refuse or no-op without ever calling the runner.
func TestCovR3Mac06CleanupDarwinTrustEntriesPreflightRefusals(t *testing.T) {
	t.Run("cancelled context", func(t *testing.T) {
		state := t.TempDir()
		if err := os.Mkdir(filepath.Join(state, "trusted-ca"), 0700); err != nil {
			t.Fatal(err)
		}
		runner := &covR3mac06RecordingRunner{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := cleanupDarwinTrustEntriesWithRunner(ctx, Config{StateDir: state}, nil, nil, false, runner.run)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("runner called %v for a cancelled context", runner.calls)
		}
	})

	t.Run("missing trust directory without state removal", func(t *testing.T) {
		runner := &covR3mac06RecordingRunner{}
		err := cleanupDarwinTrustEntriesWithRunner(context.Background(), Config{StateDir: t.TempDir()}, nil, nil, false, runner.run)
		if err != nil {
			t.Fatal(err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("runner called %v with nothing to clean", runner.calls)
		}
	})

	t.Run("missing trust directory with state removal delegates to state removal", func(t *testing.T) {
		runner := &covR3mac06RecordingRunner{}
		// An empty directory makes removeOwnedRootState fail at its
		// protectedDirectory check before any filesystem work, proving the
		// missing-directory branch attempted state removal instead of no-op.
		roots := []ownedRoot{{directory: ""}}
		err := cleanupDarwinTrustEntriesWithRunner(context.Background(), Config{StateDir: t.TempDir()}, nil, roots, true, runner.run)
		if err == nil || !strings.Contains(err.Error(), "must be absolute") {
			t.Fatalf("err = %v, want the state-removal delegation to be attempted", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("runner called %v", runner.calls)
		}
	})

	t.Run("state dir is a file", func(t *testing.T) {
		stateFile := filepath.Join(t.TempDir(), "state-file")
		if err := os.WriteFile(stateFile, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		runner := &covR3mac06RecordingRunner{}
		err := cleanupDarwinTrustEntriesWithRunner(context.Background(), Config{StateDir: stateFile}, nil, nil, false, runner.run)
		if err == nil || !strings.Contains(err.Error(), "not a directory") {
			t.Fatalf("err = %v, want the Lstat failure returned, not treated as missing", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("runner called %v", runner.calls)
		}
	})

	t.Run("trust directory is a symlink", func(t *testing.T) {
		state := t.TempDir()
		if err := os.Symlink(t.TempDir(), filepath.Join(state, "trusted-ca")); err != nil {
			t.Fatal(err)
		}
		runner := &covR3mac06RecordingRunner{}
		err := cleanupDarwinTrustEntriesWithRunner(context.Background(), Config{StateDir: state}, nil, nil, false, runner.run)
		if err == nil || !strings.Contains(err.Error(), "unsafe machine guard trust directory; preserved") {
			t.Fatalf("err = %v, want the unsafe-directory refusal", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("runner called %v for a symlinked trust directory", runner.calls)
		}
	})

	t.Run("trust directory is a regular file", func(t *testing.T) {
		state := t.TempDir()
		if err := os.WriteFile(filepath.Join(state, "trusted-ca"), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		runner := &covR3mac06RecordingRunner{}
		err := cleanupDarwinTrustEntriesWithRunner(context.Background(), Config{StateDir: state}, nil, nil, false, runner.run)
		if err == nil || !strings.Contains(err.Error(), "unsafe machine guard trust directory; preserved") {
			t.Fatalf("err = %v, want the unsafe-directory refusal", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("runner called %v for a file trust directory", runner.calls)
		}
	})
}

// readOwnedTrustFile is the per-manifest gate cleanupDarwinTrustEntriesWithRunner
// applies at uninstall_darwin.go:88-95; its refusal is testable without root
// even though the protected directory around it is not.
func TestCovR3Mac06ReadOwnedTrustFileRefusals(t *testing.T) {
	writeWithPerm := func(t *testing.T, perm os.FileMode) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "manifest.pem")
		if err := os.WriteFile(path, []byte("installed\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, perm); err != nil {
			t.Fatal(err)
		}
		return path
	}

	for _, test := range []struct {
		name string
		perm os.FileMode
	}{
		{name: "group writable", perm: 0664},
		{name: "other writable", perm: 0646},
		{name: "group and other writable", perm: 0666},
	} {
		t.Run(test.name, func(t *testing.T) {
			data, err := readOwnedTrustFile(writeWithPerm(t, test.perm))
			if err == nil || !strings.Contains(err.Error(), "unsafe machine guard trust manifest; preserved") {
				t.Fatalf("err = %v, want the unsafe-manifest refusal", err)
			}
			if len(data) != 0 {
				t.Fatalf("refused file returned %q, want nothing read", data)
			}
		})
	}

	t.Run("safe modes read verbatim", func(t *testing.T) {
		for _, perm := range []os.FileMode{0600, 0644} {
			data, err := readOwnedTrustFile(writeWithPerm(t, perm))
			if err != nil {
				t.Fatalf("perm %04o: %v", perm, err)
			}
			if string(data) != "installed\n" {
				t.Fatalf("perm %04o: data = %q", perm, data)
			}
		}
	})

	t.Run("directory refused", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "dir.pem")
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		data, err := readOwnedTrustFile(path)
		if err == nil || !strings.Contains(err.Error(), "unsafe machine guard trust manifest; preserved") {
			t.Fatalf("err = %v, want the unsafe-manifest refusal", err)
		}
		if len(data) != 0 {
			t.Fatalf("directory returned %q", data)
		}
	})

	t.Run("symlink refused even to a safe file", func(t *testing.T) {
		target := writeWithPerm(t, 0600)
		link := filepath.Join(t.TempDir(), "link.pem")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		data, err := readOwnedTrustFile(link)
		if err == nil || !strings.Contains(err.Error(), "unsafe machine guard trust manifest; preserved") {
			t.Fatalf("err = %v, want the unsafe-manifest refusal", err)
		}
		if len(data) != 0 {
			t.Fatalf("symlink returned %q, want nothing read through the link", data)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		data, err := readOwnedTrustFile(filepath.Join(t.TempDir(), "absent.pem"))
		if !os.IsNotExist(err) {
			t.Fatalf("err = %v, want not-exist so callers can skip absent manifests", err)
		}
		if len(data) != 0 {
			t.Fatalf("missing file returned %q", data)
		}
	})
}
