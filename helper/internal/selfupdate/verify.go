// Package selfupdate lets pbh update itself when an operator presses Update: the self-host bundle is verified
// against the same signed TUF metadata pb's own updates use (the embedded root in shared/tufroot) before anything
// on the host changes.
package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/theupdateframework/go-tuf/v2/metadata"
	"github.com/theupdateframework/go-tuf/v2/metadata/config"
	"github.com/theupdateframework/go-tuf/v2/metadata/updater"
)

// ErrSignature means the bundle is not the one the signed release metadata names (or the metadata does not verify).
var ErrSignature = errors.New("the self-host release does not match its signed release metadata")

// ErrFetch means the signed release metadata could not be downloaded, so nothing was verified.
var ErrFetch = errors.New("could not download the signed release metadata; check this machine's network and try again")

// ErrWithdrawn means the signed release metadata says that the version must not be installed any more.
var ErrWithdrawn = errors.New("this version was withdrawn")

// TargetName is the TUF target of the self-host bundle for one version and Linux architecture.
func TargetName(version, arch string) string {
	return "selfhost/" + version + "/" + releaseindex.SelfhostAsset(arch)
}

// Verify checks bundle (a local file) against the TUF target for version and arch in the repository at
// repositoryURL (…/tuf), whose metadata is trusted from root. cacheDir keeps the client's metadata between runs.
func Verify(ctx context.Context, repositoryURL string, root []byte, cacheDir, version, arch, channel, bundle string, client *http.Client) error {
	signed, err := Target(ctx, repositoryURL, root, cacheDir, version, arch, channel, client)
	if err != nil {
		return err
	}
	file, err := os.Open(bundle)
	if err != nil {
		return err
	}
	defer file.Close()
	digest := sha256.New()
	length, err := io.Copy(digest, io.LimitReader(file, signed.Length+1))
	if err != nil {
		return err
	}
	if length != signed.Length || hex.EncodeToString(digest.Sum(nil)) != signed.SHA256 {
		return fmt.Errorf("%w: length or sha256 differs", ErrSignature)
	}
	return nil
}

// refreshed is the TUF client with fresh signed metadata from repositoryURL, trusted from root.
func refreshed(ctx context.Context, repositoryURL string, root []byte, cacheDir string, client *http.Client) (*updater.Updater, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg, err := config.New(strings.TrimRight(repositoryURL, "/")+"/metadata/", root)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSignature, err)
	}
	cfg.LocalMetadataDir, cfg.LocalTargetsDir = filepath.Join(cacheDir, "metadata"), filepath.Join(cacheDir, "targets")
	cfg.PrefixTargetsWithHash = true
	cfg.MaxRootRotations, cfg.RootMaxLength, cfg.TimestampMaxLength, cfg.SnapshotMaxLength, cfg.TargetsMaxLength = 32, 128<<10, 64<<10, 256<<10, 512<<10
	for _, dir := range []string{cfg.LocalMetadataDir, cfg.LocalTargetsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	if client != nil {
		if err := cfg.SetDefaultFetcherHTTPClient(client); err != nil {
			return nil, err
		}
	}
	tuf, err := updater.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSignature, err)
	}
	if err := tuf.Refresh(); err != nil {
		var network net.Error
		var status *metadata.ErrDownloadHTTP
		if errors.As(err, &network) || errors.As(err, &status) {
			return nil, fmt.Errorf("%w: %w", ErrFetch, err)
		}
		return nil, fmt.Errorf("%w: refresh signed metadata: %w", ErrSignature, err)
	}
	return tuf, nil
}

// permitted refuses a version that the signed list withdrew. pb's own targets say it, for pb and pbh alike: both are one release.
func permitted(signed map[string]*metadata.TargetFiles, version, arch string) error {
	for _, channel := range []string{releaseindex.ChannelStable, releaseindex.ChannelNext} {
		info := signed[releaseindex.TargetPath(channel, "linux", arch)]
		if info == nil {
			continue
		}
		var custom struct {
			Index releaseindex.Index `json:"release_index"`
		}
		if info.Custom == nil || json.Unmarshal(*info.Custom, &custom) != nil {
			return fmt.Errorf("%w: the list of withdrawn versions cannot be read", ErrSignature)
		}
		if !custom.Index.Permits(version) {
			return fmt.Errorf("%w: %s; use another version", ErrWithdrawn, version)
		}
	}
	return nil
}

// Permitted reports, from fresh signed metadata, whether version may be installed: ErrWithdrawn when it may not.
func Permitted(ctx context.Context, repositoryURL string, root []byte, cacheDir, version, arch string, client *http.Client) error {
	tuf, err := refreshed(ctx, repositoryURL, root, cacheDir, client)
	if err != nil {
		return err
	}
	return permitted(tuf.GetTopLevelTargets(), version, arch)
}

// Target refreshes the signed metadata and returns the bundle it names for version: where its bytes are (a GitHub release),
// their length and their sha256; Verify checks them. The newest bundle of a channel is a target of its own; every stable
// version, however old, is in that version's signed file (releaseindex.VersionTargetPath).
func Target(ctx context.Context, repositoryURL string, root []byte, cacheDir, version, arch, channel string, client *http.Client) (releaseindex.VersionAsset, error) {
	tuf, err := refreshed(ctx, repositoryURL, root, cacheDir, client)
	if err != nil {
		return releaseindex.VersionAsset{}, err
	}
	name := TargetName(version, arch)
	signed := tuf.GetTopLevelTargets()
	if err := permitted(signed, version, arch); err != nil {
		return releaseindex.VersionAsset{}, err
	}
	if signed[name] == nil {
		if info := signed[releaseindex.VersionTargetPath(version)]; info != nil && info.Custom != nil {
			release, err := releaseindex.FetchVersion(ctx, client, version, *info.Custom, info.Length, info.Hashes["sha256"])
			if err != nil {
				return releaseindex.VersionAsset{}, err
			}
			bundle, ok := release.Assets[releaseindex.SelfhostAsset(arch)]
			if !ok {
				return releaseindex.VersionAsset{}, fmt.Errorf("%w: release %s has no bundle for linux-%s", ErrSignature, version, arch)
			}
			return bundle, nil
		}
		if channel == releaseindex.ChannelNext {
			name = releaseindex.NextPrefix + name // the next channel also installs the next channel's bundle
		}
	}
	info := signed[name]
	if info == nil || len(info.Hashes["sha256"]) != sha256.Size {
		return releaseindex.VersionAsset{}, fmt.Errorf("%w: %s is not a signed target", ErrSignature, name)
	}
	var custom struct {
		Repository string `json:"repository"`
		URL        string `json:"url"`
	}
	if info.Custom == nil || json.Unmarshal(*info.Custom, &custom) != nil || !releaseindex.ValidDownloadURL(custom.URL, custom.Repository, "selfhost-"+version, path.Base(TargetName(version, arch))) {
		return releaseindex.VersionAsset{}, fmt.Errorf("%w: %s names no valid release download URL", ErrSignature, name)
	}
	return releaseindex.VersionAsset{URL: custom.URL, SHA256: hex.EncodeToString(info.Hashes["sha256"]), Length: info.Length}, nil
}

// Latest is the newest self-host version the signed metadata carries a bundle for on arch in channel: stable, or for next the
// newer of stable and next. A withdrawn version is passed over for the one before it.
func Latest(ctx context.Context, repositoryURL string, root []byte, cacheDir, arch, channel string, client *http.Client) (string, error) {
	tuf, err := refreshed(ctx, repositoryURL, root, cacheDir, client)
	if err != nil {
		return "", err
	}
	latest, signed := "", tuf.GetTopLevelTargets()
	for name := range signed {
		if channel == releaseindex.ChannelNext {
			name = strings.TrimPrefix(name, releaseindex.NextPrefix)
		}
		version := strings.TrimPrefix(name, "selfhost/")
		version = strings.TrimSuffix(version, "/paperboat-selfhost-linux-"+arch+".tar.gz")
		if kept, ok := releaseindex.VersionFromTargetPath(name); ok {
			version = kept
		} else if version == name || !releaseindex.IsVersion(version) {
			continue
		}
		if latest != "" && !Newer(version, latest) {
			continue
		}
		if err := permitted(signed, version, arch); err == nil {
			latest = version
		} else if !errors.Is(err, ErrWithdrawn) {
			return "", err
		}
	}
	if latest == "" {
		return "", fmt.Errorf("%w: no self-host release is signed for linux-%s", ErrSignature, arch)
	}
	return latest, nil
}

// Newer reports whether release version a (YYYY.MM.DD.N) is newer than b. A version that is not a release
// version (a development build) is never newer and never older-than anything: callers decide.
func Newer(a, b string) bool {
	x, y := versionParts(a), versionParts(b)
	if x == nil || y == nil {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func versionParts(version string) []int {
	fields := strings.Split(version, ".")
	if len(fields) != 4 {
		return nil
	}
	parts := make([]int, 4)
	for i, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 {
			return nil
		}
		parts[i] = n
	}
	return parts
}
