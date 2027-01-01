package managedssh

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/sshnames"
	"golang.org/x/crypto/ssh"
)

const testAliasDomain = "machines.example.test"

// testEndings has only the canonical ending, threeEndings every kind: a short domain (shown), a single label and the canonical one.
var testEndings, threeEndings = mustEndings(testAliasDomain), mustEndings("box.test", "exampleboat", testAliasDomain)

// mustEndings takes the last ending as the canonical one.
func mustEndings(endings ...string) sshnames.Endings {
	names, err := sshnames.New(endings[len(endings)-1], endings)
	if err != nil {
		panic(err)
	}
	return names
}

func authorizedPublicLine(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

// thousandWindowsMachines have the longest account name Windows allows (20 characters).
func thousandWindowsMachines() []OpenSSHAliasTarget {
	targets := make([]OpenSSHAliasTarget, 1000)
	for i := range targets {
		targets[i] = OpenSSHAliasTarget{Alias: fmt.Sprintf("machine-%04d", i), User: "christophermontgomer", Port: 47723, AnyCaseUser: true}
	}
	return targets
}
