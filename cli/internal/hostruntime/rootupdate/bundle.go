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

// bundleExtension marks an official offline update bundle (`pb update bundle`).
const bundleExtension = ".pb-update"

// ErrReleaseWithdrawn: the bundle's own signed rollout no longer offers its release (paused, quarantined or revoked).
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
	// A supplied build's custody first (openSupplied: clean absolute path, no link, root-held folders, owner, mode),
	// on a handle opened without blocking: a pipe or device is refused here, and the import that opens the name again
	// finds the same regular file, as only root can change those folders.
	file, err := openSupplied(path)
	if err != nil {
		return candidate{}, fmt.Errorf("%w: %w", ErrInvalidSupplied, withoutPath(err))
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return candidate{}, fmt.Errorf("%w: it is not a regular file", ErrInvalidSupplied)
	}
	repository, err := buildinfo.ReleaseRepository()
	if err != nil {
		return candidate{}, ErrNoSource
	}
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
	verified, err := importBundle(ctx, repository, state, path, unpacked, u.now())
	if err != nil {
		if made, other := bundleMadeForOtherOS(file, runtime.GOOS); other {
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
// was made on another OS than current, so the refusal can say so. It reads the custody-checked handle, never the name
// again. A bundle it cannot read, or an executable of an
// unknown kind, is left to the signature checks.
func bundleMadeForOtherOS(bundle io.ReaderAt, current string) (made string, other bool) {
	archive := tar.NewReader(io.NewSectionReader(bundle, 0, maxBinaryBytes+(8<<20)))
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
