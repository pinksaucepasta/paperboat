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
		Agent: filepath.Join(dir, "agent.sock"), Identity: filepath.Join(dir, "pb.pub"), ProxyCommand: "true", KnownHostsCommand: "true", LANKnownHostsCommand: "true",
		CertificateCommand: "/bin/sh " + script,
		Targets:            []OpenSSHAliasTarget{{Alias: "linux", User: "deploy", Port: 22}},
	}
	rendered, err := formatOwnedOpenSSH(testEndings, owned)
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

// P-15: `pb ssh` made the certificate fresh in its own process, then OpenSSH started a second cold pb for the fragment's
// certificate helper. With pb ssh's ready variable for the machine the real ssh runs no helper and still applies the
// managed key and certificate; a plain ssh (no variable, or one for another machine, as under ProxyJump) runs the helper,
// so its first connection and one after the certificate expired still get a certificate.
func TestOpenSSHSkipsTheCertificateHelperOnlyForPbSSH(t *testing.T) {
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
		Agent: filepath.Join(dir, "agent.sock"), Identity: filepath.Join(dir, "pb.pub"), ProxyCommand: "true", KnownHostsCommand: "true", LANKnownHostsCommand: "true",
		CertificateCommand: "/bin/sh " + script,
		Targets:            []OpenSSHAliasTarget{{Alias: "linux-box", User: "deploy", Port: 22}, {Alias: "other", User: "deploy", Port: 22}},
	}
	rendered, err := formatOwnedOpenSSH(testEndings, owned)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, rendered, 0o600); err != nil {
		t.Fatal(err)
	}
	certificate := managedCertificatePathIn(dir, "linux-box")
	connect := func(extra ...string) (string, int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, ssh, "-F", config, "-G", "-l", "deploy", "linux-box.machines.example.test")
		command.Env = append(os.Environ(), extra...)
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("ssh -G: %v\n%s", err, out)
		}
		runs, _ := os.ReadFile(count)
		_ = os.Remove(count)
		return string(out), strings.Count(string(runs), "run")
	}
	managed := func(out string) bool {
		return strings.Contains(out, "certificatefile "+certificate+"\n") && strings.Contains(out, "identitiesonly yes\n") && strings.Contains(out, "batchmode yes\n")
	}
	if out, runs := connect(); runs != 1 || !managed(out) {
		t.Fatalf("plain ssh: helper ran %d times (want 1), managed options applied=%v\n%s\n%s", runs, managed(out), rendered, out)
	}
	if out, runs := connect(CertificateReadyEnvironment("other") + "=1"); runs != 1 || !managed(out) {
		t.Fatalf("ready variable of another machine: helper ran %d times (want 1), managed=%v\n%s", runs, managed(out), out)
	}
	if out, runs := connect(CertificateReadyEnvironment("linux-box") + "=1"); runs != 0 || !managed(out) {
		t.Fatalf("pb ssh: helper ran %d times (want 0), managed options applied=%v\n%s\n%s", runs, managed(out), rendered, out)
	}
}

// P-15: Windows pb ssh replaces the fragment's KnownHostsCommand (a pb process per connection) with a file it wrote.
// The real ssh takes the file, quoted path and all, and runs no KnownHostsCommand.
func TestOpenSSHReadsPbSSHsKnownHostsFileInsteadOfTheCommand(t *testing.T) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no OpenSSH client")
	}
	dir := filepath.Join(t.TempDir(), "with space")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	owned := ownedOpenSSH{
		Agent: filepath.Join(dir, "agent.sock"), Identity: filepath.Join(dir, "pb.pub"), ProxyCommand: "true", KnownHostsCommand: "/bin/false known-hosts-helper", LANKnownHostsCommand: "true",
		CertificateCommand: "true", Targets: []OpenSSHAliasTarget{{Alias: "box", User: "deploy", Port: 2222}},
	}
	rendered, err := formatOwnedOpenSSH(testEndings, owned)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, rendered, 0o600); err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(dir, "known_hosts")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	arguments := append([]string{"-F", config, "-G", "-o", "Hostname=127.0.0.1", "-o", "HostKeyAlias=box.machines.example.test"}, KnownHostsFileArguments(knownHosts)...)
	out, err := exec.CommandContext(ctx, ssh, append(arguments, "deploy@box.machines.example.test")...).CombinedOutput()
	if err != nil {
		t.Fatalf("ssh -G: %v\n%s", err, out)
	}
	text := string(out)
	if !strings.Contains(text, "userknownhostsfile "+knownHosts+"\n") || strings.Contains(text, "known-hosts-helper") {
		t.Fatalf("ssh does not read only pb ssh's known hosts file %q:\n%s", knownHosts, text)
	}
}
