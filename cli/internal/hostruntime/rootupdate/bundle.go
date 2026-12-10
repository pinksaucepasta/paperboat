package rootupdate

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
)

// maxBundleBytes bounds a .pb-update file: the largest pb (maxBinaryBytes) and its signed metadata (bootstrap's own
// limit is 512 MiB + 6 MiB + 64 KiB).
const maxBundleBytes = maxBinaryBytes + 8<<20

// bundleExtension marks an official offline update bundle (`pb update bundle`).
const bundleExtension = ".pb-update"

// ErrReleaseWithdrawn means the bundle's own signed rollout no longer offers its release (paused, quarantined or revoked).
var ErrReleaseWithdrawn = fmt.Errorf("%w: its publisher paused, quarantined or revoked this release, so it will not be installed; a newer release will install normally", ErrInvalidRelease)

// importBundle authenticates a bundle from its own signed proof (bootstrap.ImportUpdateBundle); tests replace it.
var importBundle = bootstrap.ImportUpdateBundle

// stageBundle is `pb update --from <file.pb-update>`: the official release an offline bundle carries. Its signed proof
// is checked against this machine's own TUF state and floors, under the apply lock, with no network
// (bootstrap.ImportUpdateBundle binds the artifact to the signed length and digest); the artifact is then staged and
// verified exactly like a download (stage: length, digest, format, native signature; requireVersion). A release its
// signed index withdraws (Index.AvailableForNewInstall: paused, quarantined, revoked) is refused. force installs a
// release that is not newer; it never skips a check. Recorded as a release (source ""): a rollback marks it bad.
func (u *Updater) stageBundle(ctx context.Context, path string, force bool, dir string) (candidate, error) {
	repository, err := buildinfo.ReleaseRepository()
	if err != nil {
		return candidate{}, ErrNoSource
	}
	// A supplied build's custody and deadline (snapshotSupplied) give a private local copy in update/supplied, which
	// nothing else removes: a reader still stuck after an earlier deadline owns its copy there until it returns. The
	// import and the checks below read only this copy, never the supplied name.
	copies := updatePath(suppliedName)
	if err := ensureStateDir(copies); err != nil {
		return candidate{}, err
	}
	copied, _, err := u.snapshotSupplied(ctx, path, copies, maxBundleBytes)
	if err != nil {
		return candidate{}, err
	}
	defer os.Remove(copied)
	state := filepath.Join(updatePath(tufName), "index") // the online index's state: one set of floors
	// The bundle is unpacked in a private folder of the update state, never beside the binary: the import secures its
	// destination (0700 on Unix, a SYSTEM-only access list on Windows), which would lock users out of pb's folder.
	unpacked := filepath.Join(updatePath(tufName), "bundle")
	for _, dir := range []string{state, unpacked} {
		if err := ensureStateDir(dir); err != nil {
			return candidate{}, err
		}
	}
	defer os.RemoveAll(unpacked)
	verified, err := importBundle(ctx, repository, state, copied, unpacked, u.now())
	if err != nil {
		if made, other := bundleMadeForOtherOS(copied, runtime.GOOS); other {
			return candidate{}, fmt.Errorf("%w: this .pb-update bundle was made on %s and this machine is %s; run `pb update bundle` on a %s machine", ErrInvalidSupplied, made, runtime.GOOS, runtime.GOOS)
		}
		return candidate{}, fmt.Errorf("%w: its signed proof does not verify: %w", ErrInvalidSupplied, withoutPath(err))
	}
	// The signed global stops first (the rule online updates apply), so a withdrawn release is refused as withdrawn.
	if !verified.Index.AvailableForNewInstall(u.now()) {
		return candidate{}, ErrReleaseWithdrawn
	}
	release, ok := releaseFromIndex(verified.Index)
	if !ok || validRelease(release) != nil {
		return candidate{}, ErrInvalidRelease
	}
	if !activeVersionPermitted(verified.Index, release.Version) {
		return candidate{}, ErrReleaseWithdrawn
	}
	if !force && (release.Version == u.deps.Version || validVersion(u.deps.Version) && compareVersion(release.Version, u.deps.Version) <= 0) {
		return candidate{}, fmt.Errorf("%w: it is %s and %s runs", ErrNotNewer, release.Version, u.deps.Version)
	}
	staged, err := u.stage(ctx, func() (io.ReadCloser, error) { return os.Open(verified.ArtifactPath) }, release, dir)
	if err != nil {
		return candidate{}, err
	}
	if err := u.requireVersion(ctx, staged, release.Version); err != nil {
		os.Remove(staged)
		return candidate{}, err
	}
	return candidate{staged: staged, version: release.Version, sha256: release.SHA256}, nil
}

// bundleMadeForOtherOS tells from the file magic of the executable inside a bundle (which records no platform) that it
// was made on another OS than current, so the refusal can say so. It reads the private copy (snapshotSupplied). A
// bundle it cannot read, or an executable of an
// unknown kind, is left to the signature checks.
func bundleMadeForOtherOS(path, current string) (made string, other bool) {
	file, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer file.Close()
	archive := tar.NewReader(io.LimitReader(file, maxBundleBytes))
	for {
		header, err := archive.Next()
		if err != nil {
			return "", false
		}
		if strings.HasPrefix(header.Name, "metadata/") {
			continue
		}
		magic := make([]byte, 4)
		if _, err := io.ReadFull(archive, magic); err != nil {
			return "", false
		}
		switch {
		case bytes.Equal(magic, []byte("\x7fELF")):
			made = "linux"
		case bytes.Equal(magic, []byte{0xcf, 0xfa, 0xed, 0xfe}), bytes.Equal(magic, []byte{0xca, 0xfe, 0xba, 0xbe}):
			made = "darwin"
		case bytes.Equal(magic[:2], []byte("MZ")):
			made = "windows"
		default:
			return "", false
		}
		return made, made != current
	}
}
