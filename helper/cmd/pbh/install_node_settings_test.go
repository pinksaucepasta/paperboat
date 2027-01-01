package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
)

// A node that was added with an install command takes its error tracker from the settings file, as a server's machine does.
func TestANodeReportsToTheTrackerOfTheSettingsFile(t *testing.T) {
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("installer Docker executable required")
	}
	dir := filepath.Join(t.TempDir(), "protected")
	if err := selfhost.Initialize(dir, selfhost.Config{Name: "node", EndpointHost: "203.0.113.10", Listen: "127.0.0.1:38443", Components: []selfhost.Component{
		{Capability: "relay", TCPPort: 31445, QUICPort: 31446, Region: "region", FailureDomain: "domain"}}}); err != nil {
		t.Fatal(err)
	}
	pbh := func(command string, extra ...string) error {
		return run(context.Background(), append([]string{command, "--no-service", "--state-dir", dir, "--relay-image", "example.test/relay:1" + testDigest, "--edge-image", "example.test/edge:1" + testDigest}, extra...), io.Discard)
	}
	const first, second, flagged = "https://key@errors.example.test/1", "https://key@errors.example.test/2", "https://key@errors.example.test/3"
	steps := []struct{ name, file, command, flag, want string }{
		{"install with the file", "PAPERBOAT_SENTRY_DSN=" + first + "\n", "install", "", first},
		{"apply after a change; telemetry off is about Paperboat's own tracker", "PAPERBOAT_TELEMETRY=off\nPAPERBOAT_SENTRY_DSN_FILE=" + writeInput(t, "tracker", second) + "\n", "apply", "", second},
		{"the file does not name one", "PAPERBOAT_TELEMETRY=off\n", "apply", "", second},
		{"the install flag", "PAPERBOAT_TELEMETRY=off\n", "install", "--sentry-dsn=" + flagged, flagged},
		{"the file is before the flag's", "PAPERBOAT_SENTRY_DSN=" + first + "\n", "install", "", first},
	}
	for _, step := range steps {
		useSettings(t, step.file)
		var extra []string
		if step.flag != "" {
			extra = []string{step.flag}
		}
		if err := pbh(step.command, extra...); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if kept, _ := os.ReadFile(filepath.Join(dir, containers.SentryDSNFile)); strings.TrimSpace(string(kept)) != step.want {
			t.Fatalf("%s: the containers get %q", step.name, kept)
		}
	}
	for _, flag := range []string{"--sentry-dsn=" + flagged, "--remove-sentry-dsn"} {
		if err := pbh("install", flag); err == nil || !strings.Contains(err.Error(), "change it there") {
			t.Errorf("a flag against the file: %v", err)
		}
	}
	if err := pbh("apply", "--server-image", "example.test/server:1"+testDigest, "--tls=internal"); err == nil || !strings.Contains(err.Error(), "leave out --server-image, --tls") {
		t.Errorf("flags of a server: %v", err)
	}
	useSettings(t, "PAPERBOAT_HTTPS_PROXY=nonsense\n")
	if err := pbh("apply", "--check"); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_HTTPS_PROXY") {
		t.Errorf("a proxy nobody can use: %v", err)
	}
	useSettings(t, "PAPERBOAT_SENTRY_DSN_FILE=/nonexistent/dsn\n")
	for _, command := range [][]string{{"apply", "--check"}, {"apply"}, {"install"}} {
		if err := pbh(command[0], command[1:]...); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_SENTRY_DSN_FILE") {
			t.Errorf("%v with a file that is not there: %v", command, err)
		}
	}
}
