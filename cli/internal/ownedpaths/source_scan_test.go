package ownedpaths

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The packages that write into the host runtime's state root (--state-root), and the expressions they name it by.
var stateRootWriters = map[string]*regexp.Regexp{
	"../hostruntime/enrollment":      regexp.MustCompile(`^((\w+\.)*[sS]tateRoot|root|b\.root)$`),
	"../hostruntime/identity":        regexp.MustCompile(`^(\w+\.)*StateRoot$`),
	"../hostruntime/bootstrap":       regexp.MustCompile(`^stateRoot$`),
	"../hostruntime/candidateoutput": regexp.MustCompile(`^stateRoot$`),
	"../hostruntime/runtime":         regexp.MustCompile(`^((\w+\.)*StateRoot|s\.stateRoot|s\.config\.stateRoot)$`),
}

var (
	stateRootJoin  = regexp.MustCompile(`(?:filepath\.Join|StateFile)\(([\w.]+),\s*("[^"]+"|\w+)`)
	nameConstant   = regexp.MustCompile(`(?m)^\s*(\w+)\s*=\s*("[^"]+")`)
	hostdConstants = regexp.MustCompile(`(?m)^\s*(?:const\s+)?(\w+File)\s*=\s*("[^"]+")`)
)

// TestStateRootFilesAreOwned fails when code writes a name into the host runtime state root (or hostd's directory)
// that ownedpaths does not list, so `pb uninstall` would leave it behind (G-32: renewal-backoff.json).
func TestStateRootFilesAreOwned(t *testing.T) {
	checked := 0
	for directory, root := range stateRootWriters {
		files, err := filepath.Glob(filepath.Join(directory, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no sources in %s: %v", directory, err)
		}
		constants := map[string]string{}
		var sources []string
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			sources = append(sources, string(raw))
			for _, match := range nameConstant.FindAllStringSubmatch(string(raw), -1) {
				constants[match[1]], _ = strconv.Unquote(match[2])
			}
		}
		for _, source := range sources {
			for _, match := range stateRootJoin.FindAllStringSubmatch(source, -1) {
				if !root.MatchString(match[1]) {
					continue
				}
				name, err := strconv.Unquote(match[2])
				if err != nil {
					var ok bool
					if name, ok = constants[match[2]]; !ok {
						continue // a variable computed at run time
					}
				}
				checked++
				if _, ok := hostRuntime.Child(name); !ok {
					t.Errorf("%s writes %q into the state root; add it to hostRuntime in ownedpaths.go", directory, name)
				}
			}
		}
	}
	if checked < 20 {
		t.Fatalf("source scan matched only %d state-root names; the pattern no longer finds the writers", checked)
	}
	raw, err := os.ReadFile("../hostruntime/hostdproto/owner_switch.go")
	if err != nil {
		t.Fatal(err)
	}
	hostd := hostRuntime["hostd"]
	matches := hostdConstants.FindAllStringSubmatch(string(raw), -1)
	if len(matches) == 0 {
		t.Fatal("no hostd file names found in hostdproto")
	}
	for _, match := range matches {
		name, _ := strconv.Unquote(match[2])
		if _, ok := hostd.Child(name); !ok {
			t.Errorf("hostd writes %q; add it to hostRuntime[\"hostd\"] in ownedpaths.go", name)
		}
	}
}
