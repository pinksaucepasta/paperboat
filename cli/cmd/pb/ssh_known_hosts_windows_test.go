//go:build windows

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"golang.org/x/crypto/ssh"
)

// P-15: Windows pb ssh writes the machine's host keys under its alias for ssh.exe (it sets HostKeyAlias), from the
// daemon's machine list and without asking the server, instead of starting a pb KnownHostsCommand.
func TestWindowsSSHKnownHostsFileHoldsTheMachinesKeysUnderItsAlias(t *testing.T) {
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	destination := managedssh.Destination{Host: "hn.local.example.test", Port: 2222}
	path, err := writeWindowsSSHKnownHosts(t.Context(), nil, api.UserMachine{ID: "machine_b", SSHHostKeys: []string{line}}, destination)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "hn.local.example.test " + line + "\n"; string(got) != want {
		t.Fatalf("known hosts = %q, want %q", got, want)
	}
}
