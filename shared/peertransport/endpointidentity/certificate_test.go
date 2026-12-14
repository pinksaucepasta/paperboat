package endpointidentity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/clockleeway"
)

func TestCertificateIsDeterministicAndIdentityBound(t *testing.T) {
	rootPublic, rootPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	quicPublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	claims := Claims{AccountID: "account_01", Role: RoleMachine, EndpointID: "machine_01", QUICPublicKey: quicPublic, Generation: 3, Serial: 9, IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)}
	first, err := Sign(rootPrivate, claims)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Sign(rootPrivate, claims)
	if err != nil {
		t.Fatal(err)
	}
	firstRaw, _ := first.MarshalBinary()
	secondRaw, _ := second.MarshalBinary()
	if !bytes.Equal(firstRaw, secondRaw) || first.Fingerprint() != second.Fingerprint() {
		t.Fatal("same claims produced different certificates")
	}
	verified, err := Verify(firstRaw, rootPublic, Expected{AccountID: claims.AccountID, Role: claims.Role, EndpointID: claims.EndpointID, Generation: claims.Generation}, now)
	if err != nil {
		t.Fatal(err)
	}
	if verified.Claims.Serial != claims.Serial || !bytes.Equal(verified.Claims.QUICPublicKey, claims.QUICPublicKey) {
		t.Fatalf("verified claims=%+v", verified.Claims)
	}
	rootFingerprint, err := RootFingerprint(rootPublic)
	if err != nil || len(rootFingerprint) != 64 {
		t.Fatalf("root fingerprint=%q err=%v", rootFingerprint, err)
	}
}

func TestCertificateRejectsTamperingSubstitutionAndExpiry(t *testing.T) {
	rootPublic, rootPrivate, _ := ed25519.GenerateKey(rand.Reader)
	otherRoot, _, _ := ed25519.GenerateKey(rand.Reader)
	quicPublic, _, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Unix(1_800_000_000, 0).UTC()
	certificate, err := Sign(rootPrivate, Claims{AccountID: "account_01", Role: RoleCLI, EndpointID: "cli_01", QUICPublicKey: quicPublic, Generation: 2, Serial: 4, IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := certificate.MarshalBinary()
	newer := append([]byte(nil), raw...)
	newer[4] = ProtocolVersion + 1
	if _, err := Parse(newer); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("newer layout error=%v, want ErrUnsupportedVersion", err)
	}
	checks := []struct {
		name     string
		raw      []byte
		root     ed25519.PublicKey
		expected Expected
		now      time.Time
	}{
		{name: "wrong root", raw: raw, root: otherRoot, expected: Expected{AccountID: "account_01"}, now: now},
		{name: "wrong account", raw: raw, root: rootPublic, expected: Expected{AccountID: "account_02"}, now: now},
		{name: "wrong endpoint", raw: raw, root: rootPublic, expected: Expected{EndpointID: "cli_02"}, now: now},
		{name: "wrong role", raw: raw, root: rootPublic, expected: Expected{Role: RoleMachine}, now: now},
		{name: "wrong generation", raw: raw, root: rootPublic, expected: Expected{Generation: 3}, now: now},
		{name: "expired", raw: raw, root: rootPublic, expected: Expected{AccountID: "account_01"}, now: now.Add(time.Minute + clockleeway.Leeway)},
	}
	tampered := append([]byte(nil), raw...)
	tampered[12] ^= 1
	checks = append(checks, struct {
		name     string
		raw      []byte
		root     ed25519.PublicKey
		expected Expected
		now      time.Time
	}{name: "tampered", raw: tampered, root: rootPublic, expected: Expected{}, now: now})
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if _, err := Verify(check.raw, check.root, check.expected, check.now); err == nil {
				t.Fatal("invalid certificate accepted")
			}
		})
	}
}

func TestTLSLeafRequiresCertifiedQUICKey(t *testing.T) {
	rootPublic, rootPrivate, _ := ed25519.GenerateKey(rand.Reader)
	quicPublic, quicPrivate, _ := ed25519.GenerateKey(rand.Reader)
	_, wrongPrivate, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Unix(1_800_000_000, 0).UTC()
	certificate, err := Sign(rootPrivate, Claims{AccountID: "account_01", Role: RoleMachine, EndpointID: "machine_01", QUICPublicKey: quicPublic, Generation: 1, Serial: 1, IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewTLSCertificate(certificate, rootPublic, wrongPrivate, now, time.Hour); err == nil {
		t.Fatal("wrong QUIC private key accepted")
	}
	leaf, err := NewTLSCertificate(certificate, rootPublic, quicPrivate, now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if leaf.Leaf == nil {
		t.Fatal("no leaf issued for the certified QUIC key")
	}
}

func TestTLSVerifierSelectsPeerCertificateFromTrustedKeyID(t *testing.T) {
	localRoot, _, _ := ed25519.GenerateKey(rand.Reader)
	peerRoot, peerRootPrivate, _ := ed25519.GenerateKey(rand.Reader)
	peerQUIC, _, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Unix(1_800_000_000, 0).UTC()
	peer, err := Sign(peerRootPrivate, Claims{AccountID: "account_01", Role: RoleMachine, EndpointID: "machine_01", QUICPublicKey: peerQUIC, Generation: 2, Serial: 2, IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	peerRaw, err := peer.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	keyID := func(public ed25519.PublicKey) string {
		fingerprint := sha256.Sum256(public)
		return "aek_" + hex.EncodeToString(fingerprint[:])
	}
	key := func(public ed25519.PublicKey) TrustedKey {
		return TrustedKey{KeyID: keyID(public), PublicKey: public, Fingerprint: sha256.Sum256(public), Generation: 1}
	}
	trusted := []TrustedKey{key(localRoot), key(peerRoot)}
	expected := Expected{AccountID: "account_01", Role: RoleMachine, EndpointID: "machine_01", Generation: 2}
	verified, err := VerifyWithTrustedKey(peerRaw, keyID(peerRoot), trusted, expected, now)
	if err != nil {
		t.Fatalf("valid mixed-key peer rejected: %v", err)
	}
	if verified.Claims.EndpointID != "machine_01" || verified.Claims.Generation != 2 {
		t.Fatalf("verified claims=%+v", verified.Claims)
	}
	if _, err := VerifyWithTrustedKey(peerRaw, keyID(localRoot), trusted, expected, now); err == nil {
		t.Fatal("peer certificate accepted with the wrong trusted key ID")
	}
}

// Relays (relay/derpquic Verifier) and peers (native boundTLS) refuse a leaf spanning more than 24 h + 1 min.
func TestTLSLeafSpanStaysWithinTheRelayBound(t *testing.T) {
	rootPublic, rootPrivate, _ := ed25519.GenerateKey(rand.Reader)
	quicPublic, quicPrivate, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Unix(1_800_000_000, 0).UTC()
	certificate, err := Sign(rootPrivate, Claims{AccountID: "account_01", Role: RoleMachine, EndpointID: "machine_01", QUICPublicKey: quicPublic, Generation: 1, Serial: 1, IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(90 * 24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := NewTLSCertificate(certificate, rootPublic, quicPrivate, now, maximumLeafLifetime)
	if err != nil {
		t.Fatal(err)
	}
	if span := leaf.Leaf.NotAfter.Sub(leaf.Leaf.NotBefore); span > 24*time.Hour+time.Minute {
		t.Fatalf("leaf spans %v; relays and peers refuse more than 24h1m", span)
	}
}

// A machine whose clock is 10 minutes fast or slow (X-27) must still build its QUIC leaf; a clock
// 30 minutes off is refused. (Peer acceptance now runs through the peertransport verifier, not
// the removed ClientTLS builder this test used to exercise.)
func TestTLSLeafAcceptedAcrossTenMinutesOfClockSkew(t *testing.T) {
	rootPublic, rootPrivate, _ := ed25519.GenerateKey(rand.Reader)
	quicPublic, quicPrivate, _ := ed25519.GenerateKey(rand.Reader)
	truth := time.Unix(1_800_000_000, 0).UTC()
	certificate, err := Sign(rootPrivate, Claims{AccountID: "account_01", Role: RoleMachine, EndpointID: "machine_01", QUICPublicKey: quicPublic, Generation: 1, Serial: 1, IssuedAt: truth.Add(-time.Minute), ExpiresAt: truth.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	for _, skew := range []time.Duration{0, 10 * time.Minute, -10 * time.Minute} {
		if _, err := NewTLSCertificate(certificate, rootPublic, quicPrivate, truth.Add(skew), time.Hour); err != nil {
			t.Fatalf("skew %v: leaf: %v", skew, err)
		}
	}
	if _, err := NewTLSCertificate(certificate, rootPublic, quicPrivate, truth.Add(-2*clockleeway.Leeway), time.Hour); err == nil {
		t.Fatal("a clock 30 minutes off was accepted")
	}
}
