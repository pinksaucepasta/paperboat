package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// TestMain gives every test an image list, as every installed pbh has one.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pbh-test-")
	if err != nil {
		panic(err)
	}
	releaseImagesFile = filepath.Join(dir, "images.json")
	containers.SitesFolder = filepath.Join(dir, "sites")
	list := strings.Replace(imageList(version, "example.test/server:0"+testDigest), `"caddy"`, `"relay":"example.test/relay:0`+testDigest+`","edge":"example.test/edge:0`+testDigest+`","caddy"`, 1)
	if err := os.WriteFile(releaseImagesFile, []byte(list), 0o600); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

const testDigest = "@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func imageList(version, server string) string {
	return `{"version":"` + version + `","images":{"server":"` + server + `","caddy":"caddy:2` + testDigest + `"}}`
}

func useImageList(t *testing.T, content string) {
	t.Helper()
	previous := releaseImagesFile
	t.Cleanup(func() { releaseImagesFile = previous })
	releaseImagesFile = filepath.Join(t.TempDir(), "images.json")
	if content == "" {
		return
	}
	if err := os.WriteFile(releaseImagesFile, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseImagesComeFromTheSignedListUnlessNamed(t *testing.T) {
	signed := "example.test/server:1" + testDigest
	useImageList(t, imageList(version, signed))
	server, caddy := "", "example.test/own:1"+testDigest
	if err := releaseImages(map[string]*string{"server": &server, "caddy": &caddy}); err != nil || server != signed || caddy != "example.test/own:1"+testDigest {
		t.Fatalf("server %q caddy %q: %v", server, caddy, err)
	}
	for name, list := range map[string]string{
		"another release's list": imageList("2026.01.01.1", signed),
		"an image by tag":        imageList(version, "example.test/server:1"),
	} {
		useImageList(t, list)
		server = ""
		if err := releaseImages(map[string]*string{"server": &server}); err == nil || server != "" {
			t.Errorf("%s was used: %q", name, server)
		}
	}
	useImageList(t, "")
	if err := releaseImages(map[string]*string{"server": &server}); err == nil || !strings.Contains(err.Error(), "no list of its images") {
		t.Fatalf("no list: %q %v", server, err)
	}
}

func TestAnImageFlagNamesItsContent(t *testing.T) {
	useImageList(t, "")
	for _, good := range []string{"example.test:5000/server:1" + testDigest, "example.test/server" + testDigest, testDigest[1:]} { // the last is an ID
		if err := releaseImages(map[string]*string{"server": &good}); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	for _, bad := range []string{"example.test/server:1", "example.test/server", "example.test/server@sha256:abc", testDigest, testDigest[1:] + "0", "--x" + testDigest} {
		if err := releaseImages(map[string]*string{"server": &bad}); err == nil || !strings.Contains(err.Error(), "sha256") {
			t.Errorf("%s was accepted: %v", bad, err)
		}
	}
}

func TestTheNamedServerImageComesAtTheReleasesOwnContent(t *testing.T) {
	core, full := "registry.example.test:5000/paperboat/server:1"+testDigest, "registry.example.test:5000/paperboat/server-ee:1"+testDigest
	useImageList(t, strings.Replace(imageList(version, core), `"caddy"`, `"server-ee":"`+full+`","caddy"`, 1))
	for name, want := range map[string]string{"": "", "registry.example.test:5000/paperboat/server": core, "registry.example.test:5000/paperboat/server-ee": full} {
		if got, err := namedServerImage(name); err != nil || got != want {
			t.Errorf("%q: %q %v", name, got, err)
		}
	}
	for _, name := range []string{"caddy", "registry.example.test:5000/other/server", full, "registry.example.test:5000/paperboat/server:1", "server"} {
		if got, err := namedServerImage(name); err == nil {
			t.Errorf("%s runs %q", name, got)
		}
	}
	useImageList(t, "")
	if _, err := namedServerImage("registry.example.test:5000/paperboat/server"); err == nil {
		t.Error("an image was named without a list")
	}
}

func TestExtractPBHRequiresTheImageListOfItsRelease(t *testing.T) {
	bundle := func(files map[string]string) string {
		path := filepath.Join(t.TempDir(), "bundle.tar.gz")
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		gz := gzip.NewWriter(file)
		archive := tar.NewWriter(gz)
		for name, content := range files {
			if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			if _, err := archive.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
		}
		for _, closer := range []interface{ Close() error }{archive, gz, file} {
			if err := closer.Close(); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}
	good := imageList("2026.12.24.1", "example.test/server:1"+testDigest)
	binary, err := extractPBH(bundle(map[string]string{"pbh": "x", "images.json": good}), filepath.Join(t.TempDir(), "release"), "2026.12.24.1")
	if err != nil {
		t.Fatal(err)
	}
	if list, err := os.ReadFile(filepath.Join(filepath.Dir(binary), "images.json")); err != nil || string(list) != good {
		t.Fatalf("the list is not beside pbh: %q %v", list, err)
	}
	for name, files := range map[string]map[string]string{
		"no list":           {"pbh": "x"},
		"an image by tag":   {"pbh": "x", "images.json": strings.Replace(good, testDigest, "", 1)},
		"an unknown member": {"pbh": "x", "images.json": good, "extra": "x"},
		"another release's": {"pbh": "x", "images.json": strings.Replace(good, "2026.12.24.1", "2026.12.23.1", 1)},
	} {
		if _, err := extractPBH(bundle(files), filepath.Join(t.TempDir(), "release"), "2026.12.24.1"); err == nil {
			t.Errorf("a package with %s was accepted", name)
		}
	}
}
