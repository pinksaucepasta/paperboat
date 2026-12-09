package managedssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

type testKeys map[string]ed25519.PublicKey

func (k testKeys) Lookup(_ context.Context, id string) (ed25519.PublicKey, bool, error) {
	key, ok := k[id]
	return key, ok, nil
}

var caSetNow = time.Unix(1_800_000_000, 0)

func caSetFixture(t *testing.T) (CASetClaims, ed25519.PrivateKey, testKeys) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caPublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPublic, err := ssh.NewPublicKey(caPublic)
	if err != nil {
		t.Fatal(err)
	}
	claims := CASetClaims{Type: CASetClaimType, MachineID: "m1", MachineGeneration: 3, Principal: "pb:m1",
		Keys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic)))}, RevokedKeyIDs: []string{"paperboat:u:s:m1"},
		Version: 7, IssuedAt: caSetNow.Unix(), ExpiresAt: caSetNow.Add(MaxCASetLifetime).Unix()}
	return claims, private, testKeys{"k1": public}
}

func caSetOptions() VerifyOptions {
	return VerifyOptions{MachineID: "m1", MachineGeneration: 3, MinVersion: 7, Now: caSetNow.Add(time.Hour)}
}

func signCASet(t *testing.T, claims CASetClaims, key ed25519.PrivateKey) string {
	t.Helper()
	token, err := Sign("k1", key, claims)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestVerifyCASetAcceptsGoodToken(t *testing.T) {
	claims, private, keys := caSetFixture(t)
	got, err := Verify(context.Background(), signCASet(t, claims, private), keys, caSetOptions())
	if err != nil || got.Version != 7 || got.Principal != "pb:m1" || len(got.Keys) != 1 || got.RevokedKeyIDs[0] != "paperboat:u:s:m1" {
		t.Fatalf("Verify = %+v, %v", got, err)
	}
	// The host keeps its last set offline: an older iat inside the window still verifies.
	opts := caSetOptions()
	opts.Now = caSetNow.Add(MaxCASetLifetime - time.Minute)
	if _, err := Verify(context.Background(), signCASet(t, claims, private), keys, opts); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyCASetRefusesForgedKey(t *testing.T) {
	claims, _, keys := caSetFixture(t)
	_, attacker, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := Verify(context.Background(), signCASet(t, claims, attacker), keys, caSetOptions()); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("forged key: %v", err)
	}
	token, _ := Sign("unknown", attacker, claims)
	if _, err := Verify(context.Background(), token, keys, caSetOptions()); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("unknown kid: %v", err)
	}
}

// tamper swaps the claims of a validly signed token, keeping its header and signature.
func tamper(t *testing.T, token string, edit func(*CASetClaims)) string {
	t.Helper()
	parts := strings.Split(token, ".")
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims CASetClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	edit(&claims)
	body, _ := json.Marshal(claims)
	return parts[0] + "." + base64.RawURLEncoding.EncodeToString(body) + "." + parts[2]
}

func TestVerifyCASetRefusesTamperedClaims(t *testing.T) {
	claims, private, keys := caSetFixture(t)
	token := signCASet(t, claims, private)
	for name, edit := range map[string]func(*CASetClaims){
		"strip revocations": func(c *CASetClaims) { c.RevokedKeyIDs = nil },
		"add key":           func(c *CASetClaims) { c.Keys = append(c.Keys, c.Keys[0]+"x") },
		"raise version":     func(c *CASetClaims) { c.Version = 99 },
		"extend exp":        func(c *CASetClaims) { c.ExpiresAt++ },
	} {
		if _, err := Verify(context.Background(), tamper(t, token, edit), keys, caSetOptions()); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: %v", name, err)
		}
	}
	parts := strings.Split(token, ".")
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	signature[0] ^= 1
	flipped := parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(signature)
	if _, err := Verify(context.Background(), flipped, keys, caSetOptions()); !errors.Is(err, ErrBadSignature) {
		t.Errorf("tampered signature: %v", err)
	}
}

func TestVerifyCASetRefusesWrongMachine(t *testing.T) {
	claims, private, keys := caSetFixture(t)
	token := signCASet(t, claims, private)
	opts := caSetOptions()
	opts.MachineID = "m2"
	if _, err := Verify(context.Background(), token, keys, opts); !errors.Is(err, ErrWrongMachine) {
		t.Fatalf("other machine: %v", err)
	}
	opts = caSetOptions()
	opts.MachineGeneration = 4
	if _, err := Verify(context.Background(), token, keys, opts); !errors.Is(err, ErrWrongMachine) {
		t.Fatalf("other generation: %v", err)
	}
}

func TestVerifyCASetRefusesReplayAndExpiry(t *testing.T) {
	claims, private, keys := caSetFixture(t)
	token := signCASet(t, claims, private)
	opts := caSetOptions()
	opts.MinVersion = 8
	if _, err := Verify(context.Background(), token, keys, opts); !errors.Is(err, ErrStale) {
		t.Fatalf("replayed older version: %v", err)
	}
	opts = caSetOptions()
	opts.Now = caSetNow.Add(MaxCASetLifetime + time.Hour)
	if _, err := Verify(context.Background(), token, keys, opts); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}
	opts.Now = caSetNow.Add(-time.Hour)
	if _, err := Verify(context.Background(), token, keys, opts); !errors.Is(err, ErrExpired) {
		t.Fatalf("not yet valid: %v", err)
	}
}

func TestSignCASetRefusesInvalidClaims(t *testing.T) {
	claims, private, _ := caSetFixture(t)
	for name, edit := range map[string]func(*CASetClaims){
		"type":            func(c *CASetClaims) { c.Type = "ssh_user_ca_set" },
		"principal":       func(c *CASetClaims) { c.Principal = "pb:m2" },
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
		"long lifetime":   func(c *CASetClaims) { c.ExpiresAt = c.IssuedAt + int64(MaxCASetLifetime/time.Second) + 1 },
		"exp before iat":  func(c *CASetClaims) { c.ExpiresAt = c.IssuedAt },
	} {
		c := claims
		edit(&c)
		if _, err := Sign("k1", private, c); !errors.Is(err, ErrInvalidClaims) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVerifyCASetRefusesUnknownClaimsAndHeader(t *testing.T) {
	claims, private, keys := caSetFixture(t)
	sign := func(header, body []byte) string {
		unsigned := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(body)
		return unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, []byte(unsigned)))
	}
	body, _ := json.Marshal(claims)
	extra := append(body[:len(body)-1:len(body)-1], []byte(`,"scope":"all"}`)...)
	good := []byte(`{"alg":"EdDSA","typ":"` + CASetTokenType + `","kid":"k1"}`)
	for name, token := range map[string]string{
		"unknown claim": sign(good, extra),
		"other typ":     sign([]byte(`{"alg":"EdDSA","typ":"paperboat-network-config+jwt","kid":"k1"}`), body),
		"other alg":     sign([]byte(`{"alg":"none","typ":"`+CASetTokenType+`","kid":"k1"}`), body),
	} {
		if _, err := Verify(context.Background(), token, keys, caSetOptions()); !errors.Is(err, ErrInvalidClaims) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Verify(context.Background(), sign(good, body), keys, caSetOptions()); err != nil {
		t.Fatalf("hand-signed control: %v", err)
	}
}

func TestVerifyCASetHasNoRevocationCountCap(t *testing.T) {
	claims, private, keys := caSetFixture(t)
	claims.RevokedKeyIDs = make([]string, 5000)
	for n := range claims.RevokedKeyIDs {
		claims.RevokedKeyIDs[n] = fmt.Sprintf("paperboat:user_%d:session_%d:m1", n, n)
	}
	got, err := Verify(context.Background(), signCASet(t, claims, private), keys, caSetOptions())
	if err != nil || len(got.RevokedKeyIDs) != 5000 {
		t.Fatalf("5000 revocations: %d, %v", len(got.RevokedKeyIDs), err)
	}
}
