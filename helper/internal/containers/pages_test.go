package containers

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// A machine with only the console serves its name and nothing of the server's, and its page reaches the server by its name.
func TestAPageAloneRunsWithoutAnythingOfTheServer(t *testing.T) {
	dir := t.TempDir()
	images := ServerImages{Proxy: "registry.example.test/caddy:2", Console: "registry.example.test/console:1"}
	if _, err := PagesConfig("https://192.0.2.1", images, false, false, false, false); err == nil {
		t.Error("a server without a name was accepted")
	}
	for server, want := range map[string]string{"https://rpc.example.org": "app.example.org", "https://example.org": "app.example.org"} {
		c, err := PagesConfig(server, images, false, false, false, false)
		if err != nil || "https://"+c.APIHost() != server || c.ConsoleHost() != want {
			t.Errorf("%s: the API at %s, the console at %s: %v", server, c.APIHost(), c.ConsoleHost(), err)
		}
	}
	// Where the API has the name a console has elsewhere, the server's settings say the console's.
	moved, err := PagesConfig("https://app.example.org", ServerImages{Proxy: images.Proxy}, true, false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := SavePages(t.TempDir(), moved, ""); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_BROWSER_LOGIN_ORIGIN") {
		t.Errorf("one name for the API and the console was saved: %v", err)
	}
	moved.Console = "console.example.org"
	if err := SavePages(t.TempDir(), moved, ""); err != nil {
		t.Error(err)
	}
	if _, err := PagesConfig("https://api.boat.example.test", ServerImages{Proxy: images.Proxy}, false, false, false, false); err == nil {
		t.Error("a machine without a page was accepted")
	}
	if files, err := PagesConfig("https://api.boat.example.test", ServerImages{Proxy: images.Proxy}, true, false, false, false); err != nil || SavePages(t.TempDir(), files, "") != nil || !slices.Equal(files.Hosts(), []string{"s3.boat.example.test"}) {
		t.Errorf("a file storage alone: %+v %v", files, err)
	}
	c, err := PagesConfig("https://api.boat.example.test", images, false, false, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := SavePages(dir, c, ""); err == nil {
		t.Error("it was set up without the key for its visitors' addresses")
	}
	if err := WriteConsoleKey(dir, "the-key"); err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, []byte("a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	umask := syscall.Umask(0o077) // the service's
	err = SavePages(dir, c, ca)
	syscall.Umask(umask)
	if info, statErr := os.Stat(pageCAFile(dir)); err != nil || statErr != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("the page's user cannot read the server's CA: %v %v %v", info, err, statErr)
	}
	if got, err := LoadProxyConfig(dir); err != nil || !reflect.DeepEqual(got, c) || !PagesInstalled(dir) || ServerInstalled(dir) {
		t.Fatalf("%+v %v", got, err)
	}
	if !slices.Equal(c.Hosts(), []string{"app.boat.example.test"}) {
		t.Errorf("hosts %v", c.Hosts())
	}
	proxy := caddyfile(c, serverRoute{}) + webSites(c, dir, map[string]string{"console": "127.0.0.1:3100"})
	if strings.Contains(proxy, "api.boat") || strings.Contains(proxy, "email") || !strings.Contains(proxy, "app.boat.example.test {\n\timport "+certificateInContainer+"/*.caddy\n\treverse_proxy 127.0.0.1:3100 {") {
		t.Errorf("proxy:\n%s", proxy)
	}
	if args := strings.Join(proxyArgs(dir, c, "o", false), " "); strings.Contains(args, ReleasesRoot) {
		t.Errorf("the proxy mounts the server's releases: %s", args)
	}
	page := strings.Join(webArgs(c, "o", false, c.webParts(dir)[0], 0), " ")
	if strings.Contains(page, "--add-host") || strings.Contains(page, "the-key") || !strings.Contains(page, "PAPERBOAT_SERVER_URL=https://api.boat.example.test") || !strings.Contains(page, "WORKOS_REDIRECT_URI=https://app.boat.example.test/auth/callback") || !strings.Contains(page, "NODE_EXTRA_CA_CERTS=") {
		t.Errorf("page: %s", page)
	}
	if edge, err := localServer(dir, "tunnel"); err != nil || slices.Contains(edge, "--add-host") || !strings.Contains(strings.Join(edge, " "), localHTTPS+" app.boat.example.test") {
		t.Errorf("edge: %v %v", edge, err)
	}
}
