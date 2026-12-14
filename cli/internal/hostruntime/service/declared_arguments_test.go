package service

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"howett.net/plist"
)

// DeclaredArguments reads back the arguments a definition carries, including characters systemd and launchd
// treat specially. The renderers that used to write these definitions are gone, so the bodies below are the
// formats production definitions use, written out directly.
func TestDeclaredArgumentsReadBackWhatTheRenderersWrote(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(executable, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	arguments := []string{"daemon", "--config", "/home/a b/50%/\"q\"/$HOME/c.json", "--server", "https://api.example.test"}
	for _, platform := range []string{"darwin", "linux"} {
		var body []byte
		switch platform {
		case "linux":
			// systemd double-quotes each word and doubles % and $ (see systemdWords).
			body = []byte("[Service]\nExecStart=\"" + executable + "\" \"daemon\" \"--config\" \"/home/a b/50%%/\\\"q\\\"/$$HOME/c.json\" \"--server\" \"https://api.example.test\"\n")
		case "darwin":
			encoded, err := plist.Marshal(struct {
				Arguments []string `plist:"ProgramArguments"`
			}{Arguments: append([]string{executable}, arguments...)}, plist.XMLFormat)
			if err != nil {
				t.Fatal(platform, err)
			}
			body = encoded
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
