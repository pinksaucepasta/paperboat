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
	if err := containers.SaveServerConfig(dir, containers.ServerConfig{Domain: "pb.example.test", Email: "ops@example.test", DiagnosticsRegion: "us-east-1", DiagnosticsBucket: "pb-diagnostics", DiagnosticsEndpoint: "https://s3.example.test", TLS: containers.TLSACME, DNSZoneID: "z", Images: containers.ServerImages{Server: "s:1", Proxy: "c:2"}}); err != nil {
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

func serverInstallArgs(t *testing.T, dir string, extra ...string) []string {
	args := []string{"install", "--server", "--no-service", "--state-dir", dir, "--domain", "pb.example.test", "--email", "ops@example.test",
		"--dns-zone-id", "zone123", "--diagnostics-bucket", "pb-diagnostics", "--diagnostics-endpoint", "https://s3.example.test",
		"--diagnostics-access-key-file", writeInput(t, "dak", "minioadmin"), "--diagnostics-secret-key-file", writeInput(t, "dsk", "minioadmin-secret"), "--workos-client-id", "client_123", "--workos-api-key-file", writeInput(t, "workos", "sk_test_1"),
		"--dns-token-file", writeInput(t, "dns", "cf_token_1"), "--database-url-file", writeInput(t, "dsn", testDatabaseURL),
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
	for _, secret := range []string{"sk_test_1", "cf_token_1", "pw@db"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("secret %q in server.json", secret)
		}
	}
	if secretValue(t, dir, containers.SecretWorkOSAPIKey) != "sk_test_1" || secretValue(t, dir, containers.SecretWorkOSClientID) != "client_123" || secretValue(t, dir, containers.SecretDatabaseURL) != testDatabaseURL {
		t.Fatal("inputs not stored")
	}
}

func TestServerInstallRerunKeepsIdentityAndTakesNewSecrets(t *testing.T) {
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := run(context.Background(), serverInstallArgs(t, dir), io.Discard); err != nil {
		t.Fatal(err)
	}
	// A plain rerun (what a self-update runs) takes the new images and keeps everything else.
	if err := run(context.Background(), []string{"install", "--no-service", "--state-dir", dir, "--server-image", "example.test/server:2", "--proxy-image", "caddy:2",
		"--workos-api-key-file", writeInput(t, "rotated", "sk_test_2")}, io.Discard); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	c, err := containers.LoadServerConfig(dir)
	if err != nil || c.Images.Server != "example.test/server:2" || c.DNSZoneID != "zone123" || c.DiagnosticsBucket != "pb-diagnostics" || c.Email != "ops@example.test" {
		t.Fatalf("after rerun %+v %v", c, err)
	}
	if secretValue(t, dir, containers.SecretWorkOSAPIKey) != "sk_test_2" || secretValue(t, dir, containers.SecretDatabaseURL) != testDatabaseURL {
		t.Fatal("a rerun must replace a given secret and keep the others")
	}
	for _, conflict := range [][]string{{"--domain", "other.example.test"}, {"--email", "else@example.test"}} {
		args := append([]string{"install", "--no-service", "--state-dir", dir, "--server-image", "example.test/server:3", "--proxy-image", "caddy:2"}, conflict...)
		if err := run(context.Background(), args, io.Discard); err == nil {
			t.Errorf("rerun accepted %v", conflict)
		}
	}
	if c, _ := containers.LoadServerConfig(dir); c.Images.Server != "example.test/server:2" {
		t.Fatal("a refused rerun changed the installation")
	}
}

func TestServerInstallNamesWhatIsMissingWithoutATerminal(t *testing.T) {
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	dir := filepath.Join(t.TempDir(), "state")
	err := run(context.Background(), []string{"install", "--server", "--no-service", "--state-dir", dir, "--domain", "pb.example.test", "--server-image", "s:1", "--proxy-image", "c:2"}, io.Discard)
	for _, flag := range []string{"--email", "--workos-client-id", "--workos-api-key-file", "--database-url-file", "--diagnostics-bucket", "--diagnostics-endpoint", "--dns-zone-id", "--dns-token-file", "--diagnostics-access-key-file", "--diagnostics-secret-key-file"} {
		if err == nil || !strings.Contains(err.Error(), flag) {
			t.Fatalf("error %v does not name %s", err, flag)
		}
	}
	if containers.ServerInstalled(dir) {
		t.Fatal("a refused install wrote a configuration")
	}
}

func TestServerInstallPromptsOnATerminal(t *testing.T) {
	c := containers.ServerConfig{}
	secrets := map[string]string{}
	in := strings.NewReader("PB.Example.test.\nops@example.test\npb-diagnostics\nhttps://s3.example.test\nzone9\nclient_1\nsk_1\ncf_1\npostgres://u:p@db.example.test/pb\nakey123\nskey12345\n")
	if err := promptServerInputs(t.TempDir(), &c, secrets, in, io.Discard, true); err != nil {
		t.Fatal(err)
	}
	if c.Domain != "pb.example.test" || c.Email != "ops@example.test" {
		t.Fatalf("config %+v", c)
	}
	if secrets[containers.SecretWorkOSClientID] != "client_1" || secrets[containers.SecretWorkOSAPIKey] != "sk_1" || secrets[containers.SecretDatabaseURL] != "postgres://u:p@db.example.test/pb" {
		t.Fatalf("secrets %v", secrets)
	}
}

func TestServerSecretsMustAddUp(t *testing.T) {
	dir := t.TempDir()
	base := map[string]string{containers.SecretWorkOSClientID: "c", containers.SecretWorkOSAPIKey: "k", containers.SecretDNSToken: "t", containers.SecretDatabaseURL: "postgres://d", containers.SecretDiagAccessKey: "a", containers.SecretDiagSecretKey: "s"}
	c := containers.ServerConfig{}
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	if err := checkServerSecrets(dir, c, with(nil)); err != nil {
		t.Fatal(err)
	}
	if checkServerSecrets(dir, c, with(map[string]string{containers.SecretStripeAPIKey: "sk"})) == nil {
		t.Error("Stripe without its webhook secret accepted")
	}
	if checkServerSecrets(dir, c, with(map[string]string{containers.SecretResendAPIKey: "re"})) == nil {
		t.Error("email sending without --mail-from accepted")
	}
	delete(base, containers.SecretDNSToken)
	if err := checkServerSecrets(dir, c, with(nil)); err == nil || !strings.Contains(err.Error(), "--dns-token-file") {
		t.Errorf("an install without the Cloudflare token accepted or unnamed: %v", err)
	}
	base[containers.SecretDNSToken] = "t"
	delete(base, containers.SecretDiagAccessKey)
	if err := checkServerSecrets(dir, c, with(nil)); err == nil || !strings.Contains(err.Error(), "--diagnostics-access-key-file") {
		t.Errorf("an install without the diagnostics store accepted or unnamed: %v", err)
	}
	base[containers.SecretDiagAccessKey] = "a"
	delete(base, containers.SecretDatabaseURL)
	if checkServerSecrets(dir, c, with(nil)) == nil {
		t.Error("an install without a database accepted")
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
	args := []string{"install", "--server", "--no-service", "--state-dir", dir, "--domain", "pb.example.test", "--email", "ops@example.test", "--tls", "internal",
		"--dns-zone-id", "zone123", "--dns-token-file", writeInput(t, "dns", "cf_token_1"), "--workos-client-id", "client_123", "--workos-api-key-file", writeInput(t, "workos", "sk_test_1"), "--database-url-file", writeInput(t, "dsn", testDatabaseURL),
		"--diagnostics-bucket", "pb-diagnostics", "--diagnostics-endpoint", "https://minio.example.test:9000",
		"--diagnostics-access-key-file", writeInput(t, "dak", "minioadmin"), "--diagnostics-secret-key-file", writeInput(t, "dsk", "minioadmin-secret"),
		"--server-image", "example.test/server:1", "--proxy-image", "caddy:2"}
	if err := run(context.Background(), args, io.Discard); err != nil {
		t.Fatal(err)
	}
	if c, err := containers.LoadServerConfig(dir); err != nil || c.TLS != containers.TLSInternal || c.DiagnosticsEndpoint != "https://minio.example.test:9000" || c.DiagnosticsRegion != "us-east-1" {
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

func TestServerSecretsAreNeverCommandLineFlags(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	err := run(context.Background(), []string{"install", "--server", "--no-service", "--state-dir", dir, "--database-url", "postgres://u:pw@db.example.test/pb"}, io.Discard)
	if err == nil || strings.Contains(err.Error(), "pw@db") {
		t.Fatalf("a secret as a plain flag: %v", err)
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
