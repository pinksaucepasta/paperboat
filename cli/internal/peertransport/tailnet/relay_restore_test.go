package tailnet

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

// relayAnswer is a control plane answering every renewal with result.
type relayAnswer struct {
	result api.PeerNetworkConfigurationResult
}

func (relayAnswer) RegisterPeerNetwork(context.Context, api.PeerNetworkRegistration) (api.PeerNetworkRegistrationResult, error) {
	return api.PeerNetworkRegistrationResult{}, nil
}
func (r relayAnswer) PeerNetworkConfiguration(context.Context, api.PeerNetworkConfigurationRequest) (api.PeerNetworkConfigurationResult, error) {
	return r.result, nil
}

// Behind NAT a daemon restarted while Paperboat was unreachable restored its peers but no relay, so it reached no peer
// until Paperboat answered (a Windows test VM runner -> Linux test machine container, carrier_dial timed out, 2026-11-16). The relay list and
// grants of the last answer are now restored with the configuration; a later answer that withdraws them (or a newer
// configuration generation) leaves nothing to restore.
func TestRestartWithoutPaperboatRestoresTheLastRelays(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	now := time.Now().Unix()
	node := RegionalNode{NodeID: "relay_a", NodeGeneration: 1, ProcessEpoch: "epoch_relay_a", Region: "test", FailureDomain: "test", Roles: []string{"relay"}, Transports: []string{"derp_quic"}, EndpointHost: "relay.example.test", EndpointQUICPort: 443, State: "ready", ObservedAt: now, ExpiresAt: now + 3600, CapacityObservedAt: now}
	candidates := RegionalCandidates{Schema: "paperboat.regional-candidates.v1", Issuer: cfg.Issuer, Audience: "paperboat-regional-candidates", AccountID: cfg.Self.AccountID, EndpointID: cfg.Self.EndpointID, AuthorizationGeneration: cfg.Generation, Generation: cfg.Generation, IssuedAt: now, ExpiresAt: now + 3600, Nodes: []RegionalNode{node}}
	g := peernetwork.RelayGrant{Version: 1, Issuer: cfg.Issuer, Audience: "paperboat-relay", IssuedAt: now, ExpiresAt: now + 3600, Generation: cfg.Generation, AccountID: cfg.Self.AccountID, EndpointID: cfg.Self.EndpointID, WireGuardPublicKey: cfg.Self.WireGuardPublicKey, CertificateFingerprint: cfg.Self.QUICCertificateFingerprint, QUICPublicKey: cfg.Self.QUICPublicKey, NodeID: node.NodeID, NodeGeneration: node.NodeGeneration, ProcessEpoch: node.ProcessEpoch}
	g.Memberships = grantMemberships(cfg.Peers[0].Scopes[0])
	header, _ := json.Marshal(map[string]string{"alg": "EdDSA", "typ": "paperboat-relay-grant+jwt", "kid": "network_test"})
	body, _ := json.Marshal(g)
	signed := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(body)
	grant := signed + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(signer, []byte(signed)))
	answered := api.PeerNetworkConfigurationResult{Configuration: networkToken(t, signer, cfg), CandidateSet: regionalToken(t, signer, candidates), RelayGrants: []string{grant}}
	if err := a.Refresh(t.Context(), relayAnswer{answered}); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()

	restartedRelays := func() int {
		t.Helper()
		next, err := NewAuthority(AuthorityOptions{Store: a.options.Store, Issuer: a.options.Issuer, Self: a.options.Self, Keys: unreachableKeys{}})
		if err != nil {
			t.Fatal(err)
		}
		defer next.Close()
		if err := next.Restore(t.Context()); err != nil {
			t.Fatal("restore:", err)
		}
		nodes, _ := next.RegionalNodes(time.Now())
		// The engine starts on the restored relays before the signing keys are fetched: a CLI restarted from its cache
		// otherwise dialed without a relay and lost its first handshake (P-15 staging, cold pb ssh 5.5 s -> 8-9 s).
		regions, err := next.ConfigureRegionalRelays(relayTestTLS(t))
		if err != nil {
			t.Fatal(err)
		}
		next.relay.mu.Lock()
		defer next.relay.mu.Unlock()
		if len(nodes) != len(next.relay.grants) || len(regions) != len(nodes) {
			t.Fatalf("%d relays restored with %d grants, %d usable by the engine", len(nodes), len(next.relay.grants), len(regions))
		}
		return len(next.relay.grants)
	}
	if n := restartedRelays(); n != 1 {
		t.Fatalf("restart without Paperboat restored %d relays, want the last known one", n)
	}

	// A newer answer without relays (withdrawn, or the account's relays removed) replaces the saved ones.
	b, err := NewAuthority(AuthorityOptions{Store: a.options.Store, Issuer: a.options.Issuer, Self: a.options.Self, Keys: a.options.Keys})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Generation++
	if err := b.Refresh(t.Context(), relayAnswer{api.PeerNetworkConfigurationResult{Configuration: networkToken(t, signer, cfg)}}); err != nil {
		t.Fatal(err)
	}
	_ = b.Close()
	if n := restartedRelays(); n != 0 {
		t.Fatalf("withdrawn relays came back after a restart: %d", n)
	}

	// A relay file of another configuration generation applies nothing (its claims no longer match).
	b, _ = NewAuthority(AuthorityOptions{Store: a.options.Store, Issuer: a.options.Issuer, Self: a.options.Self, Keys: a.options.Keys})
	if err := b.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	b.saveRelays(answered.CandidateSet, answered.RelayGrants) // generation 1 relays beside the generation 2 configuration
	_ = b.Close()
	if n := restartedRelays(); n != 0 {
		t.Fatalf("relays of an older generation were restored: %d", n)
	}
}

// During an update the machine's next pb took the first relay of the list as its home, whose order goes by load, and computers
// followed it there, away from the relay with the open streams of the pb before. It starts on that one's home and stays there
// while the relay is listed.
func TestTheNextProcessKeepsTheHomeRelay(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	now := time.Now().Unix()
	candidates := RegionalCandidates{Schema: "paperboat.regional-candidates.v1", Issuer: cfg.Issuer, Audience: "paperboat-regional-candidates", AccountID: cfg.Self.AccountID, EndpointID: cfg.Self.EndpointID, AuthorizationGeneration: cfg.Generation, Generation: cfg.Generation, IssuedAt: now, ExpiresAt: now + 3600}
	var grants []string
	for _, id := range []string{"relay_a", "relay_b"} {
		node := RegionalNode{NodeID: id, NodeGeneration: 1, ProcessEpoch: "epoch_" + id, Region: "test", FailureDomain: id, Roles: []string{"relay"}, Transports: []string{"derp_quic"}, EndpointHost: id[len(id)-1:] + ".example.test", EndpointQUICPort: 443, State: "ready", ObservedAt: now, ExpiresAt: now + 3600, CapacityObservedAt: now}
		candidates.Nodes = append(candidates.Nodes, node)
		g := peernetwork.RelayGrant{Version: 1, Issuer: cfg.Issuer, Audience: "paperboat-relay", IssuedAt: now, ExpiresAt: now + 3600, Generation: cfg.Generation, AccountID: cfg.Self.AccountID, EndpointID: cfg.Self.EndpointID, WireGuardPublicKey: cfg.Self.WireGuardPublicKey, CertificateFingerprint: cfg.Self.QUICCertificateFingerprint, QUICPublicKey: cfg.Self.QUICPublicKey, NodeID: id, NodeGeneration: 1, ProcessEpoch: node.ProcessEpoch}
		g.Memberships = grantMemberships(cfg.Peers[0].Scopes[0])
		header, _ := json.Marshal(map[string]string{"alg": "EdDSA", "typ": "paperboat-relay-grant+jwt", "kid": "network_test"})
		body, _ := json.Marshal(g)
		signed := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(body)
		grants = append(grants, signed+"."+base64.RawURLEncoding.EncodeToString(ed25519.Sign(signer, []byte(signed))))
	}
	if err := a.Refresh(t.Context(), relayAnswer{api.PeerNetworkConfigurationResult{Configuration: networkToken(t, signer, cfg), CandidateSet: regionalToken(t, signer, candidates), RelayGrants: grants}}); err != nil {
		t.Fatal(err)
	}
	a.saveHome("relay_b") // as reported with a renewal
	defer a.Close()

	next, err := NewAuthority(AuthorityOptions{Store: a.options.Store, Issuer: a.options.Issuer, Self: a.options.Self, Keys: unreachableKeys{}})
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if err := next.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	regions, err := next.ConfigureRegionalRelays(relayTestTLS(t))
	if err != nil || len(regions) != 2 {
		t.Fatalf("%d relays: %v", len(regions), err)
	}
	if regions[0].RegionID != regionalID("relay_b") || next.relay.node.NodeID != "relay_b" {
		t.Fatalf("the next process starts on %s", next.relay.node.NodeID)
	}
	if got := next.homeFor(candidates.Nodes, ""); got != "relay_b" {
		t.Fatalf("a later list moved the home to %q", got)
	}
	if got := next.homeFor(candidates.Nodes[:1], ""); got != "" && got != "relay_a" {
		t.Fatalf("home %q is not listed", got)
	}
}

// A re-enrolled machine kept its earlier enrollment's pair beside the new one, and a reader of
// peer-network-relays-v1-*.json matched both. A shared store (the CLI's profile directory) keeps every endpoint's pair.
func TestRefreshRemovesSupersededPeerNetworkFilesFromASingleEndpointStore(t *testing.T) {
	for _, single := range []bool{true, false} {
		a, cfg, signer, _ := networkTestAuthority(t)
		a.options.SingleEndpointStore = single
		store, issuer, account, self := a.options.Store, a.options.Issuer, a.options.Self.AccountID, a.options.Self.EndpointID
		if err := store.SavePeerNetworkConfiguration(issuer, account, "endpoint_earlier", "earlier"); err != nil {
			t.Fatal(err)
		}
		if err := store.SavePeerNetworkRelays(issuer, account, "endpoint_earlier", []byte("{}")); err != nil {
			t.Fatal(err)
		}
		if err := a.Refresh(t.Context(), relayAnswer{api.PeerNetworkConfigurationResult{Configuration: networkToken(t, signer, cfg)}}); err != nil {
			t.Fatal(err)
		}
		for endpoint, want := range map[string]bool{self: true, "endpoint_earlier": !single} {
			configuration, err := store.LoadPeerNetworkConfiguration(issuer, account, endpoint, MaxConfigurationBytes)
			if err != nil {
				t.Fatal(err)
			}
			relays, err := store.LoadPeerNetworkRelays(issuer, account, endpoint, maxPersistedRelaysBytes)
			if err != nil {
				t.Fatal(err)
			}
			if (configuration != "") != want || (relays != nil) != want {
				t.Fatalf("single=%t %s: configuration kept=%t relays kept=%t, want %t", single, endpoint, configuration != "", relays != nil, want)
			}
		}
		_ = a.Close()

		// A restart alone removes a pair that is already there (installed pb updated over a two-pair store).
		if err := store.SavePeerNetworkRelays(issuer, account, "endpoint_earlier", []byte("{}")); err != nil {
			t.Fatal(err)
		}
		if err := store.SavePeerNetworkConfiguration(issuer, account, "endpoint_earlier", "earlier"); err != nil {
			t.Fatal(err)
		}
		restarted, err := NewAuthority(a.options)
		if err != nil {
			t.Fatal(err)
		}
		if err := restarted.Restore(t.Context()); err != nil {
			t.Fatal(err)
		}
		_ = restarted.Close()
		relays, err := store.LoadPeerNetworkRelays(issuer, account, "endpoint_earlier", maxPersistedRelaysBytes)
		if err != nil {
			t.Fatal(err)
		}
		if (relays == nil) != single {
			t.Fatalf("single=%t: earlier relays removed at restart=%t", single, relays == nil)
		}
	}
}

// relayTestTLS is a carrier TLS configuration with one self-signed certificate.
func relayTestTLS(t *testing.T) *tls.Config {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}
	raw, err := x509.CreateCertificate(rand.Reader, cert, cert, public, private)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{raw}, PrivateKey: private}}}
}
