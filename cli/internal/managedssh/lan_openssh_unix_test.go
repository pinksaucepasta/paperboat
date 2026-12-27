//go:build darwin || linux

package managedssh

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
