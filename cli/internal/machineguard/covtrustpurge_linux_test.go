//go:build linux

package machineguard

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type covTrustPurgeRunner struct {
	calls    int
	commands []string
}

func (r *covTrustPurgeRunner) run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls++
	r.commands = append(r.commands, strings.Join(append([]string{name}, args...), " "))
	return nil, nil
}

func covTrustPurgeRequireRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root; runs in tools/cli-root-tests.sh")
	}
}

func covTrustPurgeAssertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s still present (err=%v)", path, err)
	}
}

func covTrustPurgeAssertPresent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("%s missing: %v", path, err)
	}
}

func covTrustPurgeAssertFileBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s bytes changed: got %q want %q", path, got, want)
	}
}

func covTrustPurgeAssertDirEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("%s not empty: %v", dir, names)
	}
}

// covTrustPurgeSetupOwnedTrust plants an owned root in state and its matching
// trust file in a temporary trust directory.
func covTrustPurgeSetupOwnedTrust(t *testing.T) (string, string, ownedRoot, string) {
	t.Helper()
	state := testStateDir(t)
	trustDir := filepath.Join(t.TempDir(), "trust")
	if err := os.MkdirAll(trustDir, 0o755); err != nil {
		t.Fatal(err)
	}
	owned := createOwnedRootFixture(t, state, "pprbt")
	trustFile := linuxOwnedTrustPath(trustDir, owned.suffix)
	if err := os.WriteFile(trustFile, owned.pem, 0o644); err != nil {
		t.Fatal(err)
	}
	return state, trustDir, owned, trustFile
}

func covTrustPurgeInstallDirs(t *testing.T) (string, string) {
	t.Helper()
	parent := t.TempDir()
	trust := filepath.Join(parent, "trust")
	if err := os.Mkdir(trust, 0o755); err != nil {
		t.Fatal(err)
	}
	return trust, filepath.Join(parent, "bundle.pem")
}

// covTrustPurgeCleanupFixture plants the active root (and, if withRetired, a
// retired root) in state plus their matching trust files.
func covTrustPurgeCleanupFixture(t *testing.T, withRetired bool) (string, string, ownedRoot, ownedRoot) {
	t.Helper()
	state := testStateDir(t)
	trustDir := filepath.Join(t.TempDir(), "trust")
	if err := os.MkdirAll(trustDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The suffixes are registrable domains: historicalRootsExcept parses the
	// active PEM with parseLocalTrustRoot, which refuses single-label names.
	active := createOwnedRootFixture(t, state, "active.example.test")
	if err := os.WriteFile(linuxOwnedTrustPath(trustDir, active.suffix), active.pem, 0o644); err != nil {
		t.Fatal(err)
	}
	var retired ownedRoot
	if withRetired {
		retired = createOwnedRootFixture(t, state, "retired.example.test")
		if err := os.WriteFile(linuxOwnedTrustPath(trustDir, retired.suffix), retired.pem, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return state, trustDir, active, retired
}

// covTrustPurgeNonCAPEM is a parseable self-signed certificate that is not a
// CA, so parseLocalTrustRoot must refuse it before any domain is taken from it.
func covTrustPurgeNonCAPEM(t *testing.T) []byte {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{Organization: []string{"Paperboat Local Development CA"}, CommonName: "Paperboat Local Root CA"},
		NotBefore:    now.Add(-time.Hour), NotAfter: now.AddDate(5, 0, 0),
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestCovTrustPurgeRemoveLinuxTrustFilesCancelledContext(t *testing.T) {
	_, trustDir, owned, trustFile := covTrustPurgeSetupOwnedTrust(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runner := &covTrustPurgeRunner{}
	err := removeLinuxTrustFiles(ctx, []ownedRoot{owned}, trustDir, true, runner.run)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if runner.calls != 0 {
		t.Fatalf("trust update ran %d times on a cancelled context, want never", runner.calls)
	}
	covTrustPurgeAssertFileBytes(t, trustFile, owned.pem)
	covTrustPurgeAssertPresent(t, filepath.Join(owned.directory, "rootCA.pem"))
	covTrustPurgeAssertPresent(t, filepath.Join(owned.directory, "rootCA-key.pem"))
}

func TestCovTrustPurgeRemoveLinuxTrustFilesNoRootsRunsNothing(t *testing.T) {
	trustDir := filepath.Join(t.TempDir(), "trust")
	if err := os.MkdirAll(trustDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &covTrustPurgeRunner{}
	if err := removeLinuxTrustFiles(context.Background(), nil, trustDir, true, runner.run); err != nil {
		t.Fatalf("err = %v, want nil for no roots", err)
	}
	if runner.calls != 0 {
		t.Fatalf("trust update ran %d times with no roots, want never", runner.calls)
	}
	covTrustPurgeAssertDirEmpty(t, trustDir)
}

func TestCovTrustPurgeRemoveLinuxTrustFilesRefusesUnsafeCerts(t *testing.T) {
	covTrustPurgeRequireRoot(t)

	assertUnsafe := func(t *testing.T, err error, runner *covTrustPurgeRunner, owned ownedRoot) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "unsafe owned trust certificate") {
			t.Fatalf("err = %v, want the unsafe owned trust certificate refusal", err)
		}
		if runner.calls != 0 {
			t.Fatalf("trust update ran %d times after an unsafe refusal, want never", runner.calls)
		}
		covTrustPurgeAssertPresent(t, owned.directory)
		covTrustPurgeAssertPresent(t, filepath.Join(owned.directory, "rootCA.pem"))
	}

	t.Run("group-or-other-writable", func(t *testing.T) {
		_, trustDir, owned, trustFile := covTrustPurgeSetupOwnedTrust(t)
		if err := os.Chmod(trustFile, 0o666); err != nil {
			t.Fatal(err)
		}
		runner := &covTrustPurgeRunner{}
		err := removeLinuxTrustFiles(context.Background(), []ownedRoot{owned}, trustDir, true, runner.run)
		assertUnsafe(t, err, runner, owned)
		covTrustPurgeAssertFileBytes(t, trustFile, owned.pem)
	})

	t.Run("non-regular directory", func(t *testing.T) {
		_, trustDir, owned, trustFile := covTrustPurgeSetupOwnedTrust(t)
		if err := os.Remove(trustFile); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(trustFile, 0o755); err != nil {
			t.Fatal(err)
		}
		runner := &covTrustPurgeRunner{}
		err := removeLinuxTrustFiles(context.Background(), []ownedRoot{owned}, trustDir, true, runner.run)
		assertUnsafe(t, err, runner, owned)
		info, err := os.Lstat(trustFile)
		if err != nil || !info.IsDir() {
			t.Fatalf("planted directory changed: info=%v err=%v", info, err)
		}
	})

	t.Run("symlink", func(t *testing.T) {
		_, trustDir, owned, trustFile := covTrustPurgeSetupOwnedTrust(t)
		target := filepath.Join(trustDir, "target.crt")
		if err := os.WriteFile(target, owned.pem, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(trustFile); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, trustFile); err != nil {
			t.Fatal(err)
		}
		runner := &covTrustPurgeRunner{}
		err := removeLinuxTrustFiles(context.Background(), []ownedRoot{owned}, trustDir, true, runner.run)
		assertUnsafe(t, err, runner, owned)
		info, err := os.Lstat(trustFile)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("planted symlink changed: info=%v err=%v", info, err)
		}
		covTrustPurgeAssertFileBytes(t, target, owned.pem)
	})

	t.Run("non-root owner", func(t *testing.T) {
		_, trustDir, owned, trustFile := covTrustPurgeSetupOwnedTrust(t)
		if err := os.Chown(trustFile, 1000, 1000); err != nil {
			t.Skipf("chown to a foreign uid unavailable: %v", err)
		}
		info, err := os.Lstat(trustFile)
		if err != nil {
			t.Fatal(err)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid == 0 {
			t.Fatalf("setup: trust file owner unchanged after chown (stat=%v ok=%v)", info.Sys(), ok)
		}
		runner := &covTrustPurgeRunner{}
		err = removeLinuxTrustFiles(context.Background(), []ownedRoot{owned}, trustDir, true, runner.run)
		assertUnsafe(t, err, runner, owned)
		covTrustPurgeAssertFileBytes(t, trustFile, owned.pem)
	})
}

// The trust file's bytes are not the recorded root: the file is foreign
// material at pb's path and must survive byte-identical, with no trust
// update and no state removal. removeState=false is removeLocalTrust's mode.
func TestCovTrustPurgeRemoveLinuxTrustFilesPreservesForeignMaterial(t *testing.T) {
	covTrustPurgeRequireRoot(t)
	_, trustDir, owned, trustFile := covTrustPurgeSetupOwnedTrust(t)
	foreign := []byte("foreign certificate material\n")
	if err := os.WriteFile(trustFile, foreign, 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &covTrustPurgeRunner{}
	err := removeLinuxTrustFiles(context.Background(), []ownedRoot{owned}, trustDir, false, runner.run)
	if err == nil || !strings.Contains(err.Error(), "trust certificate ownership conflict; foreign material preserved") {
		t.Fatalf("err = %v, want the ownership-conflict refusal", err)
	}
	if runner.calls != 0 {
		t.Fatalf("trust update ran %d times after a foreign-material refusal, want never", runner.calls)
	}
	covTrustPurgeAssertFileBytes(t, trustFile, foreign)
	covTrustPurgeAssertPresent(t, owned.directory)
	covTrustPurgeAssertFileBytes(t, filepath.Join(owned.directory, "rootCA.pem"), owned.pem)
	covTrustPurgeAssertPresent(t, filepath.Join(owned.directory, "rootCA-key.pem"))
}

func TestCovTrustPurgeRemoveLinuxTrustFilesRemoveStateFalseKeepsState(t *testing.T) {
	covTrustPurgeRequireRoot(t)
	_, trustDir, owned, trustFile := covTrustPurgeSetupOwnedTrust(t)
	runner := &covTrustPurgeRunner{}
	if err := removeLinuxTrustFiles(context.Background(), []ownedRoot{owned}, trustDir, false, runner.run); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if runner.calls != 1 || runner.commands[0] != "update-ca-certificates" {
		t.Fatalf("trust update calls = %v (calls=%d), want exactly one update-ca-certificates", runner.commands, runner.calls)
	}
	covTrustPurgeAssertAbsent(t, trustFile)
	covTrustPurgeAssertPresent(t, owned.directory)
	covTrustPurgeAssertFileBytes(t, filepath.Join(owned.directory, "rootCA.pem"), owned.pem)
	covTrustPurgeAssertPresent(t, filepath.Join(owned.directory, "rootCA-key.pem"))
}

func TestCovTrustPurgeRemoveLocalTrustRefusesBeforeTouchingTrust(t *testing.T) {
	_, _, rootPEM := renewalFixture(t, 365)
	root, err := parseLocalTrustRoot(rootPEM)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("cancelled context wins over an invalid certificate", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := removeLocalTrust(ctx, Config{}, []byte("not a certificate"))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled before the PEM is parsed", err)
		}
	})

	t.Run("cancelled context leaves the owned trust file untouched", func(t *testing.T) {
		path := linuxOwnedTrustPath(linuxSystemTrustDirectory, localTrustDomain(root))
		before, beforeErr := os.ReadFile(path)
		if beforeErr != nil && !errors.Is(beforeErr, os.ErrNotExist) {
			t.Skipf("owned trust path unreadable, cannot snapshot it: %v", beforeErr)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := removeLocalTrust(ctx, Config{}, rootPEM); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		after, afterErr := os.ReadFile(path)
		if beforeErr == nil {
			if afterErr != nil || !bytes.Equal(after, before) {
				t.Fatalf("owned trust file changed by a cancelled removal: afterErr=%v", afterErr)
			}
		} else if !errors.Is(afterErr, os.ErrNotExist) {
			t.Fatalf("cancelled removal created the owned trust file: %v", afterErr)
		}
	})

	t.Run("garbage PEM", func(t *testing.T) {
		err := removeLocalTrust(context.Background(), Config{}, []byte("not a certificate"))
		if err == nil || !strings.Contains(err.Error(), "invalid Paperboat local CA certificate") {
			t.Fatalf("err = %v, want the invalid local CA refusal", err)
		}
	})

	t.Run("non-CA PEM", func(t *testing.T) {
		err := removeLocalTrust(context.Background(), Config{}, covTrustPurgeNonCAPEM(t))
		if err == nil || !strings.Contains(err.Error(), "certificate is not the constrained Paperboat local CA") {
			t.Fatalf("err = %v, want the not-our-CA refusal", err)
		}
	})
}

func TestCovTrustPurgeRemoveLocalTrustAtPreservesForeignAndRemovesMatching(t *testing.T) {
	covTrustPurgeRequireRoot(t)
	_, _, rootPEM := renewalFixture(t, 365)
	root, err := parseLocalTrustRoot(rootPEM)
	if err != nil {
		t.Fatal(err)
	}
	trustDir := filepath.Join(t.TempDir(), "trust")
	if err := os.MkdirAll(trustDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := linuxOwnedTrustPath(trustDir, localTrustDomain(root))
	foreign := []byte("foreign certificate material\n")
	if err := os.WriteFile(path, foreign, 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &covTrustPurgeRunner{}
	err = removeLocalTrustAt(context.Background(), rootPEM, trustDir, runner.run)
	if err == nil || !strings.Contains(err.Error(), "trust certificate ownership conflict; foreign material preserved") {
		t.Fatalf("err = %v, want the ownership-conflict refusal", err)
	}
	if runner.calls != 0 {
		t.Fatalf("trust update ran %d times after a foreign-material refusal, want never", runner.calls)
	}
	covTrustPurgeAssertFileBytes(t, path, foreign)

	// The matching root at the same path is pb's and is removed, which pins
	// the suffix and PEM the wrapper derives from the certificate.
	if err := os.WriteFile(path, rootPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := removeLocalTrustAt(context.Background(), rootPEM, trustDir, runner.run); err != nil {
		t.Fatalf("matching removal err = %v, want nil", err)
	}
	if runner.calls != 1 || runner.commands[0] != "update-ca-certificates" {
		t.Fatalf("trust update calls = %v (calls=%d), want exactly one update-ca-certificates", runner.commands, runner.calls)
	}
	covTrustPurgeAssertAbsent(t, path)
}

func TestCovTrustPurgeInstallLinuxSystemTrustRefusesBeforeWriting(t *testing.T) {
	_, _, rootPEM := renewalFixture(t, 365)
	junkDER := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("junk")})

	t.Run("cancelled context", func(t *testing.T) {
		trust, bundle := covTrustPurgeInstallDirs(t)
		runner := &covTrustPurgeRunner{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := installLinuxSystemTrust(ctx, trust, bundle, rootPEM, runner.run)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if runner.calls != 0 {
			t.Fatalf("trust update ran %d times on a cancelled context, want never", runner.calls)
		}
		covTrustPurgeAssertDirEmpty(t, trust)
		covTrustPurgeAssertAbsent(t, bundle)
	})

	t.Run("cancelled context wins over an invalid certificate", func(t *testing.T) {
		trust, bundle := covTrustPurgeInstallDirs(t)
		runner := &covTrustPurgeRunner{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := installLinuxSystemTrust(ctx, trust, bundle, []byte("not a certificate"), runner.run)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled before the PEM is parsed", err)
		}
		if runner.calls != 0 {
			t.Fatalf("trust update ran %d times on a cancelled context, want never", runner.calls)
		}
		covTrustPurgeAssertDirEmpty(t, trust)
		covTrustPurgeAssertAbsent(t, bundle)
	})

	t.Run("garbage PEM", func(t *testing.T) {
		trust, bundle := covTrustPurgeInstallDirs(t)
		runner := &covTrustPurgeRunner{}
		err := installLinuxSystemTrust(context.Background(), trust, bundle, []byte("not a certificate"), runner.run)
		if err == nil || !strings.Contains(err.Error(), "invalid Paperboat local CA certificate") {
			t.Fatalf("err = %v, want the invalid local CA refusal", err)
		}
		if runner.calls != 0 {
			t.Fatalf("trust update ran %d times after a garbage PEM, want never", runner.calls)
		}
		covTrustPurgeAssertDirEmpty(t, trust)
		covTrustPurgeAssertAbsent(t, bundle)
	})

	t.Run("non-CA PEM", func(t *testing.T) {
		trust, bundle := covTrustPurgeInstallDirs(t)
		runner := &covTrustPurgeRunner{}
		err := installLinuxSystemTrust(context.Background(), trust, bundle, covTrustPurgeNonCAPEM(t), runner.run)
		if err == nil || !strings.Contains(err.Error(), "certificate is not the constrained Paperboat local CA") {
			t.Fatalf("err = %v, want the not-our-CA refusal", err)
		}
		if runner.calls != 0 {
			t.Fatalf("trust update ran %d times after a non-CA PEM, want never", runner.calls)
		}
		covTrustPurgeAssertDirEmpty(t, trust)
		covTrustPurgeAssertAbsent(t, bundle)
	})

	t.Run("certificate block with junk DER", func(t *testing.T) {
		trust, bundle := covTrustPurgeInstallDirs(t)
		runner := &covTrustPurgeRunner{}
		err := installLinuxSystemTrust(context.Background(), trust, bundle, junkDER, runner.run)
		if err == nil || !strings.Contains(err.Error(), "parse Paperboat local CA certificate") {
			t.Fatalf("err = %v, want the parse refusal", err)
		}
		if runner.calls != 0 {
			t.Fatalf("trust update ran %d times after a junk-DER PEM, want never", runner.calls)
		}
		covTrustPurgeAssertDirEmpty(t, trust)
		covTrustPurgeAssertAbsent(t, bundle)
	})
}

func TestCovTrustPurgeInstallLinuxSystemTrustRefusesUnprotectedDirectory(t *testing.T) {
	trust, bundle := covTrustPurgeInstallDirs(t)
	if err := os.Chmod(trust, 0o777); err != nil {
		t.Fatal(err)
	}
	_, _, rootPEM := renewalFixture(t, 365)
	runner := &covTrustPurgeRunner{}
	err := installLinuxSystemTrust(context.Background(), trust, bundle, rootPEM, runner.run)
	if err == nil || !strings.Contains(err.Error(), "prepare Linux system certificate directory") {
		t.Fatalf("err = %v, want the protected-directory refusal", err)
	}
	if runner.calls != 0 {
		t.Fatalf("trust update ran %d times into an unprotected directory, want never", runner.calls)
	}
	covTrustPurgeAssertDirEmpty(t, trust)
	covTrustPurgeAssertAbsent(t, bundle)
}

func TestCovTrustPurgeInstallLinuxSystemTrustInstallsRootOwnedTrust(t *testing.T) {
	covTrustPurgeRequireRoot(t)
	trust, bundle := covTrustPurgeInstallDirs(t)
	_, _, rootPEM := renewalFixture(t, 365)
	root, err := parseLocalTrustRoot(rootPEM)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	runner := func(_ context.Context, name string, _ ...string) ([]byte, error) {
		if name != "update-ca-certificates" {
			t.Fatalf("unexpected command %q", name)
		}
		calls++
		return nil, os.WriteFile(bundle, rootPEM, 0o644)
	}
	if err := installLinuxSystemTrust(context.Background(), trust, bundle, rootPEM, runner); err != nil {
		t.Fatalf("install err = %v, want nil", err)
	}
	if calls != 1 {
		t.Fatalf("trust update ran %d times, want once", calls)
	}
	path := linuxOwnedTrustPath(trust, localTrustDomain(root))
	covTrustPurgeAssertFileBytes(t, path, rootPEM)
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 {
		t.Fatalf("installed trust file owner stat=%v ok=%v, want uid 0", info.Sys(), ok)
	}
	if info.Mode().Perm()&0o022 != 0 {
		t.Fatalf("installed trust file mode %v is group-or-other writable", info.Mode().Perm())
	}
	if !linuxTrustBundleContains(bundle, root.Raw) {
		t.Fatal("installed root is not active in the bundle")
	}
	// A second install of the same root is a no-op for the updater. It also
	// pins the production requiredUID=0: any other required uid would refuse
	// the uid-0 file just written.
	if err := installLinuxSystemTrust(context.Background(), trust, bundle, rootPEM, runner); err != nil {
		t.Fatalf("second install err = %v, want nil", err)
	}
	if calls != 1 {
		t.Fatalf("trust update ran %d times after an idempotent reinstall, want still once", calls)
	}
}

func TestCovTrustPurgeCleanupHistoricalTrustExceptAtRemovesRetiredKeepsActive(t *testing.T) {
	covTrustPurgeRequireRoot(t)
	state, trustDir, active, retired := covTrustPurgeCleanupFixture(t, true)
	runner := &covTrustPurgeRunner{}
	err := cleanupHistoricalTrustExceptAt(context.Background(), Config{StateDir: state}, active.pem, trustDir, runner.run)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if runner.calls != 1 || runner.commands[0] != "update-ca-certificates" {
		t.Fatalf("trust update calls = %v (calls=%d), want exactly one update-ca-certificates", runner.commands, runner.calls)
	}
	covTrustPurgeAssertAbsent(t, linuxOwnedTrustPath(trustDir, retired.suffix))
	covTrustPurgeAssertAbsent(t, retired.directory)
	covTrustPurgeAssertFileBytes(t, linuxOwnedTrustPath(trustDir, active.suffix), active.pem)
	covTrustPurgeAssertPresent(t, filepath.Join(state, "certificates"))
	covTrustPurgeAssertFileBytes(t, filepath.Join(active.directory, "rootCA.pem"), active.pem)
	covTrustPurgeAssertPresent(t, filepath.Join(active.directory, "rootCA-key.pem"))
}

func TestCovTrustPurgeCleanupHistoricalTrustExceptAtNoRetiredRunsNothing(t *testing.T) {
	covTrustPurgeRequireRoot(t)
	state, trustDir, active, _ := covTrustPurgeCleanupFixture(t, false)
	runner := &covTrustPurgeRunner{}
	if err := cleanupHistoricalTrustExceptAt(context.Background(), Config{StateDir: state}, active.pem, trustDir, runner.run); err != nil {
		t.Fatalf("err = %v, want nil when nothing is retired", err)
	}
	if runner.calls != 0 {
		t.Fatalf("trust update ran %d times with nothing retired, want never", runner.calls)
	}
	covTrustPurgeAssertFileBytes(t, linuxOwnedTrustPath(trustDir, active.suffix), active.pem)
	covTrustPurgeAssertPresent(t, filepath.Join(active.directory, "rootCA.pem"))
}

func TestCovTrustPurgeCleanupHistoricalTrustExceptAtPropagatesHistoricalError(t *testing.T) {
	state, trustDir, active, _ := covTrustPurgeCleanupFixture(t, false)
	runner := &covTrustPurgeRunner{}
	err := cleanupHistoricalTrustExceptAt(context.Background(), Config{StateDir: state}, []byte("not a certificate"), trustDir, runner.run)
	if err == nil || !strings.Contains(err.Error(), "invalid Paperboat local CA certificate") {
		t.Fatalf("err = %v, want the historical-roots parse refusal propagated", err)
	}
	if runner.calls != 0 {
		t.Fatalf("trust update ran %d times after a historical-roots error, want never", runner.calls)
	}
	covTrustPurgeAssertFileBytes(t, linuxOwnedTrustPath(trustDir, active.suffix), active.pem)
	covTrustPurgeAssertPresent(t, filepath.Join(active.directory, "rootCA.pem"))
}

func TestCovTrustPurgeCleanupHistoricalTrustExceptAtPreservesForeignRetiredTrust(t *testing.T) {
	covTrustPurgeRequireRoot(t)
	state, trustDir, active, retired := covTrustPurgeCleanupFixture(t, true)
	foreign := []byte("foreign certificate material\n")
	retiredTrust := linuxOwnedTrustPath(trustDir, retired.suffix)
	if err := os.WriteFile(retiredTrust, foreign, 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &covTrustPurgeRunner{}
	err := cleanupHistoricalTrustExceptAt(context.Background(), Config{StateDir: state}, active.pem, trustDir, runner.run)
	if err == nil || !strings.Contains(err.Error(), "trust certificate ownership conflict; foreign material preserved") {
		t.Fatalf("err = %v, want the ownership-conflict refusal", err)
	}
	if runner.calls != 0 {
		t.Fatalf("trust update ran %d times after a foreign-material refusal, want never", runner.calls)
	}
	covTrustPurgeAssertFileBytes(t, retiredTrust, foreign)
	covTrustPurgeAssertPresent(t, retired.directory)
	covTrustPurgeAssertFileBytes(t, filepath.Join(retired.directory, "rootCA.pem"), retired.pem)
	covTrustPurgeAssertFileBytes(t, linuxOwnedTrustPath(trustDir, active.suffix), active.pem)
	covTrustPurgeAssertPresent(t, filepath.Join(active.directory, "rootCA.pem"))
}
