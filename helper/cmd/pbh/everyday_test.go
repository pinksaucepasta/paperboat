package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestSplitComponentFindsThePartAmongFlags(t *testing.T) {
	component, rest, err := splitComponent([]string{"--follow", "edge", "--since", "10m"})
	if err != nil || component != "edge" || strings.Join(rest, " ") != "--follow --since 10m" {
		t.Fatalf("got %q %q %v", component, rest, err)
	}
	if component, rest, err = splitComponent(nil); err != nil || component != "" || len(rest) != 0 {
		t.Fatalf("no component: %q %q %v", component, rest, err)
	}
	if _, _, err = splitComponent([]string{"relay", "edge"}); err == nil {
		t.Fatal("two components were accepted")
	}
}

// Bad arguments are refused before sudo, Docker or the installation are touched.
func TestEverydayCommandsRefuseBadArgumentsBeforeAnyChange(t *testing.T) {
	for _, args := range [][]string{
		{"logs", "--lines", "0"},
		{"logs", "--lines", "10001"},
		{"logs", "--since", "-5m"},
		{"logs", "relay", "edge"},
		{"logs", "both"},
		{"logs", "--tail", "5"},
		{"restart", "both"},
		{"restart", "relay", "edge"},
		{"update", "now"},
		{"update", "--now"},
	} {
		var out bytes.Buffer
		if err := run(context.Background(), args, &out); err == nil {
			t.Fatalf("pbh %v was accepted", args)
		}
	}
}

func TestPrefixWriterMarksEachLine(t *testing.T) {
	var out bytes.Buffer
	w := &prefixWriter{out: &out, prefix: "edge | ", lock: new(sync.Mutex)}
	w.Write([]byte("one\ntw"))
	w.Write([]byte("o\nthree"))
	w.flush()
	if out.String() != "edge | one\nedge | two\nedge | three\n" {
		t.Fatalf("got %q", out.String())
	}
}

// On a host with no claimed installation the commands say what to do, not "operation failed".
func TestEverydayCommandsGuideAnUnclaimedOrMissingInstallation(t *testing.T) {
	t.Setenv("PAPERBOAT_SENTRY_ENABLED", "false")
	reporter, err := reporting.New("paperboat-selfhost")
	if err != nil {
		t.Fatal(err)
	}
	defer reporter.Close()
	feed := defaultReleaseURL
	t.Cleanup(func() { defaultReleaseURL = feed })
	defaultReleaseURL = "https://get.example.test/tuf"
	missing := filepath.Join(t.TempDir(), "PRIVATE_INSTALLATION")
	for command, want := range map[string]string{"logs": "self-host installer", "restart": "self-host installer", "update": "not claimed yet"} {
		args := []string{command, "--state-dir", missing}
		if command == "restart" {
			args = append(args, "relay")
		}
		var public bytes.Buffer
		if code := execute(context.Background(), reporter, args, io.Discard, &public); code != 1 || !strings.Contains(public.String(), want) || strings.Contains(public.String(), "PRIVATE_INSTALLATION") {
			t.Fatalf("pbh %v: code %d, output %q", args, code, public.String())
		}
	}
}

// A machine with only a server: every command knows its parts, and doctor checks them.
func TestAServerOnlyMachineIsCheckedAndReadPartByPart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil { // as installed: an open directory is not read
		t.Fatal(err)
	}
	config := containers.ServerConfig{Domain: "pb.example.test", Email: "ops@example.test", TLS: containers.TLSACME,
		Images: containers.ServerImages{Server: "example.test/server:1", Proxy: "caddy:2", Console: "example.test/console:1"}}
	if err := containers.SaveServerConfig(dir, config); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\ncase \"$*\" in *-console*) echo false;; *) echo true;; esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	found, err := componentContainers(dir, "")
	if err != nil || len(found) != 3 || found["server"] == "" || found["proxy"] == "" || found["console"] == "" {
		t.Fatalf("parts %v %v", found, err)
	}
	lookupHost = func(context.Context, string) ([]string, error) { return []string{"203.0.113.7"}, nil }
	t.Cleanup(func() { lookupHost = net.DefaultResolver.LookupHost })
	var out bytes.Buffer
	err = doctor(t.Context(), []string{"--state-dir", dir}, &out)
	if err == nil || !strings.Contains(err.Error(), "1 problem") {
		t.Fatalf("err %v\n%s", err, out.String())
	}
	for _, want := range []string{"ok   the server is running", "ok   the proxy is running", "ok   app.pb.example.test leads to 203.0.113.7", "FIX  the console is not running", "no relay or edge"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("doctor lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String()+err.Error(), "pbh install") {
		t.Errorf("doctor sends a server to pbh install:\n%s", out.String())
	}
}
