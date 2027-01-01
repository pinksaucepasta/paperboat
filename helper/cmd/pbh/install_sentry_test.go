package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

func sentryFlags(t *testing.T, args ...string) (sentryChange, error) {
	values := valuesFlags{}
	for i := 0; i < len(args); i++ {
		name := strings.TrimPrefix(args[i], "--")
		if name == "remove-sentry-dsn" {
			values[name] = "true"
			continue
		}
		i++
		values[name] = args[i]
	}
	return sentryFromFlags(values)
}

func TestSentryDSNIsStoredOwnerOnlyReplacedAndRemoved(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, containers.SentryDSNFile)
	change, err := sentryFlags(t, "--sentry-dsn", "https://key@glitchtip.example.test/7")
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
	for text, off := range map[string]bool{"PAPERBOAT_TELEMETRY=off\n": true, "PAPERBOAT_DOMAIN=pb.example.test\n": false} {
		useSettings(t, text)
		if change, err = (sentryChange{}).fromSettings(); err != nil || change.apply(dir) != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "reports-off")); (err == nil) != off {
			t.Fatalf("%q: the relay's and edge's reports are off: %v", text, err == nil)
		}
	}
}

func TestSentryDSNRefusesWhatIsNotADSN(t *testing.T) {
	for name, content := range map[string]string{"not a url": "hello", "two lines": "https://k@h/1\nhttps://k@h/2", "file scheme": "file:///etc/passwd", "no host": "https:///1"} {
		if _, err := sentryFlags(t, "--sentry-dsn", content); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := sentryFlags(t, "--sentry-dsn", "https://k@h/1", "--remove-sentry-dsn"); err == nil {
		t.Error("store and remove together accepted")
	}
}
