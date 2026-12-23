package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// serverHarness replaces everything applyServerInstall does to the host: docker (a fake on PATH that knows the image),
// systemd (a recorder that plays the service: `restart` reports the configured image ready, or failed when its name
// contains "bad"), journald, the port check and the public HTTPS probe.
type serverHarness struct {
	dir   string
	mu    sync.Mutex
	calls []string
}

func newServerHarness(t *testing.T) *serverHarness {
	t.Helper()
	h := &serverHarness{dir: filepath.Join(t.TempDir(), "state")}
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$1 $2\" in\n\"image inspect\") echo '{\"Os\":\"linux\",\"Architecture\":\"" + runtime.GOARCH + "\"}' ;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	releases, unit, journal, check, probe, systemctl, schema := containers.ReleasesRoot, serviceUnitFile, setupJournal, hostCheck, serverProbe, systemctlCommand, checkServer
	containers.ReleasesRoot, serviceUnitFile = t.TempDir(), filepath.Join(t.TempDir(), "unit.service")
	checkServer = h.checkServer
	setupJournal = func(context.Context, io.Writer) (bool, error) { return false, nil }
	hostCheck = func(containers.ServerConfig, bool) error { return nil }
	serverProbe = func(context.Context, string, *x509.CertPool) error { return nil }
	systemctlCommand = h.systemctl
	t.Cleanup(func() {
		containers.ReleasesRoot, serviceUnitFile, setupJournal, hostCheck, serverProbe, systemctlCommand, checkServer = releases, unit, journal, check, probe, systemctl, schema
	})
	return h
}

// checkServer plays `paperboat-server schema`: an image named "refuse" fails its configuration check; every check is
// recorded.
func (h *serverHarness) checkServer(_ context.Context, _ string, c containers.ServerConfig, _ containers.ServerInputs) (containers.ServerSchema, error) {
	h.mu.Lock()
	h.calls = append(h.calls, "schema "+c.Images.Server)
	h.mu.Unlock()
	if strings.Contains(c.Images.Server, "refuse") {
		return containers.ServerSchema{}, &containers.ChildExit{Err: errors.New("exit status 1"), LastLine: "PAPERBOAT_DOMAIN is required in production"}
	}
	return containers.ServerSchema{Database: 7, Image: 7}, nil
}

func (h *serverHarness) systemctl(_ context.Context, _ string, args ...string) (string, error) {
	h.mu.Lock()
	h.calls = append(h.calls, strings.Join(args, " "))
	h.mu.Unlock()
	if len(args) > 0 && args[0] == "restart" {
		if c, err := containers.LoadServerConfig(h.dir); err == nil {
			state := "ready"
			if strings.Contains(c.Images.Server, "bad") {
				state = "failed"
			}
			data, _ := json.Marshal(containers.ServerStatus{State: state, ServerImage: c.Images.Server, Detail: "migration failed", At: time.Now().UTC()})
			_ = containers.WritePrivateFile(filepath.Join(h.dir, "server", "status.json"), data)
		}
	}
	return "", nil
}

func (h *serverHarness) count(prefix string) (n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, call := range h.calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

func (h *serverHarness) install(ctx context.Context, image string, existing bool, previous containers.ServerConfig, secrets map[string]string) error {
	c := containers.ServerConfig{Domain: "pb.example.test", Email: "ops@example.test", TLS: containers.TLSACME,
		Images: containers.ServerImages{Server: image, Proxy: "caddy:2"}}
	in := serverInstall{dir: h.dir, config: c, previous: previous, existing: existing, upgrade: containers.DefaultUpgrade}
	if secrets != nil { // a settings file naming exactly these secrets; nil keeps the installation's own
		in.envFile = envFileChange{content: []byte("PAPERBOAT_DOMAIN=pb.example.test\n"), secrets: secrets}
	}
	return applyServerInstall(ctx, in, false, io.Discard)
}

func installSecrets(workos string) map[string]string {
	return map[string]string{"workos-client-id": "client_1", "workos-api-key": workos, "certificates-dns-settings": "cf_token", "database-dsn": testDatabaseURL,
		"diagnostics-access-key": "access", "diagnostics-secret-key": "secret-key"}
}

func TestServerFirstInstallThatDoesNotServeLeavesNothingAndDisablesTheService(t *testing.T) {
	h := newServerHarness(t)
	if err := h.install(t.Context(), "example.test/server:bad", false, containers.ServerConfig{}, installSecrets("sk_1")); err == nil {
		t.Fatal("a server that reports failed was installed")
	}
	if containers.ServerInstalled(h.dir) {
		t.Fatal("a failed first install left server.json (the next run would be an upgrade)")
	}
	if h.count("disable --now") != 1 {
		t.Fatalf("the service stays enabled across a reboot: %v", h.calls)
	}
}

func TestServerFirstInstallThatDoesNotServeRemovesItsEnvFile(t *testing.T) {
	h := newServerHarness(t)
	c := containers.ServerConfig{Domain: "pb.example.test", Email: "ops@example.test", TLS: containers.TLSACME,
		Images: containers.ServerImages{Server: "example.test/server:bad", Proxy: "caddy:2"}}
	in := serverInstall{dir: h.dir, config: c, envFile: envFileChange{content: []byte("PAPERBOAT_MAIL_SITE_URL=https://site.example.test\n"), secrets: installSecrets("sk_1")}}
	if err := applyServerInstall(t.Context(), in, false, io.Discard); err == nil {
		t.Fatal("a server that reports failed was installed")
	}
	if _, err := os.Stat(containers.ServerEnvFile(h.dir)); !os.IsNotExist(err) {
		t.Fatalf("a failed first install left its env file for the next run: %v", err)
	}
}

func TestServerUpgradeThatDoesNotServeRestoresThePreviousRelease(t *testing.T) {
	h := newServerHarness(t)
	if err := h.install(t.Context(), "example.test/server:1", false, containers.ServerConfig{}, installSecrets("sk_old")); err != nil {
		t.Fatal(err)
	}
	previous, err := containers.LoadServerConfig(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	next := installSecrets("sk_new")
	delete(next, "diagnostics-secret-key") // the new settings file drops it: pruned before the new server starts
	if err := h.install(t.Context(), "example.test/server:bad", true, previous, next); err == nil {
		t.Fatal("a failed upgrade reported success")
	}
	if v, _ := containers.ReadServerSecret(h.dir, "diagnostics-secret-key"); v != "secret-key" {
		t.Fatalf("a secret the failed upgrade pruned was not put back: %q", v)
	}
	if c, _ := containers.LoadServerConfig(h.dir); c.Images.Server != "example.test/server:1" {
		t.Fatalf("the previous release was not put back: %+v", c)
	}
	if v, _ := containers.ReadServerSecret(h.dir, "workos-api-key"); v != "sk_old" {
		t.Fatalf("the replaced secret was not restored: %q", v)
	}
	if h.count("restart") != 3 || h.count("disable") != 0 {
		t.Fatalf("want install, failed upgrade, restore; never disable: %v", h.calls)
	}
}

// After ready the post-deploy migration has run: the previous image could not read that schema, so a late HTTPS
// failure reports the error and leaves the new release serving.
func TestServerUpgradeThatServedIsNotRolledBackWhenHTTPSIsLate(t *testing.T) {
	h := newServerHarness(t)
	if err := h.install(t.Context(), "example.test/server:1", false, containers.ServerConfig{}, installSecrets("sk_1")); err != nil {
		t.Fatal(err)
	}
	previous, _ := containers.LoadServerConfig(h.dir)
	serverProbe = func(context.Context, string, *x509.CertPool) error { return io.ErrUnexpectedEOF }
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	err := h.install(ctx, "example.test/server:2", true, previous, nil)
	if err == nil {
		t.Fatal("an unreachable HTTPS endpoint reported success")
	}
	if !errors.As(err, new(servedError)) { // pbh exits servedExitCode, so pbh update and release.py keep it too
		t.Fatalf("a failure after the switch is not marked served: %v", err)
	}
	if c, _ := containers.LoadServerConfig(h.dir); c.Images.Server != "example.test/server:2" {
		t.Fatalf("a release that served was rolled back: %+v", c)
	}
	if h.count("restart") != 2 {
		t.Fatalf("a rollback restarted the service: %v", h.calls)
	}
}

func TestServerUninstallRemovesTheInstallationAndKeepsItWhenDataStays(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := filepath.Join(t.TempDir(), "state")
	if err := containers.WritePrivateFile(filepath.Join(dir, "server.json"), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := containers.TeardownServer(t.Context(), dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("stopping the containers removed the data")
	}
	if err := removeServerLocal(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("--remove-data left the state directory")
	}
}

// Any uninstall leaves nothing under /opt/paperboat that install created (it is the program, not state), and never a
// release the workflow published.
func TestUninstallTakesAwayTheReleaseDirectoriesInstallCreated(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	saved := containers.ReleasesRoot
	t.Cleanup(func() { containers.ReleasesRoot = saved })
	for _, tc := range []struct{ published, removeData bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		published := tc.published
		top := filepath.Join(t.TempDir(), "paperboat")
		containers.ReleasesRoot = filepath.Join(top, "releases")
		if err := os.MkdirAll(filepath.Join(containers.ReleasesRoot, "current"), 0o755); err != nil {
			t.Fatal(err)
		}
		if published {
			if err := os.WriteFile(filepath.Join(containers.ReleasesRoot, "current", "root.json"), []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		dir := filepath.Join(t.TempDir(), "state")
		if err := containers.WritePrivateFile(filepath.Join(dir, "server.json"), []byte("{}")); err != nil {
			t.Fatal(err)
		}
		if err := containers.TeardownServer(t.Context(), dir, tc.removeData); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(top)
		if published && err != nil {
			t.Fatalf("%+v deleted a published release: %v", tc, err)
		}
		if !published && !os.IsNotExist(err) {
			t.Fatalf("%+v left %s: %v", tc, top, err)
		}
	}
}

func TestInstallationFeedFollowsTheInstallationKind(t *testing.T) {
	dir := t.TempDir()
	if _, err := installationFeed(dir); err == nil {
		t.Fatal("an unclaimed node has a feed")
	}
	if err := containers.SaveServerConfig(dir, containers.ServerConfig{Domain: "pb.example.test", Email: "ops@example.test", TLS: containers.TLSACME,
		Images: containers.ServerImages{Server: "s:1", Proxy: "c:2"}}); err != nil {
		t.Fatal(err)
	}
	previous := defaultReleaseURL
	t.Cleanup(func() { defaultReleaseURL = previous })
	defaultReleaseURL = ""
	t.Setenv("PAPERBOAT_SELFHOST_RELEASE_URL", "")
	if _, err := installationFeed(dir); err == nil {
		t.Fatal("a server without a release feed got one")
	}
	defaultReleaseURL = "http://get.example.test/tuf"
	if _, err := installationFeed(dir); err == nil {
		t.Fatal("a plain-HTTP feed accepted")
	}
	defaultReleaseURL = "https://get.example.test/tuf"
	if feed, err := installationFeed(dir); err != nil || feed.url != "https://get.example.test/tuf" {
		t.Fatalf("feed %+v %v", feed, err)
	}
	t.Setenv("PAPERBOAT_SELFHOST_RELEASE_URL", "https://other.example.test/tuf")
	if feed, _ := installationFeed(dir); feed.url != "https://other.example.test/tuf" {
		t.Fatalf("the environment does not override: %+v", feed)
	}
}

func TestInstallReleaseBudgetCoversTheStepsItBounds(t *testing.T) {
	if min := 2*serverPullTimeout + 2*containers.ServerCheckTimeout + serverWait(containers.DefaultUpgrade) + serverHTTPSTimeout + serverRollbackTimeout + serviceCommandTimeout; installReleaseTimeout < min {
		t.Fatalf("budget %v does not cover the steps (%v)", installReleaseTimeout, min)
	}
}

func TestServerInstallPrintsHowToTrustTheInternalCA(t *testing.T) {
	var out strings.Builder
	dir := "/var/lib/example-state"
	c := containers.ServerConfig{Domain: "pb.example.test", Email: "ops@example.test", TLS: containers.TLSInternal}
	printServerDone(&out, serverInstall{dir: dir, config: c})
	ca := containers.ProxyCAFile(dir)
	for _, want := range []string{"sudo cp " + ca + " /usr/local/share/ca-certificates/paperboat.crt && sudo update-ca-certificates", "--control-ca " + ca} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "key") {
		t.Errorf("the output mentions a key:\n%s", out.String())
	}
	out.Reset()
	c.TLS = containers.TLSACME
	printServerDone(&out, serverInstall{dir: dir, config: c})
	if strings.Contains(out.String(), "update-ca-certificates") {
		t.Errorf("a Let's Encrypt install asks clients to trust a CA:\n%s", out.String())
	}
}

// Caddy gets its certificates a few seconds after the server is ready: the first probe fails and a later one must
// still be made (a real install ended in the 5 minute timeout although the certificates were already served).
func TestWaitPublicHTTPSProbesAgainAfterAFailure(t *testing.T) {
	probe := serverProbe
	t.Cleanup(func() { serverProbe = probe })
	calls := 0
	serverProbe = func(context.Context, string, *x509.CertPool) error {
		if calls++; calls == 1 {
			return io.ErrUnexpectedEOF
		}
		return nil
	}
	c := containers.ServerConfig{Domain: "pb.example.test", TLS: containers.TLSACME}
	if err := waitPublicHTTPS(t.Context(), t.TempDir(), c, time.Minute); err != nil {
		t.Fatalf("a failed first probe was never retried: %v", err)
	}
}
