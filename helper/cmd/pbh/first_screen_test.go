package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

func TestTheFirstInstallEndsWithTheWayIn(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	docker := func(script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c := containers.ServerConfig{Domain: "pb.example.test", Email: "ops@example.test", Images: containers.ServerImages{Console: "c"}}
	screen := func() string {
		var out bytes.Buffer
		firstScreen(t.Context(), t.TempDir(), c, true, &out)
		lastLines(c, "TCP 443", &out)
		return out.String()
	}
	docker(`case "$*" in *"paperboat-server admin link"*) echo https://admin.pb.example.test/link#token=one; echo It works once.;; esac`)
	got := screen()
	for _, want := range []string{"Admin panel       https://admin.pb.example.test/link#token=one\n", "one hour", "https://app.pb.example.test", "Ports to open     TCP 443", "Add machine"} {
		if !strings.Contains(got, want) {
			t.Errorf("the screen lacks %q:\n%s", want, got)
		}
	}
	docker("echo the server is busy >&2; exit 1")
	c.Images.Console = ""
	got = screen()
	for _, want := range []string{"the server is busy", "Run: pbh admin link", "pb login --server https://api.pb.example.test"} {
		if !strings.Contains(got, want) {
			t.Errorf("without a link or a console the screen lacks %q:\n%s", want, got)
		}
	}
}
