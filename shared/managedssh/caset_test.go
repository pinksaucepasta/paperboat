package managedssh

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

var caSetNow = time.Unix(1_800_000_000, 0)

func caSetFixture(t *testing.T) CASetClaims {
	t.Helper()
	caPublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPublic, err := ssh.NewPublicKey(caPublic)
	if err != nil {
		t.Fatal(err)
	}
	return CASetClaims{Type: CASetClaimType, MachineID: "m1", MachineGeneration: 3, OwnerAccountID: "user_1", Principal: "pb:m1",
		Keys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic)))}, RevokedKeyIDs: []string{"paperboat:u:s:m1"},
		Version: 7, IssuedAt: caSetNow.Unix(), ExpiresAt: caSetNow.Add(MaxCASetLifetime).Unix()}
}

func TestCASetCheckAcceptsValidClaims(t *testing.T) {
	claims := caSetFixture(t)
	for _, now := range []time.Time{caSetNow, caSetNow.Add(MaxCASetLifetime - time.Minute)} {
		if err := claims.Check(now); err != nil {
			t.Fatalf("at %v: %v", now, err)
		}
	}
	// No revocation count cap.
	claims.RevokedKeyIDs = make([]string, 5000)
	for n := range claims.RevokedKeyIDs {
		claims.RevokedKeyIDs[n] = fmt.Sprintf("paperboat:user_%d:session_%d:m1", n, n)
	}
	if err := claims.Check(caSetNow); err != nil {
		t.Fatalf("5000 revocations: %v", err)
	}
}

func TestCASetCheckRefusesExpired(t *testing.T) {
	claims := caSetFixture(t)
	for _, now := range []time.Time{caSetNow.Add(MaxCASetLifetime + time.Hour), caSetNow.Add(-time.Hour)} {
		if err := claims.Check(now); !errors.Is(err, ErrExpired) {
			t.Fatalf("at %v: %v", now, err)
		}
	}
}

func TestCASetCheckRefusesInvalidClaims(t *testing.T) {
	claims := caSetFixture(t)
	for name, edit := range map[string]func(*CASetClaims){
		"type":            func(c *CASetClaims) { c.Type = "ssh_user_ca_set" },
		"principal":       func(c *CASetClaims) { c.Principal = "pb:m2" },
		"no machine":      func(c *CASetClaims) { c.MachineID, c.Principal = "", "pb:" },
		"no keys":         func(c *CASetClaims) { c.Keys = nil },
		"too many keys":   func(c *CASetClaims) { c.Keys = []string{c.Keys[0], c.Keys[0], c.Keys[0], c.Keys[0]} },
		"duplicate key":   func(c *CASetClaims) { c.Keys = []string{c.Keys[0], c.Keys[0]} },
		"key comment":     func(c *CASetClaims) { c.Keys = []string{c.Keys[0] + " ca"} },
		"key line break":  func(c *CASetClaims) { c.Keys = []string{c.Keys[0] + "\n"} },
		"rsa key":         func(c *CASetClaims) { c.Keys = []string{"ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAAgQC"} },
		"other machine":   func(c *CASetClaims) { c.RevokedKeyIDs = []string{"paperboat:u:s:m2"} },
		"bad revoked id":  func(c *CASetClaims) { c.RevokedKeyIDs = []string{"x:m1"} },
		"zero version":    func(c *CASetClaims) { c.Version = 0 },
		"zero generation": func(c *CASetClaims) { c.MachineGeneration = 0 },
		"no owner":        func(c *CASetClaims) { c.OwnerAccountID = "" },
		"owner newline":   func(c *CASetClaims) { c.OwnerAccountID = "user_1\nuser_2" },
		"owner too long":  func(c *CASetClaims) { c.OwnerAccountID = strings.Repeat("u", 129) },
		"long lifetime":   func(c *CASetClaims) { c.ExpiresAt = c.IssuedAt + int64(MaxCASetLifetime/time.Second) + 1 },
		"exp before iat":  func(c *CASetClaims) { c.ExpiresAt = c.IssuedAt },
	} {
		c := claims
		edit(&c)
		if err := c.Check(caSetNow); !errors.Is(err, ErrInvalidClaims) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPairingOwnerCheck(t *testing.T) {
	good := PairingOwnerClaims{TokenSHA256: strings.Repeat("ab", 32), AccountID: "user_1", Email: "owner@example.test",
		IssuedAt: caSetNow.Unix(), ExpiresAt: caSetNow.Add(MaxPairingOwnerLifetime).Unix()}
	if err := good.Check(caSetNow); err != nil {
		t.Fatal(err)
	}
	if err := good.Check(caSetNow.Add(time.Hour)); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}
	for name, edit := range map[string]func(*PairingOwnerClaims){
		"short hash":         func(c *PairingOwnerClaims) { c.TokenSHA256 = "ab" },
		"upper hash":         func(c *PairingOwnerClaims) { c.TokenSHA256 = strings.Repeat("AB", 32) },
		"no account":         func(c *PairingOwnerClaims) { c.AccountID = "" },
		"no email":           func(c *PairingOwnerClaims) { c.Email = "" },
		"no machine account": func(c *PairingOwnerClaims) { c.MachineID = "machine_1" },
		"no machine":         func(c *PairingOwnerClaims) { c.MachineAccountID = "user_2" },
		"email newline":      func(c *PairingOwnerClaims) { c.Email = "a@b\nc" },
		"long lifetime":      func(c *PairingOwnerClaims) { c.ExpiresAt = c.IssuedAt + int64(MaxPairingOwnerLifetime/time.Second) + 1 },
	} {
		c := good
		edit(&c)
		if err := c.Check(caSetNow); !errors.Is(err, ErrInvalidClaims) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
