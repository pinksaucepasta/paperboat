package main

import (
	"context"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

func sentryFlags(t *testing.T, args ...string) (sentryChange, error) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	addSentryFlags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return sentryFromFlags(fs)
}

func TestSentryDSNIsStoredOwnerOnlyReplacedAndRemoved(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, containers.SentryDSNFile)
	change, err := sentryFlags(t, "--sentry-dsn-file", writeInput(t, "dsn", "https://key@glitchtip.example.test/7"))
	if err != nil || change.apply(dir) != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); strings.TrimSpace(string(data)) != "https://key@glitchtip.example.test/7" {
		t.Fatalf("stored %q", data)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	if change, err = sentryFlags(t); err != nil || change.apply(dir) != nil {
		t.Fatal("a rerun without the flag changed the DSN:", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("a rerun without the flag removed the DSN")
	}
	if change, err = sentryFlags(t, "--remove-sentry-dsn"); err != nil || change.apply(dir) != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the DSN was not removed")
	}
	if change.apply(dir) != nil {
		t.Fatal("removing an absent DSN failed")
	}
}

func TestSentryDSNRefusesWhatIsNotADSN(t *testing.T) {
	for name, content := range map[string]string{"not a url": "hello", "two lines": "https://k@h/1\nhttps://k@h/2", "file scheme": "file:///etc/passwd", "no host": "https:///1"} {
		if _, err := sentryFlags(t, "--sentry-dsn-file", writeInput(t, "dsn", content)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := sentryFlags(t, "--sentry-dsn-file", writeInput(t, "dsn", "https://k@h/1"), "--remove-sentry-dsn"); err == nil {
		t.Error("store and remove together accepted")
	}
	if _, err := sentryFlags(t, "--sentry-dsn-file", filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing file accepted")
	}
}

func TestServerInstallStoresAndRemovesTheSentryDSN(t *testing.T) {
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	dir := filepath.Join(t.TempDir(), "state")
	args := serverInstallArgs(t, dir, "--sentry-dsn-file", writeInput(t, "dsn", "https://k@glitchtip.example.test/1"))
	if err := run(context.Background(), args, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, containers.SentryDSNFile)); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"install", "--no-service", "--state-dir", dir, "--server-image", "example.test/server:2", "--proxy-image", "caddy:2", "--remove-sentry-dsn"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, containers.SentryDSNFile)); !os.IsNotExist(err) {
		t.Fatal("the DSN survived --remove-sentry-dsn")
	}
}
