//go:build darwin

package machineguard

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Purge removes what the machine guard leaves after paperboatd (which runs it in-process, RunInProcess) stopped:
// owned loopback aliases, the proxy setting it replaced, owned keychain trust, the PF anchor, the control socket
// directory and its state. `pb uninstall` calls it once paperboatd stopped the guard (OpUninstall) or is down,
// before removing the install. The guard has no launch job, helper or account of its own.
func Purge(ctx context.Context) error {
	if err := requirePrivilege(); err != nil {
		return err
	}
	return purgeDarwin(ctx, darwinPurge{
		Paths: darwinPurgePaths{
			StateDir:  DefaultStateDir,
			SocketDir: filepath.Dir(DefaultSocket()),
			Anchor:    darwinAnchor,
		},
		Run:          runDarwinTrustRemoval,
		RestoreProxy: func(ctx context.Context) error { return removeLeaseProxy(ctx, DefaultStateDir) },
	})
}

type darwinPurgePaths struct {
	StateDir, SocketDir string
	Anchor              string
}

// darwinPurge carries every external effect so the purge order can be tested
// without pf or the System keychain.
type darwinPurge struct {
	Paths darwinPurgePaths
	Run   func(context.Context, string, ...string) ([]byte, error)
	// RestoreProxy puts back the system auto-proxy setting the guard replaced.
	RestoreProxy func(context.Context) error
}

func purgeDarwin(ctx context.Context, p darwinPurge) (resultErr error) {
	if ctx == nil {
		return errors.New("machine guard purge context is missing")
	}
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second) // a guard stop, then every address
	defer cancel()
	paths := p.Paths
	var result error
	if info, err := os.Lstat(paths.StateDir); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0700 {
			return errors.New("machine guard state directory is unsafe; preserved")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Installation takes this same lock. Create its protected namespace even
	// when no guard state remains, so orphan cleanup cannot race installation.
	lifecycle, err := lockGuardLifecycle(paths.StateDir)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, lifecycle.Close()) }()

	lock, err := lockStoppedGuard(ctx, paths.StateDir)
	if err != nil {
		return purgeStep("stop", err)
	}
	defer func() { resultErr = errors.Join(resultErr, lock.Close()) }()

	// Trust removal needs the retained root records, so the state directory is
	// kept whenever it fails.
	// Owned loopback aliases and the PF enable token are recorded in state.
	retirePlatformWithin(Config{StateDir: paths.StateDir}, time.Minute)
	result = errors.Join(result, purgeStep("proxy", p.RestoreProxy(ctx))) // before the check below, which refuses its journal
	result = errors.Join(result, purgeStep("addresses", darwinRetiredPlatformState(paths.StateDir)))
	roots, err := uninstallRoots(paths.StateDir)
	if err != nil {
		result = errors.Join(result, purgeStep("trust", fmt.Errorf("read machine guard trust state: %w", err)))
	} else if len(roots) > 0 {
		result = errors.Join(result, purgeStep("trust", cleanupDarwinTrustEntriesWithRunner(ctx, Config{StateDir: paths.StateDir}, roots, roots, true, p.Run)))
	}
	result = errors.Join(result, purgeStep("trust", removeBrowserDomainSelection(paths.StateDir)))

	// Full purge also retires orphaned owned roots whose protected manifests
	// were already removed by an interrupted historical cleanup. Namespace
	// retirement still uses its exact retained root records above.
	result = errors.Join(result, purgeStep("trust", purgeDarwinOrphanTrust(ctx, p.Run)))
	// Flushing the owned anchors removes the managed SSH rules and every retained deny rule.
	if _, err := p.Run(ctx, "/sbin/pfctl", "-a", paths.Anchor+darwinSSHAnchor, "-F", "all"); err != nil {
		result = errors.Join(result, purgeStep("firewall", fmt.Errorf("flush the managed SSH PF anchor: %w", err)))
	}
	if _, err := p.Run(ctx, "/sbin/pfctl", "-a", paths.Anchor, "-F", "all"); err != nil {
		result = errors.Join(result, purgeStep("firewall", fmt.Errorf("flush machine guard PF anchor: %w", err)))
	}

	result = errors.Join(result, purgeStep("files", removeOwnedPath(paths.SocketDir)))
	if result == nil {
		result = errors.Join(result, purgeStep("files", removeOwnedPath(paths.StateDir)))
	} else {
		result = errors.Join(result, fmt.Errorf("machine guard state %s retained; fix the errors above and retry", paths.StateDir))
	}
	return result
}

// purgeStepError names the purge step that failed, for the uninstall's own report (hostruntimecmd): the error text stays
// on the machine.
type purgeStepError struct {
	step  string
	cause error
}

func (e purgeStepError) Error() string     { return "machine guard " + e.step + ": " + e.cause.Error() }
func (e purgeStepError) Unwrap() error     { return e.cause }
func (e purgeStepError) PurgeStep() string { return e.step }

func purgeStep(step string, err error) error {
	if err == nil {
		return nil
	}
	return purgeStepError{step: step, cause: err}
}

// darwinRetiredPlatformState reports owned loopback aliases or a PF enable
// reference that retirePlatform could not release. retirePlatform does not return
// errors, so its leftovers are the only evidence of failure.
func darwinRetiredPlatformState(stateDir string) error {
	if err := leaseProxyLeftover(stateDir); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(stateDir, "pf-enable-token")); err == nil {
		return errors.New("machine guard PF enable reference was not released")
	}
	data, err := os.ReadFile(filepath.Join(stateDir, "aliases.json"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var aliases map[string]bool
	if err := json.Unmarshal(data, &aliases); err != nil {
		return fmt.Errorf("read owned loopback alias journal: %w", err)
	}
	if len(aliases) != 0 {
		return errors.New("machine guard loopback aliases were not removed")
	}
	return nil
}

func removeOwnedPath(path string) error {
	if err := os.RemoveAll(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func purgeDarwinOrphanTrust(ctx context.Context, run darwinTrustRunner) error {
	fingerprints, err := darwinOwnedKeychainRoots(ctx, run)
	if err != nil {
		return fmt.Errorf("inspect orphaned machine guard trust: %w", err)
	}
	for _, fingerprint := range fingerprints {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := run(ctx, "/usr/bin/security", "delete-certificate", "-Z", fingerprint, darwinSystemKeychain); err != nil {
			return fmt.Errorf("remove orphaned machine guard trust: %w", err)
		}
	}
	if len(fingerprints) == 0 {
		return nil
	}
	remaining, err := darwinOwnedKeychainRoots(ctx, run)
	if err != nil {
		return err
	}
	if len(remaining) != 0 {
		return errors.New("owned machine guard root certificates remain in the System keychain")
	}
	return nil
}

func darwinOwnedKeychainRoots(ctx context.Context, run darwinTrustRunner) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	output, err := run(ctx, "/usr/bin/security", "find-certificate", "-a", "-p", "-c", "Paperboat Local Root CA", darwinSystemKeychain)
	if err != nil {
		return nil, err
	}
	if len(output) > 4<<20 {
		return nil, errors.New("machine guard root certificate inventory exceeds its bound")
	}
	found := map[string]bool{}
	for len(bytes.TrimSpace(output)) > 0 {
		block, rest := pem.Decode(output)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Bytes) > 32<<10 {
			return nil, errors.New("invalid System keychain certificate inventory")
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return nil, errors.New("invalid System keychain certificate")
		}
		if _, err := parseLocalTrustRoot(pem.EncodeToMemory(block)); err == nil {
			digest := sha1.Sum(block.Bytes)
			found[strings.ToUpper(hex.EncodeToString(digest[:]))] = true
			if len(found) > 128 {
				return nil, errors.New("machine guard root certificate inventory exceeds its bound")
			}
		}
		output = rest
	}
	fingerprints := make([]string, 0, len(found))
	for fingerprint := range found {
		fingerprints = append(fingerprints, fingerprint)
	}
	sort.Strings(fingerprints)
	return fingerprints, nil
}
