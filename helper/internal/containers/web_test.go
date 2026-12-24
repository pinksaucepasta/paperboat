package containers

import (
	"os"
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
	for _, want := range []string{"app.pb.example.test {\n\treverse_proxy 127.0.0.1:3101 {", "admin.pb.example.test {\n\treverse_proxy 127.0.0.1:3200 {"} {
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
		if p.role == "admin" && slices.Contains(args, "--env-file") {
			t.Error("the admin panel got the console's key")
		}
	}
}

func TestTheFileStorageHasItsOwnName(t *testing.T) {
	c := ServerConfig{Domain: "boat.example.test", Storage: true}
	if sites := webSites(c, t.TempDir(), nil); !strings.Contains(sites, "files.boat.example.test {") || !strings.Contains(sites, "reverse_proxy "+storageS3) || !slices.Contains(c.Hosts(), c.FilesHost()) {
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
