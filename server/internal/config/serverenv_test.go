package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/serverenv"
)

// pbh's --env-file accepts only the names in shared/serverenv: every one must be a name this package really reads, so
// the list cannot drift from the code.
func TestEveryNameInTheEnvFileAllowlistIsReadByTheServer(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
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
	for _, n := range append(append([]string{}, serverenv.Settable...), serverenv.FlagOwned...) {
		if !strings.Contains(source.String(), `"`+n+`"`) {
			t.Errorf("%s is allowed in pbh's --env-file but the server does not read it", n)
		}
	}
}
