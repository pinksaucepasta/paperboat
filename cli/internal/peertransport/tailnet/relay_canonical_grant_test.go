package tailnet

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/base64url/base64urltest"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

// A server-signed relay grant has exactly one accepted spelling: its signature with a CR/LF or a flipped unused
// trailing bit is the same bytes to a lenient decoder (Strict() still skipped CR/LF) and is refused.
func TestRelayGrantRefusesNonCanonicalSignatureSpellings(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	now := time.Now().Unix()
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	node := RegionalNode{NodeID: "relay_a", NodeGeneration: 1, ProcessEpoch: "epoch_relay_a", Region: "test", FailureDomain: "test", Roles: []string{"relay"}, Transports: []string{"derp_quic"}, EndpointHost: "relay.example.test", EndpointQUICPort: 443, State: "ready", ObservedAt: now, ExpiresAt: now + 60, CapacityUsed: 1, CapacityObservedAt: now}
	candidates := RegionalCandidates{Schema: "paperboat.regional-candidates.v1", Issuer: cfg.Issuer, Audience: "paperboat-regional-candidates", AccountID: cfg.Self.AccountID, EndpointID: cfg.Self.EndpointID, AuthorizationGeneration: cfg.Generation, Generation: 1, IssuedAt: now, ExpiresAt: now + 60, Nodes: []RegionalNode{node}}
	if err := a.ApplyRegionalCandidates(t.Context(), regionalToken(t, signer, candidates)); err != nil {
		t.Fatal(err)
	}
	g := peernetwork.RelayGrant{Version: 1, Issuer: cfg.Issuer, Audience: "paperboat-relay", IssuedAt: now, ExpiresAt: now + 60, Generation: cfg.Generation, AccountID: cfg.Self.AccountID, EndpointID: cfg.Self.EndpointID, WireGuardPublicKey: cfg.Self.WireGuardPublicKey, CertificateFingerprint: cfg.Self.QUICCertificateFingerprint, QUICPublicKey: cfg.Self.QUICPublicKey, NodeID: node.NodeID, NodeGeneration: node.NodeGeneration, ProcessEpoch: node.ProcessEpoch}
	g.Memberships = grantMemberships(cfg.Peers[0].Scopes...)
	header, _ := json.Marshal(map[string]string{"alg": "EdDSA", "typ": "paperboat-relay-grant+jwt", "kid": "network_test"})
	body, _ := json.Marshal(g)
	signed := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(body)
	signature := base64.RawURLEncoding.EncodeToString(ed25519.Sign(signer, []byte(signed)))
	variants := base64urltest.NonCanonical(signature)
	if len(variants) != 2 {
		t.Fatalf("signature has no unused trailing bits: %d variants", len(variants))
	}
	for _, s := range append(variants, strings.Replace(variants[0], "\n", "\r", 1)) {
		if err := a.ApplyRelayGrants(t.Context(), []string{signed + "." + s}); !errors.Is(err, ErrAuthority) {
			t.Fatalf("grant signature spelled %q: err %v, want ErrAuthority", s, err)
		}
	}
	if err := a.ApplyRelayGrants(t.Context(), []string{signed + "." + signature}); err != nil {
		t.Fatalf("canonical grant refused: %v", err)
	}
}
