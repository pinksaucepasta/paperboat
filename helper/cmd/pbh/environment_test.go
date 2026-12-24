package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
)

func settingsFile(t *testing.T, text string) *settings.File {
	t.Helper()
	file, err := settings.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// Nothing but the fixed list comes from the shell; proxies and the error tracker come from the file.
func TestPbhTakesNoSettingFromTheShell(t *testing.T) {
	shell := func(name string) string { return "shell-" + name } // every variable is set
	env := ownEnvironment(shell, nil)
	if len(env) != len(shellKept) || slices.ContainsFunc(env, func(v string) bool { return strings.Contains(v, "PAPERBOAT") || strings.Contains(v, "PROXY") }) {
		t.Fatalf("from the shell: %v", env)
	}
	env = ownEnvironment(shell, settingsFile(t, "PAPERBOAT_DOMAIN=boat.example.test\nPAPERBOAT_HTTPS_PROXY=http://proxy.example.test:3128\nPAPERBOAT_NO_PROXY=10.0.0.0/8\nPAPERBOAT_SENTRY_DSN=https://key@errors.example.test/1\n"))
	for _, want := range []string{"HTTPS_PROXY=http://proxy.example.test:3128", "https_proxy=http://proxy.example.test:3128",
		"NO_PROXY=localhost,127.0.0.1,::1,.boat.example.test,10.0.0.0/8", "PAPERBOAT_SENTRY_DSN=https://key@errors.example.test/1",
		"PAPERBOAT_SENTRY_ENABLED=true", "PAPERBOAT_SENTRY_RELEASE=" + version} {
		if !slices.Contains(env, want) {
			t.Errorf("%s is missing: %v", want, env)
		}
	}
	if slices.ContainsFunc(env, func(v string) bool {
		return strings.HasPrefix(v, "HTTP_PROXY=") || strings.HasPrefix(v, "PAPERBOAT_DOMAIN=")
	}) {
		t.Errorf("too much: %v", env)
	}
}

// The proxy of an install line comes in a file, is used at once and kept, but never replaces the one the owner wrote.
func TestTheProxyOfAnInstallLineIsKept(t *testing.T) {
	previous := settingsPath
	settingsPath = filepath.Join(t.TempDir(), "paperboat.env")
	t.Cleanup(func() { settingsPath = previous })
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy", "NODE_USE_ENV_PROXY"} {
		t.Setenv(name, "")
	}
	line := func(proxy string) (string, error) {
		fs := flag.NewFlagSet("install", flag.ContinueOnError)
		addJoinFlags(fs)
		path := filepath.Join(t.TempDir(), "proxy")
		if err := errors.Join(os.WriteFile(path, []byte(proxy+"\n"), 0o600), fs.Set("proxy-file", path)); err != nil {
			t.Fatal(err)
		}
		return lineProxy(fs)
	}
	for _, bad := range []string{"", "proxy:3128", "socks5://proxy:1", "http://proxy/path", "http://proxy a"} {
		if _, err := line(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	proxy, err := line("http://user:pw@proxy.example.test:3128")
	if err != nil || os.Getenv("HTTPS_PROXY") != proxy || os.Getenv("http_proxy") != proxy {
		t.Fatalf("%q is not used: %v", proxy, err)
	}
	for _, next := range []string{proxy, "http://another.example.test:1"} {
		if err := keepProxy(next, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if got := pbhSetting("PAPERBOAT_HTTPS_PROXY"); got != proxy {
		t.Fatalf("kept %q", got)
	}
}

// An apply that fails leaves the containers' proxy as it was.
func TestAFailedApplyKeepsTheContainersSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.env")
	if err := os.WriteFile(path, []byte("HTTP_PROXY=http://old.example.test:1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused := commandError("refused")
	err := withSettings(context.Background(), dir, settingsFile(t, "PAPERBOAT_HTTP_PROXY=http://new.example.test:1\n"), func() error {
		if now, _ := os.ReadFile(path); !strings.Contains(string(now), "new.example.test") {
			t.Errorf("apply runs with %s", now)
		}
		return refused
	})
	if now, _ := os.ReadFile(path); err != refused || string(now) != "HTTP_PROXY=http://old.example.test:1\n" {
		t.Fatalf("%v, and the file is %q", err, now)
	}
}

func TestMaintenanceRefusesWhatItDoesNotKnow(t *testing.T) {
	for _, args := range [][]string{nil, {"maybe"}, {"off", "--text", "x"}, {"status", "--until", "2h"}, {"on", "now"}} {
		if err := maintenanceCommand(t.Context(), args, io.Discard); !errors.As(err, new(usageError)) {
			t.Errorf("%v: %v", args, err)
		}
	}
	if err := maintenanceCommand(t.Context(), []string{"on", "--state-dir", t.TempDir()}, io.Discard); err == nil || !strings.Contains(err.Error(), "does not run on this machine") {
		t.Errorf("without a server: %v", err)
	}
}
