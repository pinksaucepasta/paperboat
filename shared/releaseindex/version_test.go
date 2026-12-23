package releaseindex

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func versionFixture() Version {
	asset := func(tag, name string) VersionAsset {
		return VersionAsset{URL: DownloadURL("example/paperboat", tag, name), SHA256: strings.Repeat("a", 64), Length: 10}
	}
	return Version{Version: "2026.12.24.1", DataFormat: DataFormat, Assets: map[string]VersionAsset{
		"pb-linux-amd64":       asset("2026.12.24.1", "pb-linux-amd64"),
		AndroidAsset:           asset("2026.12.24.1", AndroidAsset),
		SelfhostAsset("amd64"): asset("selfhost-2026.12.24.1", SelfhostAsset("amd64")),
	}}
}

func TestVersionTargetPathNamesExactlyOneRelease(t *testing.T) {
	if got, ok := VersionFromTargetPath(VersionTargetPath("2026.12.24.1")); !ok || got != "2026.12.24.1" {
		t.Fatalf("got %q %v", got, ok)
	}
	for _, name := range []string{"versions/latest.json", "versions/2026.12.24.1", "2026.12.24.1.json", "next/versions/2026.12.24.1.json", "versions/../2026.12.24.1.json"} {
		if got, ok := VersionFromTargetPath(name); ok {
			t.Errorf("%s was read as release %q", name, got)
		}
	}
}

func TestParseVersionRefusesAssetsOfAnythingElse(t *testing.T) {
	encode := func(change func(*Version)) []byte {
		v := versionFixture()
		change(&v)
		data, _ := json.Marshal(v)
		return data
	}
	change := func(name string, edit func(*VersionAsset)) func(*Version) {
		return func(v *Version) { asset := v.Assets[name]; edit(&asset); v.Assets[name] = asset }
	}
	if _, err := ParseVersion(encode(func(*Version) {}), "example/paperboat", "2026.12.24.1"); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"another version":    encode(func(v *Version) { v.Version = "2026.12.23.1" }),
		"no data format":     encode(func(v *Version) { v.DataFormat = 0 }),
		"no assets":          encode(func(v *Version) { v.Assets = nil }),
		"another repository": encode(change("pb-linux-amd64", func(a *VersionAsset) { a.URL = strings.Replace(a.URL, "example/", "other/", 1) })),
		"another release":    encode(change("pb-linux-amd64", func(a *VersionAsset) { a.URL = strings.Replace(a.URL, "2026.12.24.1", "2026.12.23.1", 1) })),
		"pbh as a pb asset":  encode(change(SelfhostAsset("amd64"), func(a *VersionAsset) { a.URL = strings.Replace(a.URL, "selfhost-2026", "2026", 1) })),
		"no digest":          encode(change("pb-linux-amd64", func(a *VersionAsset) { a.SHA256 = "" })),
		"too large":          encode(change("pb-linux-amd64", func(a *VersionAsset) { a.Length = 1 << 40 })),
	} {
		if _, err := ParseVersion(data, "example/paperboat", "2026.12.24.1"); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestFetchVersionAcceptsOnlyTheSignedBytes(t *testing.T) {
	data, _ := json.Marshal(versionFixture())
	digest := sha256.Sum256(data)
	served, status := data, http.StatusOK
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != VersionFileURL("example/paperboat", "2026.12.24.1") {
			t.Errorf("asked %s", r.URL)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(served))), Request: r}, nil
	})}
	fetch := func() error {
		_, err := FetchVersion(context.Background(), client, "2026.12.24.1", []byte(`{"repository":"example/paperboat"}`), int64(len(data)), digest[:])
		return err
	}
	if err := fetch(); err != nil {
		t.Fatal(err)
	}
	served = append([]byte(" "), data[1:]...)
	if fetch() == nil {
		t.Fatal("changed bytes were accepted")
	}
	served = append(data, ' ')
	if fetch() == nil {
		t.Fatal("longer bytes were accepted")
	}
	served, status = data, http.StatusNotFound
	if fetch() == nil {
		t.Fatal("an error answer was accepted")
	}
}
