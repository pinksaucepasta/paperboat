//go:build darwin

package machineguard

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha1"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type covR3mac05TrustCall struct {
	name string
	args []string
}

// covR3mac05TrustRunner records every security invocation and answers through
// respond; a nil respond means success. It satisfies darwinTrustRunner.
type covR3mac05TrustRunner struct {
	calls   []covR3mac05TrustCall
	respond func(name string, args []string) ([]byte, error)
}

func (r *covR3mac05TrustRunner) run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, covR3mac05TrustCall{name: name, args: append([]string(nil), args...)})
	if r.respond != nil {
		return r.respond(name, args)
	}
	return nil, nil
}

func (r *covR3mac05TrustRunner) count(op string) int {
	n := 0
	for _, call := range r.calls {
		if len(call.args) > 0 && call.args[0] == op {
			n++
		}
	}
	return n
}

// covR3mac05NonCAPEM is a parseable self-signed certificate that is not a CA, so
// parseLocalTrustRoot must refuse it. (The linux twin lives in
// covtrustpurge_linux_test.go, which does not build on darwin.)
func covR3mac05NonCAPEM(t *testing.T) []byte {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{Organization: []string{"Paperboat Local Development CA"}, CommonName: "Paperboat Local Root CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(5, 0, 0),
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func covR3mac05AssertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("%s: stat err = %v, want absent", path, err)
	}
}

func covR3mac05AssertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("%s: entries %v, want untouched empty directory", dir, names)
	}
}

func covR3mac05AssertFileBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s: contents = %q, want %q", path, got, want)
	}
}

func covR3mac05AssertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != want {
		t.Fatalf("%s: mode = %o, want %o", path, info.Mode().Perm(), want)
	}
}

func covR3mac05AssertArgs(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("args = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("args = %v, want %v", got, want)
		}
	}
}

// installDarwinLocalTrust checks the context (trust_darwin.go:36) and parses the
// certificate (:39) before it creates or writes any trust state, so both refusals
// run unelevated and must leave the state directory untouched and never run security.
func TestCovR3Mac05InstallDarwinLocalTrustRefusesBeforeWriting(t *testing.T) {
	_, _, rootPEM := renewalFixture(t, 365)

	t.Run("cancelled context", func(t *testing.T) {
		state := t.TempDir()
		runner := &covR3mac05TrustRunner{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := installDarwinLocalTrust(ctx, Config{StateDir: state}, rootPEM, runner.run)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("security ran %d times on a cancelled context, want never", len(runner.calls))
		}
		covR3mac05AssertAbsent(t, filepath.Join(state, "trusted-ca"))
		covR3mac05AssertEmptyDir(t, state)
	})

	t.Run("cancelled context wins over an invalid certificate", func(t *testing.T) {
		state := t.TempDir()
		runner := &covR3mac05TrustRunner{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := installDarwinLocalTrust(ctx, Config{StateDir: state}, []byte("not a certificate"), runner.run)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled before the PEM is parsed", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("security ran %d times, want never", len(runner.calls))
		}
		covR3mac05AssertEmptyDir(t, state)
	})

	t.Run("garbage PEM", func(t *testing.T) {
		state := t.TempDir()
		runner := &covR3mac05TrustRunner{}
		err := installDarwinLocalTrust(context.Background(), Config{StateDir: state}, []byte("not a certificate"), runner.run)
		if err == nil || !strings.Contains(err.Error(), "invalid Paperboat local CA certificate") {
			t.Fatalf("err = %v, want the invalid local CA refusal", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("security ran %d times, want never", len(runner.calls))
		}
		covR3mac05AssertAbsent(t, filepath.Join(state, "trusted-ca"))
		covR3mac05AssertEmptyDir(t, state)
	})

	t.Run("non-CA PEM", func(t *testing.T) {
		state := t.TempDir()
		runner := &covR3mac05TrustRunner{}
		err := installDarwinLocalTrust(context.Background(), Config{StateDir: state}, covR3mac05NonCAPEM(t), runner.run)
		if err == nil || !strings.Contains(err.Error(), "certificate is not the constrained Paperboat local CA") {
			t.Fatalf("err = %v, want the not-our-CA refusal", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("security ran %d times, want never", len(runner.calls))
		}
		covR3mac05AssertAbsent(t, filepath.Join(state, "trusted-ca"))
		covR3mac05AssertEmptyDir(t, state)
	})
}

// The composition above ensureDarwinSystemTrust: the sha256 manifest is written
// 0644 before the keychain check, and a check-only install (promptTrust false)
// never calls add-trusted-cert. A failed check keeps the manifest, records no
// receipt, and reports ErrTrustPending. Writing the manifest needs root-owned
// state (protectedDirectory), hence the root gate as in trust_darwin_test.go.
func TestCovR3Mac05InstallDarwinLocalTrustWritesManifestAndChecksOnly(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root-owned temporary guard state")
	}
	_, _, rootPEM := renewalFixture(t, 365)
	root, err := parseLocalTrustRoot(rootPEM)
	if err != nil {
		t.Fatal(err)
	}
	manifestName := localTrustFingerprint(root) + ".pem"

	t.Run("verify ok writes manifest and receipt without adding", func(t *testing.T) {
		state := t.TempDir()
		runner := &covR3mac05TrustRunner{} // verify-cert succeeds
		if err := installDarwinLocalTrust(context.Background(), Config{StateDir: state}, rootPEM, runner.run); err != nil {
			t.Fatal(err)
		}
		pemPath := filepath.Join(state, "trusted-ca", manifestName)
		covR3mac05AssertFileBytes(t, pemPath, rootPEM)
		covR3mac05AssertMode(t, pemPath, 0644)
		covR3mac05AssertFileBytes(t, pemPath+".installed", []byte("installed\n"))
		covR3mac05AssertMode(t, pemPath+".installed", 0600)
		if len(runner.calls) != 1 || runner.count("add-trusted-cert") != 0 {
			t.Fatalf("security calls = %+v, want exactly one verify-cert and no add", runner.calls)
		}
		call := runner.calls[0]
		if call.name != "/usr/bin/security" {
			t.Fatalf("verify ran %q, want /usr/bin/security", call.name)
		}
		covR3mac05AssertArgs(t, call.args, []string{"verify-cert", "-p", "ssl", "-c", pemPath, "-k", darwinSystemKeychain})
	})

	t.Run("verify fail without prompting is pending and keeps only the manifest", func(t *testing.T) {
		state := t.TempDir()
		runner := &covR3mac05TrustRunner{respond: func(_ string, args []string) ([]byte, error) {
			if len(args) > 0 && args[0] == "verify-cert" {
				return []byte("certificate untrusted"), errors.New("exit status 1")
			}
			return nil, errors.New("unexpected security operation")
		}}
		err := installDarwinLocalTrust(context.Background(), Config{StateDir: state}, rootPEM, runner.run)
		if !errors.Is(err, ErrTrustPending) {
			t.Fatalf("err = %v, want ErrTrustPending for a check-only install", err)
		}
		pemPath := filepath.Join(state, "trusted-ca", manifestName)
		covR3mac05AssertFileBytes(t, pemPath, rootPEM)
		covR3mac05AssertAbsent(t, pemPath+".installed")
		if len(runner.calls) != 1 || runner.count("add-trusted-cert") != 0 {
			t.Fatalf("security calls = %+v, want exactly one verify-cert and no add", runner.calls)
		}
	})
}

// removeLocalTrust's refusals (context, then certificate parse) precede any use of
// the real security runner or of state, so they are assertable unelevated: the
// temporary state directory stays empty.
func TestCovR3Mac05RemoveLocalTrustRefusesBeforeTouchingTrust(t *testing.T) {
	_, _, rootPEM := renewalFixture(t, 365)

	t.Run("cancelled context", func(t *testing.T) {
		state := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := removeLocalTrust(ctx, Config{StateDir: state}, rootPEM)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		covR3mac05AssertEmptyDir(t, state)
	})

	t.Run("cancelled context wins over an invalid certificate", func(t *testing.T) {
		state := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := removeLocalTrust(ctx, Config{StateDir: state}, []byte("not a certificate"))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled before the PEM is parsed", err)
		}
		covR3mac05AssertEmptyDir(t, state)
	})

	t.Run("garbage PEM", func(t *testing.T) {
		state := t.TempDir()
		err := removeLocalTrust(context.Background(), Config{StateDir: state}, []byte("not a certificate"))
		if err == nil || !strings.Contains(err.Error(), "invalid Paperboat local CA certificate") {
			t.Fatalf("err = %v, want the invalid local CA refusal", err)
		}
		covR3mac05AssertEmptyDir(t, state)
	})

	t.Run("non-CA PEM", func(t *testing.T) {
		state := t.TempDir()
		err := removeLocalTrust(context.Background(), Config{StateDir: state}, covR3mac05NonCAPEM(t))
		if err == nil || !strings.Contains(err.Error(), "certificate is not the constrained Paperboat local CA") {
			t.Fatalf("err = %v, want the not-our-CA refusal", err)
		}
		covR3mac05AssertEmptyDir(t, state)
	})
}

// Same refusals through the runner seam: the fake must never be called.
func TestCovR3Mac05RemoveDarwinLocalTrustRefusesBeforeRunner(t *testing.T) {
	_, _, rootPEM := renewalFixture(t, 365)

	t.Run("cancelled context", func(t *testing.T) {
		state := t.TempDir()
		runner := &covR3mac05TrustRunner{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := removeDarwinLocalTrust(ctx, Config{StateDir: state}, rootPEM, runner.run)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("security ran %d times on a cancelled context, want never", len(runner.calls))
		}
		covR3mac05AssertEmptyDir(t, state)
	})

	t.Run("garbage PEM", func(t *testing.T) {
		state := t.TempDir()
		runner := &covR3mac05TrustRunner{}
		err := removeDarwinLocalTrust(context.Background(), Config{StateDir: state}, []byte("not a certificate"), runner.run)
		if err == nil || !strings.Contains(err.Error(), "invalid Paperboat local CA certificate") {
			t.Fatalf("err = %v, want the invalid local CA refusal", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("security ran %d times, want never", len(runner.calls))
		}
		covR3mac05AssertEmptyDir(t, state)
	})

	t.Run("non-CA PEM", func(t *testing.T) {
		state := t.TempDir()
		runner := &covR3mac05TrustRunner{}
		err := removeDarwinLocalTrust(context.Background(), Config{StateDir: state}, covR3mac05NonCAPEM(t), runner.run)
		if err == nil || !strings.Contains(err.Error(), "certificate is not the constrained Paperboat local CA") {
			t.Fatalf("err = %v, want the not-our-CA refusal", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("security ran %d times, want never", len(runner.calls))
		}
		covR3mac05AssertEmptyDir(t, state)
	})
}

// Interrupted renewal can leave the root known only from the requested PEM, with
// its manifest in trusted-ca but no namespace state. The !found append
// (trust_darwin.go:143-145) is what legitimizes that manifest during cleanup;
// without it the manifest is rejected as unexpected and nothing is deleted. The
// exact SHA-1 fingerprint is deleted exactly once when the keychain holds it, and
// never when it does not. Root-owned state is required, as above.
func TestCovR3Mac05RemoveDarwinLocalTrustJournalOnlyRemovesExactRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root-owned temporary guard state")
	}
	_, _, rootPEM := renewalFixture(t, 365)
	root, err := parseLocalTrustRoot(rootPEM)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha1.Sum(root.Raw)
	fingerprint := strings.ToUpper(hex.EncodeToString(digest[:]))

	setup := func(t *testing.T) (string, string) {
		t.Helper()
		state := t.TempDir()
		manifests := filepath.Join(state, "trusted-ca")
		if err := protectedDirectory(manifests, 0700); err != nil {
			t.Fatal(err)
		}
		pemPath := filepath.Join(manifests, localTrustFingerprint(root)+".pem")
		if err := writeOwnedTrustState(pemPath, rootPEM, 0644); err != nil {
			t.Fatal(err)
		}
		if err := recordDarwinTrustOwnership(pemPath); err != nil {
			t.Fatal(err)
		}
		return state, pemPath
	}

	t.Run("keychain holds the exact root deletes it once", func(t *testing.T) {
		state, pemPath := setup(t)
		runner := &covR3mac05TrustRunner{respond: func(_ string, args []string) ([]byte, error) {
			switch {
			case len(args) > 0 && args[0] == "find-certificate":
				return []byte("SHA-1 hash: " + fingerprint + "\n"), nil
			case len(args) > 0 && args[0] == "delete-certificate":
				return nil, nil
			default:
				return nil, errors.New("unexpected security operation")
			}
		}}
		if err := removeDarwinLocalTrust(context.Background(), Config{StateDir: state}, rootPEM, runner.run); err != nil {
			t.Fatal(err)
		}
		if runner.count("find-certificate") != 1 || runner.count("delete-certificate") != 1 {
			t.Fatalf("security calls = %+v, want one find-certificate and one delete-certificate", runner.calls)
		}
		for _, call := range runner.calls {
			if call.args[0] == "delete-certificate" {
				if call.name != "/usr/bin/security" {
					t.Fatalf("delete ran %q, want /usr/bin/security", call.name)
				}
				covR3mac05AssertArgs(t, call.args, []string{"delete-certificate", "-Z", fingerprint, darwinSystemKeychain})
			}
		}
		covR3mac05AssertAbsent(t, pemPath)
		covR3mac05AssertAbsent(t, pemPath+".installed")
		covR3mac05AssertAbsent(t, filepath.Join(state, "trusted-ca"))
		covR3mac05AssertAbsent(t, filepath.Join(state, "certificates"))
	})

	t.Run("keychain does not hold the root deletes nothing", func(t *testing.T) {
		state, pemPath := setup(t)
		runner := &covR3mac05TrustRunner{respond: func(_ string, args []string) ([]byte, error) {
			switch {
			case len(args) > 0 && args[0] == "find-certificate":
				return []byte("SHA-1 hash: 0000000000000000000000000000000000000000\n"), nil
			default:
				return nil, errors.New("delete-certificate must not run for an absent root")
			}
		}}
		if err := removeDarwinLocalTrust(context.Background(), Config{StateDir: state}, rootPEM, runner.run); err != nil {
			t.Fatal(err)
		}
		if runner.count("find-certificate") != 1 || runner.count("delete-certificate") != 0 {
			t.Fatalf("security calls = %+v, want one find-certificate and no delete-certificate", runner.calls)
		}
		covR3mac05AssertAbsent(t, pemPath)
		covR3mac05AssertAbsent(t, pemPath+".installed")
	})
}

// The early paths of cleanupHistoricalTrustExcept need neither root nor exec:
// with nothing retired it is a no-op, and an active root absent from protected
// state is an error rather than a silent cleanup of everything else.
func TestCovR3Mac05CleanupHistoricalTrustExceptNoRetiredIsNoop(t *testing.T) {
	_, _, rootPEM := renewalFixture(t, 365)

	t.Run("empty state and nil active is a no-op", func(t *testing.T) {
		state := t.TempDir()
		if err := cleanupHistoricalTrustExcept(context.Background(), Config{StateDir: state}, nil); err != nil {
			t.Fatalf("err = %v, want nil with nothing retired", err)
		}
		covR3mac05AssertEmptyDir(t, state)
	})

	t.Run("empty state with a valid active root reports it missing", func(t *testing.T) {
		state := t.TempDir()
		err := cleanupHistoricalTrustExcept(context.Background(), Config{StateDir: state}, rootPEM)
		if err == nil || !strings.Contains(err.Error(), "active Paperboat local CA is missing") {
			t.Fatalf("err = %v, want the missing-active refusal", err)
		}
		covR3mac05AssertEmptyDir(t, state)
	})

	t.Run("garbage active PEM is refused", func(t *testing.T) {
		state := t.TempDir()
		err := cleanupHistoricalTrustExcept(context.Background(), Config{StateDir: state}, []byte("not a certificate"))
		if err == nil || !strings.Contains(err.Error(), "invalid Paperboat local CA certificate") {
			t.Fatalf("err = %v, want the invalid local CA refusal", err)
		}
		covR3mac05AssertEmptyDir(t, state)
	})
}
