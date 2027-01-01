package containers

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeCaddy knows `NAME {` lines: a site for each, on the port the configuration has. "broken" is what it does not know. The real
// Caddy checks the same files in deploy/test-one-machine.sh.
func fakeCaddy(t *testing.T) {
	previous, folder := runCaddy, SitesFolder
	t.Cleanup(func() { runCaddy, SitesFolder = previous, folder })
	SitesFolder = t.TempDir()
	runCaddy = func(_ context.Context, _ string, _ ServerConfig, _, config string) ([]byte, error) {
		if strings.Contains(config, "broken") {
			return nil, errors.New("line 1: unrecognized directive: broken")
		}
		listen, routes := ":443", []string{}
		if strings.Contains(config, "https_port 7281") {
			listen = localHTTPS
		}
		for line := range strings.Lines(config) {
			name, ok := strings.CutSuffix(line, " {\n")
			switch {
			case !ok || strings.HasPrefix(line, "\t") || !strings.Contains(name, "."):
			case strings.Contains(name, ":8443"):
				listen = ":8443"
			default:
				routes = append(routes, `{"match":[{"host":["`+name+`"]}]}`)
			}
		}
		if strings.Contains(config, ":443 {") {
			routes = append(routes, `{}`)
		}
		return []byte(`{"apps":{"http":{"servers":{"srv0":{"listen":["` + listen + `"],"routes":[` + strings.Join(routes, ",") + `]}}}}}`), nil
	}
}

func writeSite(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(SitesFolder, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOtherWebsitesAreCheckedBeforeTheProxyLoadsThem(t *testing.T) {
	fakeCaddy(t)
	dir, c := t.TempDir(), testServerConfig()
	c.BehindEdge, c.OverDNS = true, true
	good := "shop.example.test {\n\treverse_proxy 127.0.0.1:8000\n}\n"
	writeSite(t, "shop.caddy", good)
	writeSite(t, "notes.txt", "broken")
	sites, err := ReadSites(t.Context(), dir, c)
	if err != nil || len(sites) != 1 || sites[0].Hosts[0] != "shop.example.test" {
		t.Fatalf("%+v %v", sites, err)
	}
	if err := SaveSites(dir, sites); err != nil {
		t.Fatal(err)
	}
	config := proxyConfig(c, dir, serverRoute{Serving: serverSlots["a"]}, nil, sites)
	if !strings.Contains(config, good) || strings.Contains(config, "disable_certs") { // Caddy gets the certificates of these names itself
		t.Errorf("the proxy's configuration:\n%s", config)
	}
	if err := SaveServerConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	if edge, err := localServer(dir, "tunnel"); err != nil || !strings.HasSuffix(strings.Join(edge, " "), " shop.example.test") {
		t.Errorf("the edge does not pass the name on: %v %v", edge, err)
	}
	for text, want := range map[string]string{
		"broken\n":                                       "line 1: unrecognized directive",
		"api.pb.example.test {\n}\n":                     "Paperboat itself uses the name api.pb.example.test",
		"x.tunnel.pb.example.test {\n}\n":                "Paperboat itself uses",
		"node-1.pb.example.test {\n}\n":                  "Paperboat itself uses",
		"*.example.test {\n}\n":                          "not a whole name",
		":443 {\n}\n":                                    "needs a name",
		"# nothing\n":                                    "no website in it",
		"(a) {\n}\n" + strings.Repeat("#", maxSiteBytes): "at most 64 KiB",
	} {
		writeSite(t, "z.caddy", text)
		kept, err := ReadSites(t.Context(), dir, c, "node-1.pb.example.test")
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "z.caddy") || len(kept) != 1 {
			t.Errorf("%.40q: %v, want %q; kept %d", text, err, want, len(kept))
		}
	}
	if err := checkSites(t.Context(), dir, c, []Site{{Text: "other.example.test:8443 {\n}\n"}}); err == nil || !strings.Contains(err.Error(), "port 443") {
		t.Errorf("another port: %v", err)
	}
}

func TestABrokenWebsiteIsLeftOutWhenTheProxyStarts(t *testing.T) {
	fakeCaddy(t)
	dir, c := t.TempDir(), testServerConfig()
	if err := SaveSites(dir, []Site{{File: "a.caddy", Text: "broken\n"}, {File: "b.caddy", Text: "b.example.test {\n}\n"}}); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	sites := usableSites(t.Context(), dir, c, &out)
	if len(sites) != 1 || sites[0].File != "b.caddy" || !strings.Contains(out.String(), "a.caddy is left out") {
		t.Fatalf("%+v\n%s", sites, out.String())
	}
	if err := os.WriteFile(SitesFile(dir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sites := usableSites(t.Context(), dir, c, io.Discard); sites != nil {
		t.Errorf("a damaged list gave %+v", sites)
	}
	if err := SaveServerConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	if edge, err := localServer(dir, "tunnel"); err != nil || !strings.Contains(strings.Join(edge, " "), " api.pb.example.test") {
		t.Errorf("a damaged list stops the edge: %v %v", edge, err)
	}
	site := Site{File: "b.caddy", Text: "b.example.test {\n}\n"}
	if err := SaveSites(dir, []Site{site}); err != nil {
		t.Fatal(err)
	}
	runCaddy = func(context.Context, string, ServerConfig, string, string) ([]byte, error) { return nil, errNotChecked }
	if sites := usableSites(t.Context(), dir, c, io.Discard); len(sites) != 1 {
		t.Errorf("Docker did not answer and the website is gone: %+v", sites)
	}
	alone := proxyConfig(c, dir, serverRoute{Serving: serverSlots["a"]}, nil, nil)
	if got := withoutSites(proxyConfig(c, dir, serverRoute{Serving: serverSlots["a"]}, nil, []Site{site}), []Site{site}); got != alone {
		t.Errorf("without the website:\n%s", got)
	}
}

// When Caddy still manages other names (the owner's websites or get.<domain>) alongside certificates over DNS, every site
// whose certificate proxycert keeps uses the internal issuer so Caddy never asks a public CA for Paperboat's own names.
func TestOwnNamesNeverUseACMEBesideOtherWebsites(t *testing.T) {
	dir, c := t.TempDir(), testServerConfig()
	c.OverDNS, c.BehindEdge, c.Storage = true, true, true
	c.Images.Console, c.Images.Admin = "registry.example.test/console:1", "registry.example.test/admin:1"
	web := map[string]string{"console": "127.0.0.1:3101", "admin": "127.0.0.1:3200"}
	shop := Site{File: "shop.caddy", Text: "shop.example.test {\n\treverse_proxy 127.0.0.1:8000\n}\n", Hosts: []string{"shop.example.test"}}
	own := []string{c.APIHost(), c.ConsoleHost(), c.AdminHost(), c.FilesHost()}
	wantOwn := importCertificate + "\n\ttls {\n\t\tissuer internal\n\t}"

	config := proxyConfig(c, dir, serverRoute{Serving: serverSlots["a"]}, web, []Site{shop})
	if strings.Contains(config, "disable_certs") || !strings.Contains(config, shop.Text) {
		t.Fatalf("expected Caddy to manage the owner's website without disable_certs:\n%s", config)
	}
	for _, host := range own {
		if !strings.Contains(config, host+" {\n\t"+wantOwn+"\n") {
			t.Errorf("%s lacks the internal issuer:\n%s", host, config)
		}
	}
	if strings.Count(config, "issuer internal") != len(own) {
		t.Errorf("expected %d internal issuers, got:\n%s", len(own), config)
	}
	if dropped := withoutSites(config, []Site{shop}); strings.Count(dropped, "issuer internal") != len(own) {
		t.Errorf("dropping a broken website removed the internal issuer:\n%s", dropped)
	}

	alone := proxyConfig(c, dir, serverRoute{Serving: serverSlots["a"]}, web, nil)
	if !strings.Contains(alone, "disable_certs") || strings.Contains(alone, "issuer internal") {
		t.Errorf("without other names disable_certs alone suffices:\n%s", alone)
	}

	plain := c
	plain.OverDNS = false
	if got := proxyConfig(plain, dir, serverRoute{Serving: serverSlots["a"]}, web, []Site{shop}); strings.Contains(got, "issuer internal") {
		t.Errorf("without certificates over DNS own names should keep ACME:\n%s", got)
	}

	publishTestReleases(t)
	withGet := proxyConfig(c, dir, serverRoute{Serving: serverSlots["a"]}, web, nil)
	if strings.Contains(withGet, "disable_certs") || strings.Count(withGet, "issuer internal") != len(own) {
		t.Errorf("with get.%s published, own names should keep the internal issuer and get. should not:\n%s", c.Domain, withGet)
	}
	for _, host := range own {
		if !strings.Contains(withGet, host+" {\n\t"+wantOwn+"\n") {
			t.Errorf("%s lacks the internal issuer beside get.%s:\n%s", host, c.Domain, withGet)
		}
	}
}
