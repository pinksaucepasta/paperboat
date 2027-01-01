package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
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
	relay := selfhost.Component{Capability: "relay", TCPPort: 7274, QUICPort: 7275}
	everything := selfhost.Config{Listen: "[::]:7277", Components: []selfhost.Component{relay, {Capability: "tunnel", TCPPort: 7272, QUICPort: 7273}}}
	screen := func() string {
		var out bytes.Buffer
		firstScreen(t.Context(), t.TempDir(), c, true, &out)
		lastLines(c, openPorts(everything, &out), &out)
		return out.String()
	}
	docker(`case "$*" in *"paperboat-server admin link"*) echo https://admin.pb.example.test/link#token=one; echo It works once.;; esac`)
	got := screen()
	for _, want := range []string{"Admin panel       https://admin.pb.example.test/link#token=one\n", "one hour", "https://app.pb.example.test", "Ports to open     Open these in your provider's firewall.\n" +
		"                  TCP      80, 443, 7272, 7274, 7277\n                  UDP      443, 7273-7275\n                  Both     10000-59999   For public TCP and UDP tunnels\n" +
		"                  ICMP     all   Recommended: for ping, and IPv6 needs it\n                                 for large packets\nAdd a computer",
		"Add machine"} {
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

// The machine tests and scripts read these lines from a file.
func TestNoEscapeCodesWithoutATerminal(t *testing.T) {
	t.Setenv("CLICOLOR_FORCE", "1")
	file, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	screen := steps.New(file)
	steps.Say(screen, "Starting the server")
	screen.Close(false)
	for _, out := range []io.Writer{file, screen} {
		firstScreen(t.Context(), t.TempDir(), containers.ServerConfig{Domain: "pb.example.test", Images: containers.ServerImages{Console: "c"}}, true, out)
		lastLines(containers.ServerConfig{}, openPorts(selfhost.Config{Listen: "[::]:7277"}, out), out)
	}
	written, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	// The one code a Screen has always had clears the line of a running step.
	if text := strings.ReplaceAll(string(written), "\r\x1b[K", ""); strings.Contains(text, "\x1b") || !strings.Contains(text, "✓ Starting the server\n") {
		t.Errorf("%q", text)
	}
}

func TestPortsToOpenOfARelayAlone(t *testing.T) {
	got := openPorts(selfhost.Config{Listen: "[::]:7277", Components: []selfhost.Component{{Capability: "relay", TCPPort: 443, QUICPort: 7275}}}, io.Discard)
	if !strings.Contains(got, "TCP      443, 7277\n                  UDP      443, 7275\n                  ICMP") {
		t.Error(got)
	}
}
