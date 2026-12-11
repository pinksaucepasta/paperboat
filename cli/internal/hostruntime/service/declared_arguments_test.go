package service

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// An installed definition's arguments read back as written, including characters systemd and launchd treat
// specially.
func TestDeclaredArgumentsReadBackWhatTheRenderersWrote(t *testing.T) {
	arguments := []string{"daemon", "--config", "/home/a b/50%/\"q\"/$HOME/c.json", "--server", "https://api.example.test"}
	for _, platform := range []string{"darwin", "linux"} {
		body, err := declarationFixture(platform, "/usr/local/bin/pb", arguments)
		if err != nil {
			t.Fatal(platform, err)
		}
		path := filepath.Join(t.TempDir(), "definition")
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := DeclaredArguments(platform, path)
		if err != nil || !reflect.DeepEqual(got, arguments) {
			t.Fatalf("%s: got %q err=%v, want %q", platform, got, err, arguments)
		}
		if got, err := DeclaredArguments(platform, path+".absent"); got != nil || err != nil {
			t.Fatalf("%s: an absent definition read as %q %v", platform, got, err)
		}
	}
}
