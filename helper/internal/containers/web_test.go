package containers

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTheConsoleAndTheAdminPanelAreServedOnlyWhereTheyRun(t *testing.T) {
	dir, c := t.TempDir(), testServerConfig()
	if sites := webSites(c, dir, nil); sites != "" || slices.Contains(c.Hosts(), c.ConsoleHost()) {
		t.Fatalf("a machine without pages serves %q", sites)
	}
	c.Images.Console, c.Images.Admin = "registry.example.test/console:1", "registry.example.test/admin:1"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	sites := webSites(c, dir, map[string]string{"console": "127.0.0.1:3101", "admin": "127.0.0.1:3200"})
	for _, want := range []string{"app.pb.example.test {\n\t" + importCertificate + "\n\treverse_proxy 127.0.0.1:3101 {", "admin.pb.example.test {\n\t" + importCertificate + "\n\treverse_proxy 127.0.0.1:3200 {"} {
		if !strings.Contains(sites, want) {
			t.Errorf("no %q in\n%s", want, sites)
		}
	}
	if !slices.Contains(c.Hosts(), "app.pb.example.test") || !slices.Contains(c.Hosts(), "admin.pb.example.test") {
		t.Errorf("hosts %v", c.Hosts()) // the edge on this machine passes on exactly these
	}

	key, err := ConsoleKey(dir, false)
	if err != nil || key != "" {
		t.Fatalf("asking made a key: %v", err)
	}
	if key, err = ConsoleKey(dir, true); err != nil || len(key) < 40 {
		t.Fatalf("no key: %v", err)
	}
	if again, err := ConsoleKey(dir, true); err != nil || again != key {
		t.Fatalf("another key the second time: %v", err)
	}
	if info, err := os.Stat(webEnvFile(dir)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the key's file: %v", err)
	}
	for _, p := range c.webParts(dir) {
		args := webArgs(c, "o", false, p, 1)
		if strings.Contains(strings.Join(args, " "), key) || !slices.Contains(args, "HOSTNAME=127.0.0.1") || !slices.Contains(args, "PORT="+p.ports[1]) {
			t.Errorf("%s: %v", p.role, args)
		}
	}
}

func TestTheFileStorageHasItsOwnName(t *testing.T) {
	c := ServerConfig{Domain: "boat.example.test", Storage: true}
	if sites := webSites(c, t.TempDir(), nil); !strings.Contains(sites, "s3.boat.example.test {\n\t"+importCertificate+"\n") || !strings.Contains(sites, "reverse_proxy "+storageS3) || !slices.Contains(c.Hosts(), c.FilesHost()) {
		t.Errorf("%q", sites)
	}
}

// The server takes a visitor's address only from pages that hold the key: without it everyone counts as this machine.
func TestBothPagesGetTheClientAddressKey(t *testing.T) {
	dir := t.TempDir()
	c := ServerConfig{Domain: "boat.example.test", Images: ServerImages{Console: "console:1", Admin: "admin:1"}}
	parts := c.webParts(dir)
	if len(parts) != 2 {
		t.Fatalf("parts: %v", parts)
	}
	for _, p := range parts {
		if args := strings.Join(p.env, " "); !strings.Contains(args, "--env-file "+webEnvFile(dir)) {
			t.Fatalf("%s runs without the key: %s", p.role, args)
		}
	}
}

// A page beside a server with a CA of its own trusts it, or nobody could sign in.
func TestAPageTrustsTheServersOwnCA(t *testing.T) {
	dir := t.TempDir()
	c := ServerConfig{Domain: "boat.example.test", TLS: TLSInternal, Images: ServerImages{Console: "console:1"}}
	args := func() string { return strings.Join(c.webParts(dir)[0].env, " ") }
	if strings.Contains(args(), pageCAInContainer) {
		t.Fatal("a CA that is not made yet is mounted")
	}
	if err := os.MkdirAll(filepath.Dir(ProxyCAFile(dir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ProxyCAFile(dir), []byte("a certificate"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := args(); !strings.Contains(got, "--add-host api.boat.example.test:127.0.0.1") || !strings.Contains(got, ProxyCAFile(dir)) || !strings.Contains(got, "NODE_EXTRA_CA_CERTS="+pageCAInContainer) {
		t.Errorf("internal: %s", got)
	}
	c.TLS = TLSACME
	if strings.Contains(args(), pageCAInContainer) {
		t.Error("a CA left from before is trusted with public certificates")
	}
}

// The console may keep a name outside the domain, and a changed setting starts the page again.
func TestThePagesFollowTheirSettings(t *testing.T) {
	dir := t.TempDir()
	c := testServerConfig()
	c.Images.Console, c.Console = "console:1", "console.example.test"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	spec := func() string { return argsSpec(webArgs(c, "o", false, c.webParts(dir)[0], 0)) }
	before := spec()
	if err := WritePrivateFile(PageSettingsFile(dir, "console"), []byte("PAPERBOAT_DOCS_URL=https://docs.example.test\n")); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(c.webParts(dir)[0].env, " ")
	if spec() == before || !strings.Contains(args, "--env-file "+PageSettingsFile(dir, "console")) || !strings.Contains(args, "WORKOS_REDIRECT_URI=https://console.example.test/auth/callback") {
		t.Errorf("%s", args)
	}
	if !slices.Contains(c.Hosts(), "console.example.test") || slices.Contains(c.Hosts(), "app.pb.example.test") {
		t.Errorf("hosts %v", c.Hosts())
	}
	c.Console = "http://console.example.test"
	if c.Validate() == nil {
		t.Error("an address without TLS was accepted")
	}
}

// pbh asks every name for ProbePath after an install; GlitchTip itself answers 404 there.
func TestTheProxyAnswersForTheTracker(t *testing.T) {
	c := ServerConfig{Domain: "boat.example.test", Tracker: "errors.boat.example.test"}
	if sites := webSites(c, t.TempDir(), nil); !slices.Contains(c.Hosts(), c.Tracker) || !strings.Contains(sites, "respond "+c.ProbePath(c.Tracker)+" 200\n") || !strings.Contains(sites, "respond @signup 403\n") {
		t.Error(sites)
	}
}
