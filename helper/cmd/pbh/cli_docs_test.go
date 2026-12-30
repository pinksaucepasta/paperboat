package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/clidocs"
)

var updateCLIReference = flag.Bool("update-cli-docs", false, "regenerate the checked-in CLI reference and man pages")

// The pbh reference is generated from the same command tree `pbh --help`
// prints, exactly like pb's (cli's TestCLIReference).
func TestCLIReference(t *testing.T) {
	root := newRootCommand(nil)
	files, err := clidocs.Generate(root, "Run `go test -update-cli-docs` after updating command help.")
	if err != nil {
		t.Error(err)
	}
	t.Logf("documented %d public commands in both formats", len(files)/2)
	base := filepath.Join("..", "..", "docs")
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
			t.Errorf("%s is missing or stale; run go test -update-cli-docs", name)
		}
	}
	for _, pattern := range []string{"cli/*.md", "man/man1/*.1"} {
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
				t.Errorf("obsolete generated page %s; run go test -update-cli-docs", rel)
			}
		}
	}
}
