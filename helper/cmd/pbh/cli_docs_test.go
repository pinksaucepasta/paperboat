package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/clidocs"
)

var updateCLIReference = flag.Bool("update-cli-docs", false, "regenerate the checked-in man pages and the site's command reference")

// The pbh man pages are generated from the same command tree `pbh --help`
// prints, exactly like pb's.
func TestCLIReference(t *testing.T) {
	root := newRootCommand(nil)
	files, err := clidocs.Generate(root, "Paperboat self-hosting (pbh)")
	if err != nil {
		t.Error(err)
	}
	t.Logf("documented %d public commands", len(files))
	base := filepath.Join("..", "..", "internal", "manpages")
	for name, data := range files {
		path := filepath.Join(base, filepath.FromSlash(name))
		if *updateCLIReference {
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0644); err != nil {
				t.Fatal(err)
			}
		} else if existing, err := os.ReadFile(path); err != nil || !bytes.Equal(existing, data) {
			t.Errorf("%s is missing or stale; run go test ./cmd/pbh -run TestCLIReference -update-cli-docs", name)
		}
	}
	for _, pattern := range []string{"man/man1/*.1", "../../../docs/site/reference/pbh/*.mdx"} {
		paths, err := filepath.Glob(filepath.Join(base, filepath.FromSlash(pattern)))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			rel, err := filepath.Rel(base, path)
			if err != nil {
				t.Fatal(err)
			}
			if _, exists := files[filepath.ToSlash(rel)]; exists {
				continue
			}
			if *updateCLIReference {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Errorf("obsolete generated page %s; run go test ./cmd/pbh -run TestCLIReference -update-cli-docs", rel)
			}
		}
	}
}
