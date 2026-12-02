//go:build darwin

package machineguard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

const darwinSystemKeychain = darwinSystemKeychainPath

type darwinTrustRunner func(context.Context, string, ...string) ([]byte, error)

func installLocalTrust(ctx context.Context, cfg Config, certificatePEM []byte) error {
	return installDarwinLocalTrust(ctx, cfg, certificatePEM, func(ctx context.Context, name string, args ...string) ([]byte, error) {
		command := exec.CommandContext(ctx, name, args...)
		command.WaitDelay = 5 * time.Second // a killed child's leftover output holders cannot stall the wait
		output, err := command.CombinedOutput()
		if errors.Is(err, exec.ErrWaitDelay) { // exited 0; only a leftover child held the output
			err = nil
		}
		return output, err
	})
}

func installDarwinLocalTrust(ctx context.Context, cfg Config, certificatePEM []byte, run darwinTrustRunner) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	certificate, err := parseLocalTrustRoot(certificatePEM)
	if err != nil {
		return err
	}
	directory := filepath.Join(cfg.StateDir, "trusted-ca")
	if err = protectedDirectory(directory, 0700); err != nil {
		return err
	}
	digest := sha256.Sum256(certificate.Raw)
	pemPath := filepath.Join(directory, hex.EncodeToString(digest[:])+".pem")
	if err = writeOwnedTrustState(pemPath, certificatePEM, 0644); err != nil {
		return err
	}
	return ensureDarwinSystemTrust(ctx, pemPath, darwinPromptUID(ctx, cfg), run)
}

// darwinPromptUID is who may be asked at the screen: nobody (-1, check only) unless an explicit install asks.
func darwinPromptUID(ctx context.Context, cfg Config) int {
	if !cfg.promptTrust {
		return -1
	}
	return darwinConsoleUID(ctx)
}

// darwinConsoleUID is the user signed in at the Mac's screen; 0 (root, the login window) or an error means nobody.
func darwinConsoleUID(ctx context.Context) int {
	out, err := exec.CommandContext(ctx, "/usr/bin/stat", "-f", "%u", "/dev/console").Output()
	if err != nil {
		return 0
	}
	uid, err := strconv.Atoi(string(bytes.TrimSpace(out)))
	if err != nil {
		return 0
	}
	return uid
}

// ensureDarwinSystemTrust adds the root unless already trusted; consoleUID -1 only checks (no prompt).
func ensureDarwinSystemTrust(ctx context.Context, pemPath string, consoleUID int, run darwinTrustRunner) error {
	if err := verifyDarwinSystemTrust(ctx, pemPath, run); err == nil {
		return recordDarwinTrustOwnership(pemPath)
	}
	if consoleUID < 0 {
		return trustPending(ctx, errors.New("browser HTTPS trust is pending: run `pb install` again while signed in at the Mac and approve its certificate prompt"))
	}
	name, args, ok := darwinTrustAddCommand(consoleUID, pemPath)
	if !ok {
		return trustPending(ctx, darwinTrustHeadless(pemPath))
	}
	fmt.Fprintf(os.Stderr, "To enable browser URLs, enter your Mac's admin password in the Paperboat certificate dialog on this Mac's screen (waiting up to %s).\n", guardTrustTimeout)
	// A live step (spinner + elapsed on a terminal, "still waiting" lines otherwise) so the install never shows
	// nothing new for over 10 s while the dialog waits (G-33 macOS #2: 16 s of silence).
	endWait := startTrustWaitStep(os.Stderr, "Waiting for the certificate dialog...")
	output, err := run(ctx, name, args...)
	endWait(err == nil) // not ok: the step ends with a warning mark, install continues with trust pending
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("nobody entered the admin password in the certificate dialog on the Mac's screen in time; sign in at the Mac and retry `pb install`: %w", err)
		}
		return trustPending(ctx, fmt.Errorf("install Paperboat HTTPS root in the macOS System keychain: %w: %s", err, bytes.TrimSpace(output)))
	}
	if err := verifyDarwinSystemTrust(ctx, pemPath, run); err != nil {
		return trustPending(ctx, fmt.Errorf("macOS did not accept the Paperboat root for SSL trust; check system keychain or managed certificate policy: %w", err))
	}
	return recordDarwinTrustOwnership(pemPath)
}

func verifyDarwinSystemTrust(ctx context.Context, pemPath string, run darwinTrustRunner) error {
	_, err := run(ctx, "/usr/bin/security", "verify-cert", "-p", "ssl", "-c", pemPath, "-k", darwinSystemKeychain)
	return err
}

func recordDarwinTrustOwnership(pemPath string) error {
	if err := writeOwnedTrustState(pemPath+".installed", []byte("installed\n"), 0600); err != nil {
		return fmt.Errorf("record macOS root trust ownership: %w", err)
	}
	return nil
}

func removeLocalTrust(ctx context.Context, cfg Config, certificatePEM []byte) error {
	return removeDarwinLocalTrust(ctx, cfg, certificatePEM, runDarwinTrustRemoval)
}
func removeDarwinLocalTrust(ctx context.Context, cfg Config, certificatePEM []byte, run darwinTrustRunner) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	certificate, err := parseLocalTrustRoot(certificatePEM)
	if err != nil {
		return err
	}
	requested := ownedRoot{suffix: localTrustDomain(certificate), pem: certificatePEM, certificate: certificate}
	known, err := uninstallRoots(cfg.StateDir)
	if err != nil {
		return err
	}
	found := false
	for _, root := range known {
		if bytes.Equal(root.certificate.Raw, certificate.Raw) {
			found = true
			break
		}
	}
	// Interrupted renewal can retain the exact root only in its protected public
	// journal. It must still be recognized without retiring another namespace.
	if !found {
		known = append(known, requested)
	}
	return cleanupDarwinTrustEntriesWithRunner(ctx, cfg, known, []ownedRoot{requested}, false, run)
}

func cleanupHistoricalTrustExcept(ctx context.Context, cfg Config, activePEM []byte) error {
	retired, err := historicalRootsExcept(cfg.StateDir, activePEM)
	if err != nil || len(retired) == 0 {
		return err
	}
	all, err := uninstallRoots(cfg.StateDir)
	if err != nil {
		return err
	}
	return cleanupDarwinTrustEntries(ctx, cfg, all, retired, true)
}

func InstallUserTrust(context.Context, []byte) error { return nil }
func RemoveUserTrust(context.Context, []byte) error  { return nil }
func CleanupUserTrust(context.Context) error         { return nil }

func writeOwnedTrustState(path string, data []byte, mode os.FileMode) (resultErr error) {
	if existing, err := readOwnedTrustFile(path); err == nil {
		if bytes.Equal(existing, data) {
			return nil
		}
		return errors.New("Paperboat trust state conflicts with existing file; preserved")
	} else if !os.IsNotExist(err) {
		return err
	}
	//paperboat:allow-source-policy atomic-replacement owner=machineguard reason=conflicting-trust-preservation
	temporary, err := os.CreateTemp(filepath.Dir(path), ".trust-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if err = temporary.Chmod(mode); err == nil {
		_, err = temporary.Write(data)
	}
	if err == nil {
		err = temporary.Sync()
	}
	err = errors.Join(err, temporary.Close())
	if err != nil {
		return err
	}
	if existing, readErr := readOwnedTrustFile(path); readErr == nil {
		if bytes.Equal(existing, data) {
			return nil
		}
		return errors.New("Paperboat trust state changed during update; preserved")
	} else if !os.IsNotExist(readErr) {
		return readErr
	}
	//paperboat:allow-source-policy atomic-replacement owner=machineguard reason=conflicting-trust-preservation
	if err = os.Rename(temporary.Name(), path); err != nil {
		return err
	}
	return nil
}
