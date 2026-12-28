//go:build darwin || linux

package managedssh

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// The real OpenSSH evaluates the LAN block: a service name and a subnet host's name go to pb's proxy with the user's own
// host-key settings, a machine keeps its pinned ones, and a bare LAN address is not touched.
func TestOpenSSHRoutesLANHostsThroughTheProxy(t *testing.T) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no OpenSSH client")
	}
	dir := t.TempDir()
	owned := lanFragment()
	owned.ShortHosts = []string{"nas"}
	owned.Agent, owned.Identity = filepath.Join(dir, "agent.sock"), filepath.Join(dir, "pb.pub")
	owned.ProxyCommand, owned.KnownHostsCommand, owned.CertificateCommand = "pb-proxy %h %p", "/bin/cat known", "/bin/true"
	rendered, err := formatOwnedOpenSSH(testEndings, owned)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, rendered, 0o600); err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]struct{ proxied, pinned, service bool }{
		"web.box.machines.example.test":          {true, false, false},
		"nas.machines.example.test":              {true, false, true}, // a LAN host without a machine's name
		"laptop.machines.example.test":           {true, true, false}, // a machine the fragment does not list
		"192.168.1.50.box.machines.example.test": {true, false, false},
		"box.machines.example.test":              {true, true, false},
		"192.168.1.50":                           {false, false, false},
		"files.example.test":                     {false, false, false},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		out, err := exec.CommandContext(ctx, ssh, "-F", config, "-G", "-l", "deploy", host).CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("ssh -G %s: %v\n%s", host, err, out)
		}
		text := string(out)
		pinned := strings.Contains(text, "knownhostscommand /bin/cat known\n") && strings.Contains(text, "userknownhostsfile none\n")
		proxy, known := "proxycommand pb-proxy %h %p\n", "knownhostscommand pb-lan-known %K\n"
		if want.service {
			proxy, known = "proxycommand pb-proxy %h %p --service\n", "knownhostscommand pb-lan-known %K --service\n"
		}
		if strings.Contains(text, proxy) != want.proxied || pinned != want.pinned || strings.Contains(text, known) != (want.proxied && !want.pinned) {
			t.Errorf("%s: want %+v:\n%s", host, want, text)
		}
	}
}

// Everything a name can end in, at once: Paperboat's two SSH endings, the server's domain, one its admin added and the
// workspace's own. A machine, a device under it, a device without a machine in its name and a plain LAN address of the machine
// work under each, the machine with its pinned host keys. Any other name under the added domains stays the user's.
func TestOpenSSHTakesEveryEndingAtOnce(t *testing.T) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no OpenSSH client")
	}
	here := []string{"box", "nas"} // what the checks of the added domains let through
	names := threeEndings.WithDomains([]sshnames.Domain{{Name: "home.example.org", Machines: here}, {Name: testAliasDomain}, {Name: "short.example", Machines: here}})
	dir := t.TempDir()
	owned := lanFragment()
	owned.ShortHosts = []string{"nas"}
	owned.Agent, owned.Identity = filepath.Join(dir, "agent.sock"), filepath.Join(dir, "pb.pub")
	owned.ProxyCommand, owned.KnownHostsCommand, owned.CertificateCommand = "pb-proxy %h %p", "/bin/cat known", "/bin/true"
	rendered, err := formatOwnedOpenSSH(names, owned)
	if err != nil {
		t.Fatal(err)
	}
	if parsed, ok := parseOwnedOpenSSH(rendered, names); !ok || len(parsed.ShortHosts) != 1 {
		t.Fatalf("the fragment must parse back: %v %+v", ok, parsed)
	}
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, rendered, 0o600); err != nil {
		t.Fatal(err)
	}
	settings := func(host string) string {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, ssh, "-F", config, "-G", "-l", "deploy", host).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh -G %s: %v\n%s", host, err, out)
		}
		return string(out)
	}
	const pinned, device, short = "knownhostscommand /bin/cat known\n", "knownhostscommand pb-lan-known %K\n", "knownhostscommand pb-lan-known %K --service\n"
	for _, ending := range []string{"box.test", "exampleboat", testAliasDomain, "short.example", "home.example.org"} {
		for name, known := range map[string]string{"box": pinned, "web.box": device, "192.168.1.50.box": device, "nas": short} {
			host := name + "." + ending
			proxy := "proxycommand pb-proxy %h %p\n"
			if known == short {
				proxy = "proxycommand pb-proxy %h %p --service\n"
			}
			if text := settings(host); !strings.Contains(text, proxy) || !strings.Contains(text, known) {
				t.Errorf("%s: want %q and %q:\n%s", host, proxy, known, text)
			}
			if cut, ok := names.Cut(host); !ok || cut != name {
				t.Errorf("Cut(%s) = %q %v", host, cut, ok)
			}
		}
	}
	for _, host := range []string{"www.home.example.org", "www.short.example"} {
		if text := settings(host); strings.Contains(text, "\nproxycommand ") { // macOS also prints nohostauthenticationforproxycommand
			t.Errorf("%s is the user's own:\n%s", host, text)
		}
	}
	// Browsers get the domains only.
	var domains []string
	for _, domain := range names.Domains() {
		domains = append(domains, domain.Name)
	}
	if want := []string{"home.example.org", testAliasDomain, "short.example"}; !slices.Equal(domains, want) {
		t.Errorf("domains for browsers %q, want %q", domains, want)
	}
}
