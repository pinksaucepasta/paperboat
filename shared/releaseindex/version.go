package releaseindex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// VersionPrefix starts the signed TUF target of every stable version. Such a target is never changed or removed, so any
	// version can be installed again (a server names an older one; a backup is restored).
	VersionPrefix = "versions/"
	// VersionFile is the asset of the selfhost-<version> GitHub release that a version's target names.
	VersionFile = "release.json"
	// AndroidAsset is the phone app's asset name.
	AndroidAsset = "app-release.apk"

	maxVersionFileBytes = 64 << 10
	maxVersionAssets    = 32
)

// VersionTargetPath is the signed TUF target name of one stable version, for pb on every platform, pbh and the phone app.
// TargetPath always names the newest pb of a channel.
func VersionTargetPath(version string) string { return VersionPrefix + version + ".json" }

// VersionFromTargetPath is the version a target of VersionPrefix names.
func VersionFromTargetPath(name string) (string, bool) {
	version, ok := strings.CutSuffix(strings.TrimPrefix(name, VersionPrefix), ".json")
	return version, ok && strings.HasPrefix(name, VersionPrefix) && versionPattern.MatchString(version)
}

// IsVersion reports a release version (YYYY.MM.DD.N), unlike a development build's.
func IsVersion(version string) bool { return versionPattern.MatchString(version) }

// VersionFileURL is where the bytes of a version's target are.
func VersionFileURL(repository, version string) string {
	return DownloadURL(repository, "selfhost-"+version, VersionFile)
}

// SelfhostAsset is the asset name of the self-host package (pbh and its image list) for a Linux architecture.
func SelfhostAsset(architecture string) string {
	return "paperboat-selfhost-linux-" + architecture + ".tar.gz"
}

// DataFormat is the number of the format pb keeps its data in on a computer (the root and the user side). Raise it in the change
// after which an older pb could not read what this one writes: going to an older version is only offered between equal numbers.
const DataFormat = 1

// Version is everything one release published, by asset name (AssetName, SelfhostAsset, AndroidAsset).
type Version struct {
	Version    string                  `json:"version"`
	DataFormat int                     `json:"data_format"` // DataFormat of that release
	Assets     map[string]VersionAsset `json:"assets"`
}

type VersionAsset struct {
	URL                string `json:"url"`
	SHA256             string `json:"sha256"`
	Length             int64  `json:"length"`
	AuthenticodeSigned bool   `json:"authenticode_signed,omitempty"`
}

// ParseVersion reads version's file. Every asset must be a release asset of that version in repository.
func ParseVersion(data []byte, repository, version string) (Version, error) {
	var v Version
	if len(data) > maxVersionFileBytes || json.Unmarshal(data, &v) != nil || v.Version != version || !versionPattern.MatchString(version) || v.DataFormat < 1 || len(v.Assets) == 0 || len(v.Assets) > maxVersionAssets {
		return Version{}, fmt.Errorf("the signed file of release %q is not valid", version)
	}
	for name, asset := range v.Assets {
		tag := version
		if strings.HasPrefix(name, "paperboat-selfhost-") {
			tag = "selfhost-" + version
		}
		if strings.Contains(name, "/") || !ValidDownloadURL(asset.URL, repository, tag, name) || len(asset.SHA256) != sha256.Size*2 || !lowerHex(asset.SHA256) || asset.Length < 1 || asset.Length > 512<<20 {
			return Version{}, fmt.Errorf("the signed file of release %q names an invalid asset", version)
		}
	}
	return v, nil
}

// VersionTargetRepository checks a version target's own signed fields and returns the repository its file is in.
func VersionTargetRepository(custom []byte, length int64, digest []byte) (string, error) {
	var signed struct {
		Repository string `json:"repository"`
	}
	if json.Unmarshal(custom, &signed) != nil || !validRepository(signed.Repository) || length < 1 || length > maxVersionFileBytes || len(digest) != sha256.Size {
		return "", errors.New("the signed target of this release is not valid")
	}
	return signed.Repository, nil
}

// FetchVersion downloads version's file and accepts only the bytes its signed target names (custom, length, digest).
func FetchVersion(ctx context.Context, client *http.Client, version string, custom []byte, length int64, digest []byte) (Version, error) {
	repository, err := VersionTargetRepository(custom, length, digest)
	if err != nil {
		return Version{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, VersionFileURL(repository, version), nil)
	if err != nil {
		return Version{}, err
	}
	// GitHub redirects an asset to its storage host. The digest decides what is accepted; the way there stays HTTPS.
	download := http.Client{CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if request.URL.Scheme != "https" || len(via) > 5 {
			return errors.New("the release file redirected to a non-HTTPS or too-long chain")
		}
		return nil
	}}
	if client != nil {
		download.Transport = client.Transport
	}
	response, err := download.Do(request)
	if err != nil {
		return Version{}, fmt.Errorf("download the file of release %s: %w", version, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Version{}, fmt.Errorf("download the file of release %s: HTTP %d", version, response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, length+1))
	if err != nil {
		return Version{}, fmt.Errorf("download the file of release %s: %w", version, err)
	}
	if sum := sha256.Sum256(data); int64(len(data)) != length || !bytes.Equal(sum[:], digest) {
		return Version{}, fmt.Errorf("the file of release %s is not the one that was signed", version)
	}
	return ParseVersion(data, repository, version)
}
