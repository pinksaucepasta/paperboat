package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/serverenv"
)

// pbh's --env-file accepts only the names in shared/serverenv: every one must be a name this package really reads, so
// the list cannot drift from the code. A secret is read as NAME and NAME_FILE.
func TestEveryNameInTheEnvFileAllowlistIsReadByTheServer(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	extension, err := filepath.Glob("../../ee/settings/*.go")
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, extension...)
	var source strings.Builder
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		source.Write(b)
	}
	for _, n := range append(append(append([]string{}, serverenv.Settable...), serverenv.Secrets...), serverenv.Owned...) {
		if !strings.Contains(source.String(), `"`+n+`"`) {
			t.Errorf("%s is named in shared/serverenv but the server does not read it", n)
		}
	}
	for _, n := range serverenv.Secrets {
		if !strings.Contains(source.String(), `setSecret("`+n+`"`) && !strings.Contains(source.String(), `"`+n+`_FILE"`) {
			t.Errorf("%s is a pbh secret but the server does not read %s_FILE", n, n)
		}
	}
}

// Production moves onto pbh with one settings file: every name production sets (minus the ones it no longer needs)
// is one the file takes, or one pbh sets itself. The move drops pbh's own names from the file (pbh refuses them;
// deploy/README.md) and gives PAPERBOAT_SENTRY_DSN, which turns reporting on.
func TestEveryProductionNameFitsPbhsSettingsFile(t *testing.T) {
	env, _ := productionEnv()
	for name := range env {
		if slices.Contains(productionDerived, name) {
			continue
		}
		base, file := strings.CutSuffix(name, "_FILE")
		if !serverenv.Allowed(name) && !serverenv.Secret(base) && !serverenv.PbhOwned(name) || file && !serverenv.Secret(base) {
			t.Errorf("production sets %s, which pbh's settings file refuses", name)
		}
	}
}
