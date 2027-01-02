package containers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testServerConfig() ServerConfig {
	return ServerConfig{Domain: "pb.example.test", Email: "ops@example.test", TLS: TLSACME,
		Images: ServerImages{Server: "registry.example.test/server:1", Proxy: "caddy:2"}}
}

func TestServerConfigValidateRefusesWhatReachesCommandLines(t *testing.T) {
	if err := testServerConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*ServerConfig){
		"uppercase domain":        func(c *ServerConfig) { c.Domain = "PB.example.test" },
		"single label":            func(c *ServerConfig) { c.Domain = "localhost" },
		"domain with port":        func(c *ServerConfig) { c.Domain = "pb.example.test:443" },
		"ip domain":               func(c *ServerConfig) { c.Domain = "10.0.0.1" },
		"email with brace":        func(c *ServerConfig) { c.Email = "a}@example.test" },
		"email with name":         func(c *ServerConfig) { c.Email = "Ops <ops@example.test>" },
		"unknown tls":             func(c *ServerConfig) { c.TLS = "selfsigned" },
		"empty tls":               func(c *ServerConfig) { c.TLS = "" },
		"missing server image":    func(c *ServerConfig) { c.Images.Server = "" },
		"admin panel over http":   func(c *ServerConfig) { c.Admin = "http://panel.example.test" },
		"one name for both pages": func(c *ServerConfig) { c.Admin = c.ConsoleHost() },
		"storage at the API":      func(c *ServerConfig) { c.Files = c.APIHost() },
		"tracker at the storage":  func(c *ServerConfig) { c.Tracker = c.FilesHost() },
		"API with a path":         func(c *ServerConfig) { c.API = "https://api.example.test/v1" },
		"storage with a port":     func(c *ServerConfig) { c.Files = "s3.example.test:443" },
		"image with space":        func(c *ServerConfig) { c.Images.Proxy = "caddy 2" },
	} {
		c := testServerConfig()
		change(&c)
		if c.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestServerConfigTLSInternalUsesItsOwnCA(t *testing.T) {
	c := testServerConfig()
	c.TLS = TLSInternal
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	file := caddyfile(c, serverRoute{Serving: serverSlots["a"]})
	for _, want := range []string{"local_certs", "skip_install_trust", "admin " + proxyAdmin} {
		if !strings.Contains(file, want) {
			t.Errorf("internal Caddyfile lacks %q:\n%s", want, file)
		}
	}
	if strings.Contains(caddyfile(testServerConfig(), serverRoute{Serving: serverSlots["a"]}), "local_certs") {
		t.Error("an ACME install uses the internal CA")
	}
}

func TestServeServerStopRequestedBySystemdIsNotAFailure(t *testing.T) {
	fakeDocker(t)
	healthyServer(t)
	dir := t.TempDir()
	if err := SaveServerConfig(dir, testServerConfig()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- ServeServer(ctx, dir, io.Discard) }()
	for i := 0; i < 1000; i++ {
		if status, err := ReadServerStatus(dir); err == nil && status.State == "ready" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("a requested stop returned %v", err)
	}
}

func TestServerConfigAndSecretsAreOwnerOnlyAndApart(t *testing.T) {
	dir := t.TempDir()
	c := testServerConfig()
	if err := SaveServerConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	if err := WriteServerSecret(dir, "workos-api-key", "sk_test_secret\n"); err != nil {
		t.Fatal(err)
	}
	if WriteServerSecret(dir, "session-keys", " ") == nil || WriteServerSecret(dir, "session-keys", "a\x00b") == nil {
		t.Fatal("an empty or binary secret was accepted")
	}
	if err := WriteServerSecret(dir, "session-keys", "current:a\nold:b"); err != nil {
		t.Fatalf("a key ring of several lines: %v", err)
	}
	for _, path := range []string{filepath.Join(dir, ServerConfigFile), filepath.Join(ServerSecretsDir(dir), "workos-api-key")} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", path, info.Mode(), err)
		}
	}
	got, err := LoadServerConfig(dir)
	if err != nil || got.Domain != c.Domain || got.Images != c.Images {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if secret, err := ReadServerSecret(dir, "workos-api-key"); err != nil || secret != "sk_test_secret" {
		t.Fatalf("secret %q %v", secret, err)
	}
	if missing, err := ReadServerSecret(dir, "stripe-api-key"); err != nil || missing != "" {
		t.Fatalf("an absent secret: %q %v", missing, err)
	}
	if err := os.Chmod(filepath.Join(dir, ServerConfigFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadServerConfig(dir); err == nil {
		t.Fatal("a world-readable configuration was loaded")
	}
}

// The server gets every secret by path: no secret value is on a docker command line, where ps and docker inspect
// show it.
func TestServerContainersTakeSecretsByPath(t *testing.T) {
	dir := t.TempDir()
	publishTestReleases(t)
	c := testServerConfig()
	for name, value := range map[string]string{"workos-api-key": "sk_live_value", "certificates-dns-settings": "cf_token_value",
		"database-dsn": "postgres://paperboat:pgpassvalue@db.example.test/paperboat", "diagnostics-access-key": "diagaccessvalue"} {
		if err := WriteServerSecret(dir, name, value); err != nil {
			t.Fatal(err)
		}
	}
	settings := func(lines ...string) {
		t.Helper()
		if err := WritePrivateFile(ServerEnvFile(dir), []byte(strings.Join(lines, "\n")+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	settings("PAPERBOAT_DATABASE_DSN_FILE="+filepath.Join(ServerSecretsDir(dir), "database-dsn"), "PAPERBOAT_DOMAIN=pb.example.test")
	server := strings.Join(serverArgs(dir, c, "owner", false, serverRun{slot: "a", in: LiveServerInputs(dir)}), " ")
	migrate := strings.Join(serverArgs(dir, c, "owner", false, serverRun{command: []string{"migrate"}, in: LiveServerInputs(dir)}), " ")
	proxy := strings.Join(proxyArgs(dir, c, "owner", false), " ")
	for _, args := range []string{server, migrate, proxy} {
		for _, value := range []string{"sk_live_value", "cf_token_value", "pgpassvalue", "diagaccessvalue"} {
			if strings.Contains(args, value) {
				t.Fatalf("secret %q on a command line: %s", value, args)
			}
		}
	}
	for _, want := range []string{"--env-file " + ServerEnvFile(dir), "PAPERBOAT_RELEASE_DIRECTORY=/srv/paperboat-releases/current",
		"PAPERBOAT_TRUSTED_PROXY_CIDRS=127.0.0.1/32,::1/128", "PAPERBOAT_SENTRY_ENABLED=false", "--cap-drop ALL", "--read-only",
		"src=" + ServerSecretsDir(dir) + ",dst=" + ServerSecretsDir(dir) + ",readonly", "/usr/local/bin/paperboat-server serve"} {
		if !strings.Contains(server, want) {
			t.Errorf("server args lack %q: %s", want, server)
		}
	}
	if !strings.Contains(migrate, "run --rm") || !strings.HasSuffix(migrate, "paperboat-server migrate") {
		t.Errorf("migrate args: %s", migrate)
	}
	// Error reporting is on only with the owner's own DSN in the settings file.
	settings("PAPERBOAT_DOMAIN=pb.example.test", "PAPERBOAT_SENTRY_DSN_FILE="+filepath.Join(ServerSecretsDir(dir), "sentry-dsn"))
	if server := strings.Join(serverArgs(dir, c, "owner", false, serverRun{slot: "a", in: LiveServerInputs(dir)}), " "); !strings.Contains(server, "PAPERBOAT_SENTRY_ENABLED=true") {
		t.Errorf("the owner's DSN does not turn reporting on: %s", server)
	}
	ReleaseHost = "get.example.test" // Paperboat's own, as on every self-hosted server
	if args := strings.Join(serverArgs(dir, c, "owner", false, serverRun{slot: "a", in: LiveServerInputs(dir)}), " "); strings.Contains(args, "RELEASE_DIRECTORY") {
		t.Errorf("a server with no published release origin is told to watch one: %s", args)
	}
	if !strings.Contains(proxy, "--cap-add NET_BIND_SERVICE") || !strings.HasSuffix(proxy, "caddy:2") {
		t.Errorf("proxy args: %s", proxy)
	}
	if !strings.Contains(server, "src="+ReleasesRoot+",dst=/srv/paperboat-releases,readonly") || !strings.Contains(proxy, "src="+ReleasesRoot+",dst=/srv/paperboat-releases,readonly") {
		t.Errorf("the release origin is not mounted read-only: %s %s", server, proxy)
	}
	// On a self-hosted server there is no download name: nothing to point at this machine.
	if file := caddyfile(c, serverRoute{Serving: serverSlots["a"]}); !strings.Contains(file, "api.pb.example.test {") || strings.Contains(file, "get.") || len(c.Hosts()) != 1 {
		t.Errorf("Caddyfile without releases:\n%s", file)
	}
	publishTestReleases(t)
	if file := caddyfile(c, serverRoute{Serving: serverSlots["a"]}); !strings.Contains(file, "api.pb.example.test {") || !strings.Contains(file, "get.pb.example.test {") || !strings.Contains(file, "root * /srv/paperboat-releases/current") ||
		!strings.Contains(file, "email ops@example.test") || strings.Count(file, "reverse_proxy "+serverSlots["a"]+" {") != 2 || strings.Contains(file, "lb_policy") {
		t.Errorf("Caddyfile:\n%s", file)
	}
}

// publishTestReleases makes this installation the one that publishes the releases.
func publishTestReleases(t *testing.T) {
	t.Helper()
	root, host := ReleasesRoot, ReleaseHost
	ReleasesRoot, ReleaseHost = t.TempDir(), "get."+testServerConfig().Domain
	t.Cleanup(func() { ReleasesRoot, ReleaseHost = root, host })
}

// An empty machine is ready for the first release after one pbh apply: the workflow refuses a tuf directory without a list in
// it, and needs the staging directory. A self-hosted server gets neither.
func TestOnlyPaperboatsOwnServerIsReadyForTheFirstRelease(t *testing.T) {
	publishTestReleases(t)
	made := func() string {
		if err := MakeReleaseDirs(testServerConfig()); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(ReleasesRoot)
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		if inside, err := os.ReadDir(filepath.Join(ReleasesRoot, "current")); err != nil || len(inside) != 0 {
			t.Errorf("current holds %v (%v)", inside, err)
		}
		return strings.Join(names, " ")
	}
	if got := made(); got != "current staging" {
		t.Errorf("own server: %s", got)
	}
	ReleasesRoot, ReleaseHost = t.TempDir(), "get.example.test"
	if got := made(); got != "current" {
		t.Errorf("self-hosted server: %s", got)
	}
}

// fakeDocker installs a docker on PATH that records each call. A migrate run (`run --rm`) exits with MIGRATE_EXIT
// (MIGRATE_PRE_EXIT for the pre-deployment phase).
func fakeDocker(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	script := `#!/bin/sh
echo "$@" >> "$FIXTURE_LOG"
case "$1 $2" in
"run --rm")
  case "$*" in *--pre-deploy*) exit "${MIGRATE_PRE_EXIT:-0}" ;; esac
  exit "${MIGRATE_EXIT:-0}" ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FIXTURE_LOG", log)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	previous := journalSocket
	journalSocket = filepath.Join(bin, "no-journal")
	releases := ReleasesRoot
	ReleasesRoot = t.TempDir()
	if err := os.Mkdir(filepath.Join(ReleasesRoot, "current"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { journalSocket, ReleasesRoot = previous, releases })
	return log
}

func calls(t *testing.T, log string) []string {
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func indexOf(lines []string, match func(string) bool) int {
	for i, line := range lines {
		if match(line) {
			return i
		}
	}
	return -1
}

func healthyServer(t *testing.T) {
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	t.Cleanup(health.Close)
	previous := serverURL
	serverURL = func(_, path string) string { return health.URL + path }
	t.Cleanup(func() { serverURL = previous })
}

func TestServeServerStartsNothingWhenTheMigrationFails(t *testing.T) {
	log := fakeDocker(t)
	healthyServer(t)
	t.Setenv("MIGRATE_PRE_EXIT", "3")
	dir := t.TempDir()
	if err := SaveServerConfig(dir, testServerConfig()); err != nil {
		t.Fatal(err)
	}
	err := ServeServer(t.Context(), dir, io.Discard)
	if !errors.Is(err, ErrMigrate) {
		t.Fatalf("ServeServer = %v, want ErrMigrate", err)
	}
	lines := calls(t, log)
	if i := indexOf(lines, func(l string) bool {
		return strings.HasPrefix(l, "run -d") && strings.Contains(l, "paperboat-server serve")
	}); i >= 0 {
		t.Fatalf("the server started after a failed migration: %q", lines[i])
	}
	if i := indexOf(lines, func(l string) bool { return strings.HasPrefix(l, "run -d") && strings.Contains(l, "caddy:2") }); i >= 0 {
		t.Fatalf("the proxy started after a failed migration: %q", lines[i])
	}
	status, err := ReadServerStatus(dir)
	if err != nil || status.State != "failed" || !strings.Contains(status.Detail, "migration") {
		t.Fatalf("status %+v %v", status, err)
	}
}

func TestServeServerOrdersDatabaseMigrationServerProxy(t *testing.T) {
	log := fakeDocker(t)
	healthyServer(t)
	dir := t.TempDir()
	c := testServerConfig()
	if err := SaveServerConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- ServeServer(ctx, dir, io.Discard) }()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if status, err := ReadServerStatus(dir); err == nil && status.State == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the server never reported ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	lines := calls(t, log)
	order := []func(string) bool{
		func(l string) bool {
			return strings.HasPrefix(l, "run --rm") && strings.HasSuffix(l, "migrate --pre-deploy")
		},
		func(l string) bool {
			return strings.HasPrefix(l, "run -d") && strings.HasSuffix(l, "paperboat-server serve")
		},
		func(l string) bool {
			return strings.HasPrefix(l, "run --rm") && strings.HasSuffix(l, "paperboat-server migrate")
		},
		func(l string) bool { return strings.HasPrefix(l, "run -d") && strings.HasSuffix(l, "caddy:2") },
	}
	last := -1
	for step, match := range order {
		i := indexOf(lines, match)
		if i <= last {
			t.Fatalf("step %d out of order (at %d after %d): %q", step, i, last, lines)
		}
		last = i
	}
	if data, err := os.ReadFile(caddyfilePath(dir)); err != nil || string(data) != caddyfile(c, serverRoute{Serving: serverSlots["a"]}) {
		t.Fatalf("Caddyfile not written: %v", err)
	}
}

// The operator's settings file is read first and pbh's own --env after it, so a flag beats the file.
func TestServerEnvFileComesBeforePbhsOwnSettings(t *testing.T) {
	dir, c := t.TempDir(), testServerConfig()
	if strings.Contains(strings.Join(serverArgs(dir, c, "owner", false, serverRun{slot: "a", in: LiveServerInputs(dir)}), " "), "--env-file") {
		t.Fatal("an env file is passed without the operator's file")
	}
	if err := WritePrivateFile(ServerEnvFile(dir), []byte("PAPERBOAT_ISSUER=x\n")); err != nil {
		t.Fatal(err)
	}
	for _, migrate := range []bool{false, true} {
		run := serverRun{slot: "a", in: LiveServerInputs(dir)}
		if migrate {
			run = serverRun{command: []string{"migrate"}, in: LiveServerInputs(dir)}
		}
		args := serverArgs(dir, c, "owner", false, run)
		file, first := indexOf(args, func(a string) bool { return a == "--env-file" }), indexOf(args, func(a string) bool { return a == "--env" })
		if file < 0 || first < 0 || file > first || args[file+1] != ServerEnvFile(dir) {
			t.Fatalf("migrate=%v: --env-file must precede --env: %v", migrate, args)
		}
	}
}

// The API site keeps production's proxy rules: only read-only lists are compressed, and /v1/edge/* requests
// are logged at the proxy with their headers dropped; the download site has neither.
func TestServerProxyCompressesListsAndLogsEdgeControlOnTheAPISiteOnly(t *testing.T) {
	publishTestReleases(t)
	file := caddyfile(testServerConfig(), serverRoute{Serving: serverSlots["a"]})
	api, download, found := strings.Cut(file, "get.pb.example.test {")
	if !found {
		t.Fatalf("no download site:\n%s", file)
	}
	for _, want := range []string{"encode @compressible zstd gzip", "@not_edge not path /v1/edge/*", "log_skip @not_edge",
		"log edge_control {", "output file /data/access/edge-control.log {", "request>headers delete", "resp_headers delete"} {
		if strings.Count(api, want) != 1 || strings.Contains(download, want) {
			t.Errorf("%q must be once in the API site and not in the download site:\n%s", want, file)
		}
	}
}

// The server trusts only pbh's loopback proxy, which replaces X-Forwarded-For: an operator's file cannot widen it.
func TestServerTrustsOnlyPbhsLoopbackProxy(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "env")
	if err := os.WriteFile(file, []byte("PAPERBOAT_TRUSTED_PROXY_CIDRS=203.0.113.0/24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(serverArgs(dir, testServerConfig(), "x", false, serverRun{slot: "a", in: ServerInputs{EnvFile: file}}), " ")
	trust := strings.Index(args, "--env PAPERBOAT_TRUSTED_PROXY_CIDRS=127.0.0.1/32,::1/128")
	if trust < 0 || strings.Index(args, "--env-file") > trust {
		t.Fatalf("pbh's loopback trust does not come after the operator's file: %s", args)
	}
}
