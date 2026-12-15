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

// The real OpenSSH evaluates the LAN blocks: a service name and a published address go to pb's proxy with the user's
// own host-key settings, a machine keeps its pinned ones, and the exact check runs only for addresses the patterns
// match. The check is negated, so its failure (pb gone, exit 1) keeps the proxy and success leaves OpenSSH alone.
func TestOpenSSHRoutesServicesAndPublishedAddressesThroughTheProxy(t *testing.T) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no OpenSSH client")
	}
	dir := t.TempDir()
	runs := filepath.Join(dir, "runs")
	answer := filepath.Join(dir, "answer")
	script := filepath.Join(dir, "pb.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"$@\" >> "+runs+"\nexit $(cat "+answer+")\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	owned := lanFragment()
	owned.Agent, owned.Identity = filepath.Join(dir, "agent.sock"), filepath.Join(dir, "pb.pub")
	owned.ProxyCommand, owned.KnownHostsCommand, owned.CertificateCommand = "pb-proxy %h %p", "/bin/cat known", "/bin/sh "+script
	rendered, err := formatOwnedOpenSSH("machines.example.test", owned)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, rendered, 0o600); err != nil {
		t.Fatal(err)
	}
	resolve := func(host, exit string) (string, string) {
		t.Helper()
		if err := os.WriteFile(answer, []byte(exit), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(runs)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, ssh, "-F", config, "-G", "-l", "deploy", host).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh -G %s: %v\n%s", host, err, out)
		}
		ran, _ := os.ReadFile(runs)
		return string(out), string(ran)
	}
	proxied := func(out string) bool { return strings.Contains(out, "proxycommand pb-proxy %h %p\n") }

	out, ran := resolve("web.box.machines.example.test", "1")
	if !proxied(out) || strings.Contains(out, "knownhostscommand") || strings.Contains(out, "stricthostkeychecking yes") || strings.Contains(out, "stricthostkeychecking true") || strings.Contains(out, "userknownhostsfile none") || ran != "" {
		t.Fatalf("a service name must use the proxy and the user's own host keys, no check:\n%s\nruns: %s", out, ran)
	}
	out, _ = resolve("box.machines.example.test", "1")
	if !proxied(out) || !strings.Contains(out, "knownhostscommand /bin/cat known\n") || !strings.Contains(out, "stricthostkeychecking true\n") && !strings.Contains(out, "stricthostkeychecking yes\n") {
		t.Fatalf("a machine keeps its pinned host keys:\n%s", out)
	}
	out, ran = resolve("10.1.2.3", "1")
	if !proxied(out) || ran != "__ssh-proxy --host 10.1.2.3 --direct-check 10.1.0.0/22,192.168.1.0/24,192.168.1.128/25,fd00:1:2::/48\n" {
		t.Fatalf("a published address the check claims must use the proxy:\n%s\nruns: %q", out, ran)
	}
	out, ran = resolve("10.1.2.3", "0")
	if proxied(out) || ran == "" {
		t.Fatalf("an address the check leaves alone must not use the proxy:\n%s\nruns: %q", out, ran)
	}
	out, ran = resolve("files.example.test", "1")
	if proxied(out) || ran != "" {
		t.Fatalf("a name outside the patterns must not run the check or use the proxy:\n%s\nruns: %q", out, ran)
	}
	for _, host := range []string{"::ffff:10.1.2.3", "010.1.2.3"} {
		if out, ran = resolve(host, "1"); !proxied(out) || !strings.Contains(ran, "--host "+host+" ") {
			t.Fatalf("%s must run the check and use the proxy:\n%s\nruns: %q", host, out, ran)
		}
	}
	if err := os.Remove(script); err != nil {
		t.Fatal(err)
	}
	out, _ = resolve("192.168.1.200", "0")
	if !proxied(out) {
		t.Fatalf("a check that cannot run must keep the proxy (fails closed):\n%s", out)
	}
}
