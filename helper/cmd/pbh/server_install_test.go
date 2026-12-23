package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
)

func TestServerModeFollowsTheFlagOrTheInstallation(t *testing.T) {
	dir := t.TempDir()
	for args, want := range map[string]bool{"--server": true, "-server": true, "--server=true": true, "--server=false": false, "--relay": false, "": false} {
		if got := serverMode(append(strings.Fields(args), "--state-dir", dir)); got != want {
			t.Errorf("serverMode(%q) = %v", args, got)
		}
	}
	if err := containers.SaveServerConfig(dir, containers.ServerConfig{Domain: "pb.example.test", Email: "ops@example.test", TLS: containers.TLSACME, Images: containers.ServerImages{Server: "s:1", Proxy: "c:2"}}); err != nil {
		t.Fatal(err)
	}
	// A rerun and a self-update run plain `pbh install`.
	if !serverMode([]string{"--state-dir", dir}) || !serverMode([]string{"--state-dir=" + dir}) {
		t.Fatal("an existing server installation did not select server mode")
	}
}

func writeInput(t *testing.T, name, value string) string {
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// serverEnvText is a complete settings file: secrets inline and as NAME_FILE.
func serverEnvText(t *testing.T, extra ...string) string {
	return strings.Join(append([]string{"# the server's settings", "PAPERBOAT_DOMAIN=pb.example.test", "PAPERBOAT_OPERATOR_EMAIL=ops@example.test",
		"PAPERBOAT_CERTIFICATES_DNS_PROVIDER=cloudflare", "PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET=pb-diagnostics",
		"PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT=https://s3.example.test", "PAPERBOAT_DIAGNOSTICS_ACCESS_KEY=minioadmin",
		"PAPERBOAT_DIAGNOSTICS_SECRET_KEY_FILE=" + writeInput(t, "dsk", "minioadmin-secret"), "PAPERBOAT_WORKOS_CLIENT_ID=client_123",
		"PAPERBOAT_WORKOS_API_KEY_FILE=" + writeInput(t, "workos", "sk_test_1"), "PAPERBOAT_CERTIFICATES_DNS_SETTINGS_FILE=" + writeInput(t, "dns", `{"api_token":"cf_token_1"}`),
		"PAPERBOAT_DATABASE_DSN_FILE=" + writeInput(t, "dsn", testDatabaseURL)}, extra...), "\n")
}

func serverInstallArgs(t *testing.T, dir string, extra ...string) []string {
	args := []string{"install", "--server", "--no-service", "--state-dir", dir, "--env-file", writeInput(t, "server.env", serverEnvText(t)),
		"--server-image", "example.test/server:1", "--proxy-image", "caddy:2"}
	return append(args, extra...)
}

const testDatabaseURL = "postgres://paperboat:pw@db.example.test:5432/paperboat?sslmode=verify-full"

func secretValue(t *testing.T, dir, name string) string {
	value, err := containers.ReadServerSecret(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestServerInstallWritesConfigAndSecretsApart(t *testing.T) {
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := run(context.Background(), serverInstallArgs(t, dir), io.Discard); err != nil {
		t.Fatal(err)
	}
	c, err := containers.LoadServerConfig(dir)
	if err != nil || c.Domain != "pb.example.test" || c.Images.Server != "example.test/server:1" {
		t.Fatalf("config %+v %v", c, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, containers.ServerConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(containers.ServerEnvFile(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"sk_test_1", "cf_token_1", "pw@db", "minioadmin", "client_123"} {
		if strings.Contains(string(raw), secret) || strings.Contains(string(env), secret) {
			t.Fatalf("secret %q in server.json or the settings file", secret)
		}
	}
	if secretValue(t, dir, "workos-api-key") != "sk_test_1" || secretValue(t, dir, "workos-client-id") != "client_123" || secretValue(t, dir, "database-dsn") != testDatabaseURL ||
		secretValue(t, dir, "diagnostics-access-key") != "minioadmin" {
		t.Fatal("secrets not stored")
	}
	want := "PAPERBOAT_DATABASE_DSN_FILE=" + filepath.Join(containers.ServerSecretsDir(dir), "database-dsn") + "\n"
	if !strings.Contains(string(env), want) || !strings.Contains(string(env), "PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET=pb-diagnostics\n") {
		t.Fatalf("settings file:\n%s", env)
	}
}

func TestServerInstallRerunKeepsIdentityAndReplacesTheWholeFile(t *testing.T) {
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := run(context.Background(), serverInstallArgs(t, dir), io.Discard); err != nil {
		t.Fatal(err)
	}
	rerun := func(extra ...string) error {
		return run(context.Background(), append([]string{"install", "--no-service", "--state-dir", dir, "--server-image", "example.test/server:2", "--proxy-image", "caddy:2"}, extra...), io.Discard)
	}
	// A plain rerun (what a self-update runs) takes the new images and keeps the settings.
	before, _ := os.ReadFile(containers.ServerEnvFile(dir))
	if err := rerun(); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if after, _ := os.ReadFile(containers.ServerEnvFile(dir)); string(after) != string(before) {
		t.Fatal("a rerun without --env-file changed the settings")
	}
	if c, err := containers.LoadServerConfig(dir); err != nil || c.Images.Server != "example.test/server:2" || c.Email != "ops@example.test" {
		t.Fatalf("after rerun %+v %v", c, err)
	}
	// A new file replaces the whole file: a rotated secret, and one it no longer names is gone.
	text := strings.Replace(serverEnvText(t), "PAPERBOAT_DIAGNOSTICS_ACCESS_KEY=minioadmin", "PAPERBOAT_DIAGNOSTICS_ACCESS_KEY=rotated", 1)
	text = strings.Replace(text, "PAPERBOAT_WORKOS_CLIENT_ID=client_123\n", "", 1)
	if err := rerun("--env-file", writeInput(t, "next.env", text)); err != nil {
		t.Fatal(err)
	}
	if secretValue(t, dir, "diagnostics-access-key") != "rotated" || secretValue(t, dir, "workos-client-id") != "" || secretValue(t, dir, "database-dsn") != testDatabaseURL {
		t.Fatal("a new settings file must replace the secrets it names and drop the ones it does not")
	}
	for _, conflict := range []string{"PAPERBOAT_DOMAIN=other.example.test", "PAPERBOAT_OPERATOR_EMAIL=else@example.test"} {
		key := strings.Split(conflict, "=")[0]
		lines := []string{}
		for _, line := range strings.Split(serverEnvText(t), "\n") {
			if !strings.HasPrefix(line, key+"=") {
				lines = append(lines, line)
			}
		}
		if err := rerun("--env-file", writeInput(t, "conflict.env", strings.Join(append(lines, conflict), "\n"))); err == nil || !strings.Contains(err.Error(), "cannot change") {
			t.Errorf("rerun accepted %s: %v", conflict, err)
		}
	}
	if c, _ := containers.LoadServerConfig(dir); c.Domain != "pb.example.test" {
		t.Fatal("a refused rerun changed the installation")
	}
}

func TestServerInstallNeedsTheSettingsFile(t *testing.T) {
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	dir := filepath.Join(t.TempDir(), "state")
	err := run(context.Background(), []string{"install", "--server", "--no-service", "--state-dir", dir, "--server-image", "s:1", "--proxy-image", "c:2"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--env-file") {
		t.Fatalf("an install without --env-file: %v", err)
	}
	for _, removed := range []string{"--domain", "--email", "--database-url-file", "--sentry-dsn", "--diagnostics-bucket"} {
		if err := run(context.Background(), append(serverInstallArgs(t, dir), removed, "x"), io.Discard); err == nil {
			t.Errorf("%s is still a flag", removed)
		}
	}
	if containers.ServerInstalled(dir) {
		t.Fatal("a refused install wrote a configuration")
	}
}

func TestServerInstallRefusesAHostRunningARelayOrEdge(t *testing.T) {
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	dir := filepath.Join(t.TempDir(), "state")
	cfg := selfhost.Config{Name: "n", EndpointHost: "203.0.113.10", Listen: "127.0.0.1:38443", Components: []selfhost.Component{{Capability: "relay", TCPPort: 31445, QUICPort: 31446, Region: "r", FailureDomain: "f"}}}
	if err := selfhost.Initialize(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), serverInstallArgs(t, dir), io.Discard); err == nil || !strings.Contains(err.Error(), "relay or edge") {
		t.Fatalf("install over a relay: %v", err)
	}
}

func TestServerInstallTLSInternalNeedsNoDNSAndACertificateAuthorityOfItsOwn(t *testing.T) {
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	dir := filepath.Join(t.TempDir(), "state")
	args := serverInstallArgs(t, dir, "--tls", "internal")
	if err := run(context.Background(), args, io.Discard); err != nil {
		t.Fatal(err)
	}
	if c, err := containers.LoadServerConfig(dir); err != nil || c.TLS != containers.TLSInternal {
		t.Fatalf("config %+v %v", c, err)
	}
	bad := append([]string{}, args...)
	for i, a := range bad {
		if a == "internal" {
			bad[i] = "selfsigned"
		}
	}
	if err := run(context.Background(), bad, io.Discard); err == nil {
		t.Fatal("an unknown --tls accepted")
	}
}

func TestServerHostRefusesRelayAndEdgeBeforeChangingAnything(t *testing.T) {
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := run(context.Background(), serverInstallArgs(t, dir), io.Discard); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, containers.ServerConfigFile))
	for _, mode := range []string{"--relay", "--edge", "--both"} {
		for _, args := range [][]string{{"install", "--no-service", "--state-dir", dir, mode}, {"install", "--server", "--no-service", "--state-dir", dir, mode}} {
			err := run(context.Background(), args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), "separate host") {
				t.Errorf("%v: want a refusal naming a separate host, got %v", args, err)
			}
		}
	}
	if after, _ := os.ReadFile(filepath.Join(dir, containers.ServerConfigFile)); string(after) != string(before) {
		t.Fatal("a refused install changed the server configuration")
	}
}
