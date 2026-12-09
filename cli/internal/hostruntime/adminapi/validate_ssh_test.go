package adminapi

import (
	"strings"
	"testing"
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
	tooMany := make([]string, 65)
	for i := range tooMany {
		tooMany[i] = testCAKey
	}
	revoked := make([]string, 4097)
	for i := range revoked {
		revoked[i] = "paperboat:x"
	}
	for name, args := range map[string]SSHAuthorizedKeysArgs{
		"65 keys":             {Keys: tooMany, Principal: "pb:machine_1"},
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
		"4097 revoked ids":    {Keys: []string{testCAKey}, Principal: "pb:machine_1", RevokedKeyIDs: revoked},
	} {
		if err := args.Validate(); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}
