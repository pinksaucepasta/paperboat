package configsync

import (
	"errors"
	"reflect"
	"testing"
)

func testManifestLimits() ManifestLimits {
	return ManifestLimits{MaxBytes: DefaultManifestMaxBytes, MaxLines: DefaultManifestMaxLines, MaxPatternBytes: DefaultManifestMaxPatternBytes}
}

func TestParseManifestNormalizesRootsAndMatchesIgnores(t *testing.T) {
	manifest, err := ParseManifest(
		[]byte("# explicit roots\r\n.config/tool/\r\n.config/tool/settings.json\r\n.gitconfig\r\n.gitconfig\r\n"),
		[]byte("*.tmp\n**/cache/\n!**/cache/keep.txt\n"),
		testManifestLimits(),
	)
	if err != nil {
		t.Fatal(err)
	}
	want := []ManifestRoot{{Path: ".config/tool", Directory: true}, {Path: ".gitconfig"}}
	if !reflect.DeepEqual(manifest.Roots, want) {
		t.Fatalf("roots = %#v, want %#v", manifest.Roots, want)
	}
	for _, test := range []struct {
		path string
		dir  bool
		want bool
	}{
		{path: ".config/tool/config.json", want: true},
		{path: ".config/tool/config.tmp", want: false},
		{path: ".config/tool/cache/value", want: false},
		{path: ".config/tool/cache/keep.txt", want: true},
		{path: ".gitconfig", want: true},
		{path: ".gitconfig/child", want: false},
		{path: ".config/other", want: false},
	} {
		if got := manifest.Manages(test.path, test.dir); got != test.want {
			t.Errorf("Manages(%q) = %v, want %v", test.path, got, test.want)
		}
	}
}

func TestParseManifestEmptyIsHealthy(t *testing.T) {
	manifest, err := ParseManifest(nil, nil, testManifestLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Roots) != 0 || manifest.Manages(".config/tool", false) {
		t.Fatalf("empty manifest selected paths: %#v", manifest.Roots)
	}
}

func TestParseManifestRejectsUnsafeAndInvalidInput(t *testing.T) {
	for _, value := range [][]byte{
		[]byte("../secret\n"), []byte("/etc/passwd\n"), []byte("C:/secret\n"),
		[]byte(".config/*\n"), []byte(".ssh/config\n"), []byte(".env\n"),
		[]byte(".config/tool/cache.sqlite\n"), []byte("bad\x00path\n"),
	} {
		_, err := ParseManifest(value, nil, testManifestLimits())
		if !errors.Is(err, ErrManifestUnsafePath) && !errors.Is(err, ErrManifestInvalid) {
			t.Errorf("ParseManifest(%q) error = %v", value, err)
		}
	}
	limits := testManifestLimits()
	limits.MaxPatternBytes = 3
	if _, err := ParseManifest([]byte("long\n"), nil, limits); !errors.Is(err, ErrManifestInvalid) {
		t.Fatalf("oversized line error = %v", err)
	}
}

func TestManifestCannotNegateBeyondAllowlistOrHardExclusions(t *testing.T) {
	manifest, err := ParseManifest([]byte(".config/tool/\n"), []byte("*\n!**\n"), testManifestLimits())
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Manages(".config/other/value", false) || manifest.Manages(".ssh/config", false) {
		t.Fatal("ignore negation expanded the allowlist")
	}
	if !manifest.Manages(".config/tool/value", false) {
		t.Fatal("negation did not re-include an allowlisted path")
	}
}

func TestManifestExplicitFileDoesNotExpandDescendants(t *testing.T) {
	manifest, err := ParseManifest([]byte(".config/tool/settings.json\n"), nil, testManifestLimits())
	if err != nil {
		t.Fatal(err)
	}
	if !manifest.MayManageDescendant(".config/tool") {
		t.Fatal("parent of an explicit file must stay traversable")
	}
	if manifest.MayManageDescendant(".config/other") || manifest.MayManageDescendant(".config/tool/settings.json/child") {
		t.Fatal("explicit file expanded subtree selection")
	}
}
