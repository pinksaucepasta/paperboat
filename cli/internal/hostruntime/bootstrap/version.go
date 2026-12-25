package bootstrap

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/tufroot"
	"github.com/theupdateframework/go-tuf/v2/metadata/updater"
)

var (
	// ErrVersionUnknown: our signed list names no such version.
	ErrVersionUnknown = errors.New("this version of pb does not exist")
	// ErrVersionNotStable: the version is signed, but not for everybody yet.
	ErrVersionNotStable = errors.New("this version of pb is not released for everybody yet")
)

// VerifiedVersion is one version of pb as our signed list names it.
type VerifiedVersion struct {
	// Index is the newest release of this machine's channel: it carries the withdrawn versions, and the rollout of its own.
	Index releaseindex.Index
	// Asset is this platform's pb of the version.
	Asset releaseindex.VersionAsset
	// DataFormat is the version's saved-data format, 0 when its own signed file was not read.
	DataFormat int
}

// FetchVerifiedVersion finds exactly version in our signed list. The caller names a version, never a file, an address or a
// digest: those come from what we signed. listed also reads the version's own file when the channel's index names the version.
func FetchVerifiedVersion(ctx context.Context, repositoryURL, stateDirectory, version string, listed bool, httpClient *http.Client, now time.Time) (VerifiedVersion, error) {
	return fetchVerifiedVersion(ctx, repositoryURL, stateDirectory, version, listed, httpClient, now, tufroot.TrustedRoot, runtime.GOOS, runtime.GOARCH)
}

func fetchVerifiedVersion(ctx context.Context, repositoryURL, stateDirectory, version string, listed bool, httpClient *http.Client, now time.Time, root []byte, platform, architecture string) (VerifiedVersion, error) {
	if !releaseindex.IsVersion(version) {
		return VerifiedVersion{}, ErrVersionUnknown
	}
	client, index, err := openVerifiedList(ctx, repositoryURL, stateDirectory, httpClient, now, root, platform, architecture)
	if err != nil {
		return VerifiedVersion{}, err
	}
	found := VerifiedVersion{Index: index}
	current := index.Version == version
	if current {
		target, ok := index.Component("pb")
		if !ok {
			return VerifiedVersion{}, ErrArtifactMismatch
		}
		found.Asset = releaseindex.VersionAsset{URL: target.DownloadURL, SHA256: target.SHA256, Length: target.Length, AuthenticodeSigned: target.AuthenticodeSigned}
	}
	info, signed := client.GetTopLevelTargets()[releaseindex.VersionTargetPath(version)]
	switch {
	case current && (!listed || !signed):
		return found, nil
	case !signed && signedNextVersion(client, platform, architecture) == version:
		return VerifiedVersion{}, ErrVersionNotStable
	case !signed:
		return VerifiedVersion{}, ErrVersionUnknown
	case info == nil || info.Custom == nil:
		return VerifiedVersion{}, ErrArtifactMismatch
	}
	list, err := releaseindex.FetchVersion(ctx, secureArtifactHTTPClient(httpClient, parsedOrigin(repositoryURL)), version, *info.Custom, info.Length, info.Hashes["sha256"])
	if err != nil {
		return VerifiedVersion{}, err
	}
	asset, ok := list.Assets[releaseindex.AssetName(platform, architecture)]
	if !ok {
		return VerifiedVersion{}, ErrReleasePlatformUnpublished
	}
	if current && asset != found.Asset {
		return VerifiedVersion{}, ErrArtifactMismatch // two signed statements about one version must agree
	}
	found.Asset, found.DataFormat = asset, list.DataFormat
	return found, nil
}

// openVerifiedList refreshes the signed list, under the state directory's lock, and reads the channel's index from it.
func openVerifiedList(ctx context.Context, repositoryURL, stateDirectory string, httpClient *http.Client, now time.Time, root []byte, platform, architecture string) (*updater.Updater, releaseindex.Index, error) {
	if err := checkRepositoryRequest(repositoryURL, stateDirectory, platform, architecture); err != nil {
		return nil, releaseindex.Index{}, err
	}
	if err := secureDirectory(stateDirectory); err != nil {
		return nil, releaseindex.Index{}, err
	}
	unlock, err := lockArtifactState(ctx, stateDirectory)
	if err != nil {
		return nil, releaseindex.Index{}, err
	}
	defer unlock()
	client, err := newArtifactVerifier(ctx, repositoryURL, stateDirectory, root, httpClient, nil)
	if err != nil {
		return nil, releaseindex.Index{}, err
	}
	if err := refreshArtifactVerifier(client, stateDirectory); err != nil {
		return nil, releaseindex.Index{}, err
	}
	index, err := verifiedIndex(client, now, platform, architecture)
	return client, index, err
}

// signedNextVersion is the version the signed next target carries. It only words a refusal; nothing is installed from it.
func signedNextVersion(client *updater.Updater, platform, architecture string) string {
	info := client.GetTopLevelTargets()[releaseindex.TargetPath(releaseindex.ChannelNext, platform, architecture)]
	if info == nil || info.Custom == nil {
		return ""
	}
	var custom struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(*info.Custom, &custom)
	return custom.Version
}

// DownloadVerifiedVersion downloads found's pb into directory and accepts only the bytes the signed list names.
func DownloadVerifiedVersion(ctx context.Context, repositoryURL, directory string, found VerifiedVersion, httpClient *http.Client) (string, error) {
	return downloadVerifiedVersion(ctx, repositoryURL, directory, found, httpClient, runtime.GOOS, runtime.GOARCH)
}

func downloadVerifiedVersion(ctx context.Context, repositoryURL, directory string, found VerifiedVersion, httpClient *http.Client, platform, architecture string) (string, error) {
	digest, err := hex.DecodeString(found.Asset.SHA256)
	if err != nil {
		return "", ErrArtifactMismatch
	}
	return downloadVerifiedGitHubAsset(ctx, secureArtifactHTTPClient(httpClient, parsedOrigin(repositoryURL)), found.Asset.URL, directory, releaseindex.AssetName(platform, architecture), found.Asset.Length, digest)
}
