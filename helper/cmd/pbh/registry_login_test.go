package main

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
)

// The login is for the registry of our images: a machine that only runs pages uses it too, and no other registry gets it.
func TestTheRegistryLoginIsForOurImagesOnly(t *testing.T) {
	bin := t.TempDir()
	record := filepath.Join(bin, "record")
	script := "#!/bin/sh\necho \"$@\" >> " + record + "\ncase \"$*\" in *login*|*info*) exit 0;; esac\nexit 1\n" // no image is here and none is pulled
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("TMPDIR", t.TempDir())
	file, err := settings.Parse("PAPERBOAT_REGISTRY_USER=reader\nPAPERBOAT_REGISTRY_TOKEN=token-1\n")
	if err != nil {
		t.Fatal(err)
	}
	calls := func(images containers.ServerImages) string {
		_ = os.Remove(record)
		if ensureServerImages(t.Context(), containers.ServerConfig{Images: images}, file, io.Discard) == nil {
			t.Fatal("an image that cannot be pulled was taken")
		}
		data, _ := os.ReadFile(record)
		return string(data)
	}
	if got := calls(containers.ServerImages{Console: "registry.example.test/console:1"}); !strings.Contains(got, "--password-stdin registry.example.test") {
		t.Errorf("only pages: no login\n%s", got)
	}
	// The server's image is given by hand and is here; the proxy comes from somewhere else.
	elsewhere := "#!/bin/sh\ncase \"$*\" in *info*) exit 0;; *inspect*registry.example.test/server*) echo '{\"Os\":\"linux\",\"Architecture\":\"" + runtime.GOARCH + "\"}'; exit 0;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(elsewhere+"echo \"$@\" >> "+record+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := calls(containers.ServerImages{Server: "registry.example.test/server:1", Proxy: "other.example.test/proxy:1"}); strings.Contains(got, "login") || !strings.Contains(got, "pull") {
		t.Errorf("the login went to another registry\n%s", got)
	}
}
