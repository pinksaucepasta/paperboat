package adminapi

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

const testCAKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICnkiJ/UtZwiQ/0tyocQJvewUNn9R0LuiKNQOxRYt+jK"

// The whole trust set is bounded before paperboatd (SYSTEM on Windows) writes it.
func TestSSHAuthorizedKeysArgsValidate(t *testing.T) {
	good := SSHAuthorizedKeysArgs{Keys: []string{testCAKey}, Principal: "pb:machine_1", RevokedKeyIDs: []string{"paperboat:user_a:session_a:machine_1"}}
	if err := good.Validate(); err != nil {
		t.Fatalf("good set refused: %v", err)
	}
	if err := (SSHAuthorizedKeysArgs{}).Validate(); err != nil {
		t.Fatalf("the empty set (revoke everything) refused: %v", err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecPublic, err := ssh.NewPublicKey(&ecKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	notEd25519 := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(ecPublic)))
	// No count cap on revoked IDs (e011978225): 5000 pass, the message size bounds them.
	revoked := make([]string, 5000)
	for i := range revoked {
		revoked[i] = fmt.Sprintf("paperboat:user_a:session_%05d:machine_1", i)
	}
	if err := (SSHAuthorizedKeysArgs{Keys: []string{testCAKey}, Principal: "pb:machine_1", RevokedKeyIDs: revoked}).Validate(); err != nil {
		t.Fatalf("5000 revoked key IDs refused: %v", err)
	}
	for name, args := range map[string]SSHAuthorizedKeysArgs{
		"4 keys":              {Keys: []string{testCAKey, testCAKey, testCAKey, testCAKey}, Principal: "pb:machine_1"},
		"key with options":    {Keys: []string{`command="x" ` + testCAKey}, Principal: "pb:machine_1"},
		"not ed25519":         {Keys: []string{notEd25519}, Principal: "pb:machine_1"},
		"wildcard principal":  {Keys: []string{testCAKey}, Principal: "pb:*"},
		"comma principal":     {Keys: []string{testCAKey}, Principal: "pb:a,pb:b"},
		"space principal":     {Keys: []string{testCAKey}, Principal: "pb:a b"},
		"key over 8 KiB":      {Keys: []string{testCAKey + " " + strings.Repeat("c", 8<<10)}, Principal: "pb:machine_1"},
		"not a key":           {Keys: []string{"ssh-ed25519 not-base64"}, Principal: "pb:machine_1"},
		"two lines":           {Keys: []string{testCAKey + "\n" + testCAKey}, Principal: "pb:machine_1"},
		"trailing newline":    {Keys: []string{testCAKey + "\n"}, Principal: "pb:machine_1"},
		"trailing CR":         {Keys: []string{testCAKey + "\r"}, Principal: "pb:machine_1"},
		"NUL in comment":      {Keys: []string{testCAKey + " c\x00"}, Principal: "pb:machine_1"},
		"principal, no keys":  {Principal: "alice"},
		"backslash principal": {Keys: []string{testCAKey}, Principal: `pb:m\`},
		"control principal":   {Keys: []string{testCAKey}, Principal: "pb:m\x01"},
		"keys, no principal":  {Keys: []string{testCAKey}},
		"user name principal": {Keys: []string{testCAKey}, Principal: "alice"},
		"principal injection": {Keys: []string{testCAKey}, Principal: `pb:m",command="x`},
		"foreign revoked id":  {Keys: []string{testCAKey}, Principal: "pb:machine_1", RevokedKeyIDs: []string{"not-a-key-id"}},
		"revoked id newline":  {Keys: []string{testCAKey}, Principal: "pb:machine_1", RevokedKeyIDs: []string{"paperboat:a\nb"}},
		"revoked id CR":       {Keys: []string{testCAKey}, Principal: "pb:machine_1", RevokedKeyIDs: []string{"paperboat:a\rb"}},
		"revoked id NUL":      {Keys: []string{testCAKey}, Principal: "pb:machine_1", RevokedKeyIDs: []string{"paperboat:a\x00b"}},
		"revoked id 513 B":    {Keys: []string{testCAKey}, Principal: "pb:machine_1", RevokedKeyIDs: []string{"paperboat:" + strings.Repeat("a", 503)}},
	} {
		if err := args.Validate(); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}
