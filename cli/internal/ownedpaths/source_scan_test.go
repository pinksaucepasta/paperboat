package ownedpaths

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Folders whose StateRoot is another place than the host runtime's state root: the local API's (<root>/daemon), a config
// sync assignment's, the Windows sshd's, the updater's and a load test's.
var otherStateRoots = []string{"localapi", "localdaemon", "daemoncmd", "exitnode", "configsync", "windowsopenssh", "rootupdate", "hostinstall", "loadsim"}

// stateRootNames is a path built below the state root, by the names the code gives that folder.
var (
	stateRootNames = regexp.MustCompile(`(?:filepath\.Join|StateFile)\(((?:\w+\.)*(?:[sS]tateRoot|root)), ((?:"[^"]+"|\w+)(?:, (?:"[^"]+"|\w+))*)\)`)
	nameConstant   = regexp.MustCompile(`(?m)^\s*(?:const\s+)?(\w+)\s*=\s*("[^"]+")`)
)

// A person can put the state root anywhere (--state-root), so its names are listed. This fails when code anywhere in the
// CLI builds a path below it that uninstall would leave.
func TestStateRootFilesAreOwned(t *testing.T) {
	packages := map[string][]string{}
	if err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		raw, err := os.ReadFile(path)
		packages[filepath.Dir(path)] = append(packages[filepath.Dir(path)], string(raw))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range otherStateRoots {
		for directory := range packages {
			if filepath.Base(directory) == name {
				delete(packages, directory)
			}
		}
	}
	checked := 0
	for directory, sources := range packages {
		constants := map[string]string{}
		for _, source := range sources {
			for _, match := range nameConstant.FindAllStringSubmatch(source, -1) {
				constants[match[1]], _ = strconv.Unquote(match[2])
			}
		}
		for _, source := range sources {
			for _, match := range stateRootNames.FindAllStringSubmatch(source, -1) {
				// The local API calls its own folder paths.StateRoot; only enrollment calls the state root "root".
				if strings.Contains(strings.ToLower(match[1]), "paths.") || strings.HasSuffix(match[1], "root") && filepath.Base(directory) != "enrollment" {
					continue
				}
				tree, owned := hostRuntime, true
				for _, part := range strings.Split(match[2], ", ") {
					name, err := strconv.Unquote(part)
					if err != nil {
						name = constants[part]
					}
					if name == "" {
						break // computed at run time
					}
					if tree, owned = tree.Child(name); !owned {
						t.Errorf("%s writes %s into the state root; add it to hostRuntime in ownedpaths.go", directory, match[2])
						break
					}
					checked++
				}
			}
		}
	}
	if checked < 40 {
		t.Fatalf("the scan found only %d state root names; the pattern no longer finds the writers", checked)
	}
}
