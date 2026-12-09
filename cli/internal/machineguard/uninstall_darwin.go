//go:build darwin

package machineguard

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
)

func cleanupHistoricalTrust(ctx context.Context, cfg Config) error {
	roots, err := uninstallRoots(cfg.StateDir)
	if err != nil {
		return err
	}
	if err := cleanupDarwinOwnedTrust(ctx, cfg, roots); err != nil {
		return err
	}
	return removeBrowserDomainSelection(cfg.StateDir)
}

func cleanupDarwinOwnedTrust(ctx context.Context, cfg Config, roots []ownedRoot) error {
	return cleanupDarwinTrustEntries(ctx, cfg, roots, roots, true)
}

func runDarwinTrustRemoval(ctx context.Context, name string, args ...string) ([]byte, error) {
	if len(args) > 0 && args[0] == "find-certificate" {
		command := exec.CommandContext(ctx, name, args...)
		output, err := command.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := command.Start(); err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(output, (4<<20)+1))
		if readErr != nil || len(body) > 4<<20 {
			killErr := command.Process.Kill()
			waitErr := command.Wait()
			return nil, errors.Join(errors.New("System keychain certificate inventory exceeds its bound or could not be read"), readErr, killErr, waitErr)
		}
		return body, command.Wait()
	}
	return darwinRun(ctx, "", name, args...)
}
func cleanupDarwinTrustEntries(ctx context.Context, cfg Config, knownRoots, removeRoots []ownedRoot, removeState bool) error {
	return cleanupDarwinTrustEntriesWithRunner(ctx, cfg, knownRoots, removeRoots, removeState, runDarwinTrustRemoval)
}
func cleanupDarwinTrustEntriesWithRunner(ctx context.Context, cfg Config, knownRoots, removeRoots []ownedRoot, removeState bool, run darwinTrustRunner) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	trustDirectory := filepath.Join(cfg.StateDir, "trusted-ca")
	info, err := os.Lstat(trustDirectory)
	if os.IsNotExist(err) {
		if removeState {
			return removeOwnedRootState(removeRoots)
		}
		return nil
	} else if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("unsafe machine guard trust directory; preserved")
	}
	if err = protectedDirectory(trustDirectory, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(trustDirectory)
	if err != nil {
		return err
	}
	allowed := map[string]bool{}
	for _, root := range knownRoots {
		digest := sha256.Sum256(root.certificate.Raw)
		stem := hex.EncodeToString(digest[:]) + ".pem"
		allowed[stem] = true
		allowed[stem+".installed"] = true
	}
	for _, entry := range entries {
		if !allowed[entry.Name()] {
			return fmt.Errorf("unexpected machine guard trust manifest %q; preserved", entry.Name())
		}
	}
	for _, root := range knownRoots {
		if err := ctx.Err(); err != nil {
			return err
		}
		digest := sha256.Sum256(root.certificate.Raw)
		stem := hex.EncodeToString(digest[:]) + ".pem"
		pemPath := filepath.Join(trustDirectory, stem)
		receiptPath := pemPath + ".installed"
		manifestPEM, pemErr := readOwnedTrustFile(pemPath)
		receipt, receiptErr := readOwnedTrustFile(receiptPath)
		if pemErr != nil && !os.IsNotExist(pemErr) {
			return pemErr
		}
		if receiptErr != nil && !os.IsNotExist(receiptErr) {
			return receiptErr
		}
		if manifestPEM != nil {
			block, rest := pem.Decode(manifestPEM)
			if block == nil || block.Type != "CERTIFICATE" || len(strings.TrimSpace(string(rest))) != 0 || !bytes.Equal(block.Bytes, root.certificate.Raw) || !bytes.Equal(manifestPEM, root.pem) {
				return errors.New("machine guard trust manifest does not match retained root; preserved")
			}
		}
		if receipt != nil && string(receipt) != "installed\n" {
			return errors.New("machine guard trust receipt is invalid; preserved")
		}
	}
	for _, root := range removeRoots {
		if err := ctx.Err(); err != nil {
			return err
		}
		digest := sha256.Sum256(root.certificate.Raw)
		stem := hex.EncodeToString(digest[:]) + ".pem"
		pemPath := filepath.Join(trustDirectory, stem)
		receiptPath := pemPath + ".installed"
		output, err := run(ctx, "/usr/bin/security", "find-certificate", "-a", "-Z", darwinSystemKeychain)
		if err != nil {
			return err
		}
		sha1Digest := sha1.Sum(root.certificate.Raw)
		fingerprint := strings.ToUpper(hex.EncodeToString(sha1Digest[:]))
		if darwinHasCertificateFingerprint(string(output), fingerprint) {
			if _, err = run(ctx, "/usr/bin/security", "delete-certificate", "-Z", fingerprint, darwinSystemKeychain); err != nil {
				return err
			}
		}
		for _, path := range []string{receiptPath, pemPath} {
			if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	if removeState && len(removeRoots) > 0 {
		if err = removeOwnedRootState(removeRoots); err != nil {
			return err
		}
	}
	remaining, err := os.ReadDir(trustDirectory)
	if err == nil && len(remaining) == 0 {
		if err = os.Remove(trustDirectory); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func readOwnedTrustFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return nil, errors.New("unsafe machine guard trust manifest; preserved")
	}
	return os.ReadFile(path)
}

func darwinHasCertificateFingerprint(output, fingerprint string) bool {
	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(strings.ToLower(line), "sha-1 hash:") {
			continue
		}
		value := strings.TrimSpace(strings.SplitN(line, ":", 2)[1])
		value = strings.TrimPrefix(strings.ToUpper(value), "0X")
		if value == fingerprint {
			return true
		}
	}
	return false
}
