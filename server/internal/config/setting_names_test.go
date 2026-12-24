package config

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// Every name the source reads is in the list, so a setting read only under a condition cannot be missing from it.
func TestNamesAreEveryNameTheServerReads(t *testing.T) {
	names, err := Names(nil)
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	known := append(append(append([]string{}, names.Plain...), names.Secrets...), notForTheSettingsFile...)
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range regexp.MustCompile(`"(PAPERBOAT_[A-Z0-9_]+)"`).FindAllStringSubmatch(string(source), -1) {
			if !slices.Contains(known, strings.TrimSuffix(match[1], "_FILE")) {
				t.Errorf("%s reads %s, which the list does not name", file, match[1])
			}
		}
	}
	for _, name := range names.Plain {
		for _, ending := range []string{"_SECRET", "_TOKEN", "_DSN", "PASSWORD", "CREDENTIAL", "API_KEY"} {
			if strings.HasSuffix(name, ending) {
				t.Errorf("%s looks like a secret but is read only as plain text, which puts it into the container's environment", name)
			}
		}
	}
	// A name belongs to pbh or to the server, never to both: pbh would keep a setting the server waits for.
	for _, name := range known {
		if installation.PbhReads(name) {
			t.Errorf("%s is a setting of the server and of pbh", name)
		}
	}
}

// Production moves onto pbh with one settings file: every name production sets (minus the ones it no longer needs) is one the
// file takes.
func TestEveryProductionNameFitsTheSettingsFile(t *testing.T) {
	core, err := Names(nil)
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("../../ee/settings/settings.go")
	if err != nil && !os.IsNotExist(err) { // the copy without server/ee has none
		t.Fatal(err)
	}
	env, _ := productionEnv()
	for name := range env {
		base, file := strings.CutSuffix(name, "_FILE")
		if slices.Contains(productionDerived, name) || strings.Contains(string(source), `"`+base+`"`) {
			continue
		}
		if file && !slices.Contains(core.Secrets, base) || !file && !slices.Contains(core.Plain, name) && !slices.Contains(core.Secrets, name) {
			t.Errorf("production sets %s, which the settings file refuses", name)
		}
	}
}
