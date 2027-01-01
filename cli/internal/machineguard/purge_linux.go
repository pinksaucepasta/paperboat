//go:build linux

package machineguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
)

// Purge removes what the machine guard leaves on the machine after paperboatd (which runs it in-process,
// RunInProcess) stopped: its owned browser trust, the local access domain selection, the default-deny nft table,
// the control socket directory and its state. `pb uninstall` calls it once paperboatd stopped the guard
// (OpUninstall) or is down, before removing the install. There are no guard units to stop: the guard has no service
// of its own.
func Purge(ctx context.Context) error {
	if err := requirePrivilege(); err != nil {
		return err
	}
	return purgeLinux(ctx, linuxPurge{
		StateDir:   DefaultStateDir,
		RuntimeDir: filepath.Dir(DefaultSocket()),
		TrustDir:   "/usr/local/share/ca-certificates",
		SweepDirs:  []string{"/usr/local/share/ca-certificates", "/etc/ssl/certs"},

		RemovePolicy: privateproxyconfig.RemoveBrowserPolicy,
		Run:          runGuardPurgeCommand,
	})
}

// linuxPurge carries every external effect so the purge order can be tested against temporary roots.
type linuxPurge struct {
	StateDir   string
	RuntimeDir string
	TrustDir   string
	// SweepDirs are searched for owned trust files whose records are gone.
	SweepDirs []string
	// RemovePolicy takes the exit node's setting from the browsers.
	RemovePolicy func() error
	Run          func(context.Context, string, ...string) ([]byte, error)
}

func purgeLinux(ctx context.Context, p linuxPurge) error {
	var result error
	if _, err := os.Stat(p.StateDir); err == nil {
		lifecycle, lockErr := lockGuardLifecycle(p.StateDir)
		if lockErr != nil {
			return lockErr
		}
		defer lifecycle.Close()
		// A guard still serving (paperboatd up) keeps its rules and trust: removing them under it fails open.
		running, err := lockStoppedGuard(ctx, p.StateDir)
		if err != nil {
			return err
		}
		defer running.Close()
		roots, err := uninstallRoots(p.StateDir)
		if err == nil {
			err = removeLinuxOwnedTrust(ctx, roots, p.TrustDir, p.Run)
		}
		result = errors.Join(result, err, removeBrowserDomainSelection(p.StateDir))
	} else if !os.IsNotExist(err) {
		result = errors.Join(result, err)
	}
	if p.RemovePolicy != nil {
		result = errors.Join(result, p.RemovePolicy())
	}
	// The default-deny table outlives a stopped guard by design (no gap at a restart); a purge removes it.
	if _, err := p.Run(ctx, "nft", "list", "table", "inet", guardTable); err == nil {
		if output, err := p.Run(ctx, "nft", "delete", "table", "inet", guardTable); err != nil {
			result = errors.Join(result, fmt.Errorf("remove the guard's nft table: %w: %s", err, output))
		}
	}
	// Owned trust files whose records are gone (damaged or removed state) are still the guard's by name.
	swept := false
	for _, directory := range p.SweepDirs {
		matches, _ := filepath.Glob(filepath.Join(directory, "paperboat-machineguard-*"))
		for _, path := range matches {
			swept = true
			result = errors.Join(result, removeOwnedPath(path))
		}
	}
	if swept {
		if output, err := p.Run(ctx, "update-ca-certificates", "--fresh"); err != nil {
			result = errors.Join(result, fmt.Errorf("update system certificate trust: %w: %s", err, output))
		}
	}
	if p.RuntimeDir != "" {
		result = errors.Join(result, removeOwnedPath(p.RuntimeDir))
	}
	// State is the resumable record: removed only when every earlier step succeeded, so a retry still sees it.
	if result == nil {
		return removeOwnedPath(p.StateDir)
	}
	return errors.Join(result, fmt.Errorf("machine guard state %s retained; fix the errors above and retry", p.StateDir))
}

func removeOwnedPath(path string) error {
	if err := os.RemoveAll(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func runGuardPurgeCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func removeLinuxOwnedTrust(ctx context.Context, roots []ownedRoot, trust string, run func(context.Context, string, ...string) ([]byte, error)) error {
	return removeLinuxTrustFiles(ctx, roots, trust, true, run)
}

func removeLinuxTrustFiles(ctx context.Context, roots []ownedRoot, trust string, removeState bool, run func(context.Context, string, ...string) ([]byte, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, root := range roots {
		path := linuxOwnedTrustPath(trust, root.suffix)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
			return errors.New("unsafe owned trust certificate")
		}
		actual, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(actual, root.pem) {
			return errors.New("trust certificate ownership conflict; foreign material preserved")
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	if len(roots) == 0 {
		return nil
	}
	if output, err := run(ctx, "update-ca-certificates"); err != nil {
		return fmt.Errorf("update system certificate trust after removing owned roots: %w: %s", err, output)
	}
	if removeState {
		return removeOwnedRootState(roots)
	}
	return nil
}
