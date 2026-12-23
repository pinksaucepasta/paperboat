package bootstrap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

// versionFile is the signed file of one published version whose pb for this platform is body.
func versionFile(t *testing.T, version string, body []byte, dataFormat int) []byte {
	t.Helper()
	sum := sha256.Sum256(body)
	name := releaseindex.AssetName(runtime.GOOS, runtime.GOARCH)
	data, err := json.Marshal(releaseindex.Version{Version: version, DataFormat: dataFormat, Assets: map[string]releaseindex.VersionAsset{
		name: {URL: "https://github.com/example/paperboat/releases/download/" + version + "/" + name, SHA256: hex.EncodeToString(sum[:]), Length: int64(len(body))},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A server only names a version: what is installed is exactly what our signed list says about it, or nothing.
func TestAVersionComesOnlyFromTheSignedList(t *testing.T) {
	const older, stable, next = "2026.12.01.1", "2026.12.10.1", "2026.12.20.1"
	oldBody := []byte("the older pb")
	repository := newTestTUFRepositoryChannels(t, []testChannelRelease{
		{releaseindex.ChannelStable, stable, []byte("the stable pb"), ""},
		{releaseindex.ChannelNext, next, []byte("the next pb"), ""},
		{"", older, versionFile(t, older, oldBody, 7), ""},
		{"", stable, versionFile(t, stable, []byte("the stable pb"), 8), ""},
	}, time.Now().Add(time.Hour), runtime.GOOS, runtime.GOARCH, nil, 1)
	name := releaseindex.AssetName(runtime.GOOS, runtime.GOARCH)
	repository.files["/example/paperboat/releases/download/"+older+"/"+name] = oldBody
	server := repository.server(t)
	defer server.Close()
	state := filepath.Join(t.TempDir(), "tuf")
	fetch := func(version string, listed bool) (VerifiedVersion, error) {
		return fetchVerifiedVersion(context.Background(), server.URL, state, version, listed, server.Client(), time.Now(), repository.root, runtime.GOOS, runtime.GOARCH)
	}
	download := func(found VerifiedVersion) ([]byte, error) {
		path, err := downloadVerifiedVersion(context.Background(), server.URL, filepath.Join(t.TempDir(), "download"), found, server.Client(), runtime.GOOS, runtime.GOARCH)
		if err != nil {
			return nil, err
		}
		return os.ReadFile(path)
	}

	found, err := fetch(older, true)
	if err != nil || found.DataFormat != 7 || found.Index.Version != stable {
		t.Fatalf("older version: %+v, %v", found, err)
	}
	if body, err := download(found); err != nil || !bytes.Equal(body, oldBody) {
		t.Fatalf("older version's bytes = %q, %v", body, err)
	}
	if found, err := fetch(stable, true); err != nil || found.DataFormat != 8 {
		t.Fatalf("stable version: %+v, %v", found, err)
	}
	if _, err := fetch(next, true); !errors.Is(err, ErrVersionNotStable) {
		t.Fatalf("a version that is only next: %v", err)
	}
	for _, unknown := range []string{"2026.12.05.1", "../2026.12.01.1", "", "latest"} {
		if _, err := fetch(unknown, true); !errors.Is(err, ErrVersionUnknown) {
			t.Fatalf("version %q: %v", unknown, err)
		}
	}

	// The bytes behind the signed names changed: nothing is accepted.
	repository.files["/example/paperboat/releases/download/"+older+"/"+name] = []byte("another pb!!")
	if body, err := download(found); err == nil {
		t.Fatalf("a changed pb was accepted: %q", body)
	}
	repository.files["/example/paperboat/releases/download/selfhost-"+older+"/"+releaseindex.VersionFile] = versionFile(t, older, []byte("another pb!!"), 7)
	if _, err := fetch(older, true); err == nil {
		t.Fatal("a changed version file was accepted")
	}
}

// The channel's index and the version's own file are two signed statements about one version; when they differ, neither counts.
func TestTwoSignedStatementsAboutOneVersionMustAgree(t *testing.T) {
	const version = "2026.12.10.1"
	repository := newTestTUFRepositoryChannels(t, []testChannelRelease{
		{releaseindex.ChannelStable, version, []byte("the stable pb"), ""},
		{"", version, versionFile(t, version, []byte("another pb"), 1), ""},
	}, time.Now().Add(time.Hour), runtime.GOOS, runtime.GOARCH, nil, 1)
	server := repository.server(t)
	defer server.Close()
	_, err := fetchVerifiedVersion(context.Background(), server.URL, filepath.Join(t.TempDir(), "tuf"), version, true, server.Client(), time.Now(), repository.root, runtime.GOOS, runtime.GOARCH)
	if !errors.Is(err, ErrArtifactMismatch) {
		t.Fatalf("err = %v", err)
	}
}
