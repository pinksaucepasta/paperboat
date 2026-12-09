package rootupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

var (
	// ErrInvalidSupplied: the supplied file is not a pb build this computer can install (not a trusted regular file,
	// too large, wrong executable format, no valid signature, no valid version). The installed binary is untouched.
	ErrInvalidSupplied = errors.New("the supplied file is not a valid pb build for this computer")
	// ErrNotNewer: the supplied build reports the running version, or an older release; force installs it anyway.
	ErrNotNewer = errors.New("the supplied build is not newer than the running version")
)

// ApplySupplied is `pb update --from <file>` (root or administrator only): install the pb build at path, or the
// official release in the .pb-update bundle at path (stageBundle), through the same install path, rollback and
// stability window as every update. path must be absolute.
//
// Known limits. On Linux and macOS the native signature check is weak (Linux has none, macOS accepts an ad-hoc
// signature), so root custody of the file (owner, mode, root-held directories above it, no access list, one name)
// is the only protection there; no TUF-signed digest vouches for a supplied build. Force therefore matters only on
// Windows, where it skips Authenticode. A supplied build that crashes before the early-start counter runs is not
// rolled back automatically.
func ApplySupplied(ctx context.Context, path string, force bool) (json.RawMessage, error) {
	updater := current.Load()
	if updater == nil {
		return nil, ErrNotRunning
	}
	return updater.ApplySupplied(ctx, path, force)
}

// ApplySupplied installs the supplied build. The file is never trusted as bytes: it is opened without following a
// link, checked on that same handle (regular, bounded, owned by root or an administrator) and copied beside the
// installed binary; the copy is verified like a release (executable format always; native OS signature unless
// force) and run once for the version it reports, which is the version recorded. A build that reports the running
// version, or an older release, is refused unless force. Force never skips the format or the version check. Like Now
// it skips the automatic gates (eligibility, maintenance window, busy wait). On success paperboatd restarts shortly
// after the answer is returned.
func (u *Updater) ApplySupplied(ctx context.Context, path string, force bool) (json.RawMessage, error) {
	if err := u.deps.Supported(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, manualTimeout)
	defer cancel()
	if err := ensureStateDir(statedir.UpdateDir()); err != nil {
		return nil, err
	}
	outcome, err := u.install("", func(binary string) (candidate, error) {
		if strings.EqualFold(filepath.Ext(path), bundleExtension) {
			return u.stageBundle(ctx, path, force, filepath.Dir(binary))
		}
		return u.stageSupplied(ctx, path, force, filepath.Dir(binary))
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(outcome)
}

// withoutPath drops the file name an operating-system error carries ("open /x/y: …"): what reaches last.json, which
// every local account can read, must not name the administrator's path.
func withoutPath(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}

func (u *Updater) stageSupplied(ctx context.Context, path string, force bool, dir string) (candidate, error) {
	staged, digest, err := copySupplied(ctx, path, dir)
	if err != nil {
		return candidate{}, err
	}
	version, err := u.verifySupplied(ctx, staged, digest, force)
	if err != nil {
		os.Remove(staged)
		return candidate{}, err
	}
	return candidate{staged: staged, version: version, sha256: digest, source: sourceSupplied}, nil
}

// copySupplied copies the file at path into a staging file in dir from the one handle it checked.
func copySupplied(ctx context.Context, path, dir string) (string, string, error) {
	if !filepath.IsAbs(path) {
		return "", "", fmt.Errorf("%w: the path is not absolute", ErrInvalidSupplied)
	}
	file, err := openSupplied(path)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrInvalidSupplied, withoutPath(err))
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrInvalidSupplied, withoutPath(err))
	}
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > maxBinaryBytes {
		return "", "", fmt.Errorf("%w: it is not a regular file of 1 byte to %d MiB", ErrInvalidSupplied, maxBinaryBytes>>20)
	}
	staged, _, digest, err := writeTemp(dir, stagePattern, contextReader{ctx: ctx, reader: file}, maxBinaryBytes)
	switch {
	case ctx.Err() != nil && err != nil:
		return "", "", ctx.Err()
	case errors.Is(err, errTooLarge):
		return "", "", fmt.Errorf("%w: it grew while it was copied", ErrInvalidSupplied)
	case err != nil:
		return "", "", fmt.Errorf("staging the supplied file in %s: %w", dir, err)
	}
	return staged, digest, nil
}

// verifySupplied checks the staged copy only and returns the version it reports: executable format, then the native
// signature (skipped by force, logged), then the version, then the not-newer rule.
func (u *Updater) verifySupplied(ctx context.Context, staged, digest string, force bool) (string, error) {
	if err := u.deps.Validate(staged, runtime.GOOS, runtime.GOARCH); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidSupplied, err)
	}
	if force {
		u.deps.Log.Warn("forced update from a supplied file: its native signature is not checked", "sha256", digest)
	} else if err := u.deps.Verify(ctx, staged, Release{Platform: runtime.GOOS, Architecture: runtime.GOARCH, AuthenticodeSigned: true}); err != nil {
		return "", fmt.Errorf("%w: its signature is not valid (force installs an unsigned build): %w", ErrInvalidSupplied, err)
	}
	version, err := u.deps.VersionOf(ctx, staged)
	if err != nil {
		return "", err
	}
	if !validLabel(version) {
		return "", fmt.Errorf("%w: it does not report a valid version", ErrInvalidSupplied)
	}
	// Only two release versions have an order; a build label (dev-ab12cd3) is only compared for equality.
	if !force && (version == u.deps.Version || validVersion(version) && validVersion(u.deps.Version) && compareVersion(version, u.deps.Version) <= 0) {
		return "", fmt.Errorf("%w: it is %s and %s runs", ErrNotNewer, version, u.deps.Version)
	}
	return version, nil
}
