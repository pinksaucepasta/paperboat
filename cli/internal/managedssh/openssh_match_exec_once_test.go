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

// P-15: OpenSSH ran the fragment's Match exec certificate helper twice per connection, because the fragment turned on
// CanonicalizeHostname and OpenSSH then parses the config a second time; each run is a whole pb process (0.7-1.4 s
// right after a daemon restart). The real ssh evaluates pb's fragment and runs the helper once.
func TestOpenSSHRunsTheCertificateHelperOncePerConnection(t *testing.T) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no OpenSSH client")
	}
	dir := t.TempDir()
	count := filepath.Join(dir, "count")
	script := filepath.Join(dir, "helper.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho run >> "+count+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	owned := ownedOpenSSH{
		Agent: filepath.Join(dir, "agent.sock"), Identity: filepath.Join(dir, "pb.pub"), ProxyCommand: "true", KnownHostsCommand: "true",
		CertificateCommand: "/bin/sh " + script,
		Targets:            []OpenSSHAliasTarget{{Alias: "linux", User: "deploy", Port: 22}},
	}
	rendered, err := formatOwnedOpenSSH("machines.example.test", owned)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, rendered, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, ssh, "-F", config, "-G", "-l", "deploy", "linux.machines.example.test").CombinedOutput(); err != nil {
		t.Fatalf("ssh -G: %v\n%s", err, out)
	}
	runs, err := os.ReadFile(count)
	if err != nil {
		t.Fatalf("the certificate helper never ran: %v\n%s", err, rendered)
	}
	if n := strings.Count(string(runs), "run"); n != 1 {
		t.Fatalf("OpenSSH ran the certificate helper %d times for one connection, want 1:\n%s", n, rendered)
	}
}
