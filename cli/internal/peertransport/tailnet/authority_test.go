package tailnet

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"tailscale.com/tailcfg"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=authority-tests
	"tailscale.com/tstest/integration"
	"tailscale.com/types/key"
	"tailscale.com/wgengine/filter"
)

type networkTestKeys map[string]ed25519.PublicKey

type networkAPIFunc struct {
	register      func(context.Context, api.PeerNetworkRegistration) (api.PeerNetworkRegistrationResult, error)
	configuration func(context.Context, string) (string, error)
	// requests, when set, sees every configuration request.
	requests func(api.PeerNetworkConfigurationRequest)
}

func (n networkAPIFunc) RegisterPeerNetwork(ctx context.Context, r api.PeerNetworkRegistration) (api.PeerNetworkRegistrationResult, error) {
	return n.register(ctx, r)
}
func (n networkAPIFunc) PeerNetworkConfiguration(ctx context.Context, request api.PeerNetworkConfigurationRequest) (api.PeerNetworkConfigurationResult, error) {
	if n.requests != nil {
		n.requests(request)
	}
	token, err := n.configuration(ctx, request.OperationID)
	return api.PeerNetworkConfigurationResult{Configuration: token}, err
}

func TestNetworkRegistrationLostResponseAndRefreshRecovery(t *testing.T) {
	a, c, signer, _ := networkTestAuthority(t)
	c.ExpiresAt = c.IssuedAt + int64((7*time.Minute)/time.Second)
	calls := 0
	var previous api.PeerNetworkRegistration
	client := networkAPIFunc{
		register: func(_ context.Context, r api.PeerNetworkRegistration) (api.PeerNetworkRegistrationResult, error) {
			calls++
			if calls == 2 && r != previous {
				t.Error("interrupted registration did not replay exact operation")
			}
			previous = r
			if c.Self.WireGuardPublicKey != r.WireGuardPublicKey {
				c.Self.KeyGeneration = r.ExpectedKeyGeneration + 1
			}
			c.Self.WireGuardPublicKey = r.WireGuardPublicKey
			if calls == 1 {
				return api.PeerNetworkRegistrationResult{}, errors.New("lost response")
			}
			return api.PeerNetworkRegistrationResult{KeyGeneration: c.Self.KeyGeneration, VirtualAddress: c.Self.VirtualAddress}, nil
		},
		configuration: func(context.Context, string) (string, error) { c.Generation++; return networkToken(t, signer, c), nil },
	}
	if a.Register(t.Context(), client, false) == nil {
		t.Fatal("lost response not reported")
	}
	if err := a.Register(t.Context(), client, false); err != nil {
		t.Fatal(err)
	}
	if err := a.Register(t.Context(), client, false); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || c.Self.KeyGeneration != 1 {
		t.Fatal("ordinary registration changed a healthy network key")
	}
	if err := a.Register(t.Context(), client, true); err != nil {
		t.Fatal(err)
	}
	if calls != 4 || c.Self.KeyGeneration != 2 {
		t.Fatal("deliberate rotation did not advance binding")
	}
	client.configuration = func(context.Context, string) (string, error) {
		return "", &api.APIError{Status: 503, Code: "peer_network_unavailable"}
	}
	if a.Refresh(t.Context(), client) == nil || !a.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatal("partition discarded still-valid authority")
	}
	client.configuration = func(context.Context, string) (string, error) {
		return "", &api.APIError{Status: 403, Code: "peer_network_denied"}
	}
	if a.Refresh(t.Context(), client) == nil || a.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatal("explicit denial retained authority")
	}
	client.configuration = func(context.Context, string) (string, error) { c.Generation++; return networkToken(t, signer, c), nil }
	if err := a.Refresh(t.Context(), client); err != nil || !a.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatal("fresh authorized recovery failed", err)
	}
}

// A live operation's scope ends as soon as the server announces the change: revoking a machine or an
// access grant moves peer_network or inventory, and those topics wake RequestRefresh (F21-18). The engine
// no longer fetches its whole configuration every second while a scope is admitted.
func TestLiveNativeScopeObservesAnnouncedWithdrawalWithinASecond(t *testing.T) {
	a, c, signer, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	release, err := a.TrackAdmittedScope("machine_test", "grant_test", "terminal", "dial")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var withdrawn atomic.Bool
	first := make(chan struct{}, 1)
	client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
		c.Generation++
		if withdrawn.Load() {
			c.Peers = nil
		}
		select {
		case first <- struct{}{}:
		default:
		}
		return networkToken(t, signer, c), nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, client) }()
	defer func() { cancel(); <-done }()
	select {
	case <-first:
	case <-time.After(40 * time.Second):
		t.Fatal("initial network refresh unavailable")
	}
	withdrawn.Store(true)
	a.RequestRefresh() // what the peer_network or inventory event does
	deadline := time.Now().Add(2500 * time.Millisecond)
	for a.AllowsAdmitted("machine_test", "grant_test", "terminal", "dial") {
		if time.Now().After(deadline) {
			t.Fatal("live operation waited for the regular renewal to observe an announced withdrawal")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestNetworkRunCloseCancelsPendingRefresh(t *testing.T) {
	a, _, _, _ := networkTestAuthority(t)
	started := make(chan struct{})
	finished := make(chan error, 1)
	client := networkAPIFunc{configuration: func(ctx context.Context, _ string) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}}
	go func() { finished <- a.Run(t.Context(), client) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("refresh not started")
	}
	_ = a.Close()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("close did not cancel pending refresh")
	}
}

func TestNetworkRefreshWaitRespectsContextCancellation(t *testing.T) {
	a, _, _, _ := networkTestAuthority(t)
	started := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan error, 1)
	client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
		close(started)
		<-release
		return "", errors.New("released refresh")
	}}
	go func() { firstDone <- a.Refresh(t.Context(), client) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first refresh did not acquire serialization slot")
	}

	waitCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.Refresh(waitCtx, client); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting refresh error = %v, want context cancellation", err)
	}
	close(release)
	if err := <-firstDone; err == nil {
		t.Fatal("released refresh unexpectedly succeeded")
	}
}

func (k networkTestKeys) Lookup(_ context.Context, id string) (ed25519.PublicKey, bool, error) {
	p, ok := k[id]
	return p, ok, nil
}

type networkTestStore struct {
	values map[string]string
	fail   bool
	onSet  func()
}

func (s *networkTestStore) Get(k string) (string, error) {
	v, ok := s.values[k]
	if !ok {
		return "", config.ErrSecretNotFound
	}
	return v, nil
}
func (s *networkTestStore) Set(k, v string) error {
	if s.onSet != nil {
		s.onSet()
	}
	if s.fail {
		return errors.New("injected custody failure")
	}
	s.values[k] = v
	return nil
}
func (s *networkTestStore) Delete(k string) error { delete(s.values, k); return nil }
func networkToken(t *testing.T, priv ed25519.PrivateKey, c NetworkConfiguration) string {
	t.Helper()
	header, _ := json.Marshal(map[string]string{"alg": "EdDSA", "typ": "paperboat-network-config+jwt", "kid": "network_test"})
	body, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	data := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(body)
	return data + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, []byte(data)))
}
func networkTokenWithRetiredRelayPairs(t *testing.T, priv ed25519.PrivateKey, c NetworkConfiguration) string {
	t.Helper()
	header, _ := json.Marshal(map[string]string{"alg": "EdDSA", "typ": "paperboat-network-config+jwt", "kid": "network_test"})
	body, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(body, &claims); err != nil {
		t.Fatal(err)
	}
	claims["relay_pairs"] = []any{}
	body, err = json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	data := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(body)
	return data + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, []byte(data)))
}
func networkTestBinding(role, id, addr string, k key.NodePrivate) NetworkBinding {
	p := k.Public().AppendTo(nil)
	fp := sha256.Sum256([]byte("quic:" + id))
	disco := mesh.DiscoPublicForNode(k).AppendTo(nil)
	b := NetworkBinding{AccountID: "account_test", EndpointID: id, Role: role, EndpointGeneration: 1, KeyGeneration: 1, WireGuardPublicKey: base64.RawURLEncoding.EncodeToString(p), DiscoPublicKey: base64.RawURLEncoding.EncodeToString(disco), QUICCertificateFingerprint: hex.EncodeToString(fp[:]), QUICPublicKey: base64.RawURLEncoding.EncodeToString(fp[:]), VirtualAddress: addr}
	if role == "machine" {
		b.MachineID = id
		b.MachineGeneration = 1
	}
	return b
}
func networkTestAuthority(t *testing.T) (*Authority, NetworkConfiguration, ed25519.PrivateKey, *networkTestStore) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	local, remote := key.NewNode(), key.NewNode()
	self := networkTestBinding("cli", "cli_test", "fd7a:115c:a1e0::1", local)
	peer := networkTestBinding("machine", "machine_test", "fd7a:115c:a1e0::2", remote)
	secrets := &networkTestStore{values: map[string]string{}}
	a, err := NewAuthority(AuthorityOptions{Store: config.ProfileStore{Path: shorttemp.Dir(t), Secrets: secrets}, Issuer: "https://api.example.test", Self: self, Keys: networkTestKeys{"network_test": pub}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	err = a.state(func(s *config.PeerNetworkState) error {
		raw := local.Raw32()
		s.PendingKey = append([]byte(nil), raw[:]...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	cfg := NetworkConfiguration{Version: 1, Issuer: a.options.Issuer, Audience: "paperboat-network", IssuedAt: now, ExpiresAt: now + 300, Generation: 1, Self: self, Peers: []NetworkPeer{{Identity: peer, Scopes: []NetworkScope{{ResourceKind: "machine_access", ResourceID: "grant_test", ResourceGeneration: 1, Capability: "terminal", Direction: "dial", Port: 443, ExpiresAt: now + 300}}}}}
	return a, cfg, priv, secrets
}

func TestNetworkAuthorityRejectsInvalidBindingsAndScopes(t *testing.T) {
	cases := map[string]func(*NetworkConfiguration){
		"wrong_account": func(c *NetworkConfiguration) { c.Self.AccountID = "other" },
		"wrong_role":    func(c *NetworkConfiguration) { c.Self.Role = "machine" },
		"wrong_certificate": func(c *NetworkConfiguration) {
			c.Self.QUICCertificateFingerprint = hex.EncodeToString(make([]byte, 32))
		},
		"wrong_key": func(c *NetworkConfiguration) {
			c.Self.WireGuardPublicKey = base64.RawURLEncoding.EncodeToString(key.NewNode().Public().AppendTo(nil))
		},
		"ungranted":                 func(c *NetworkConfiguration) { c.Peers[0].Scopes = nil },
		"wrong_direction":           func(c *NetworkConfiguration) { c.Peers[0].Scopes[0].Direction = "accept" },
		"wrong_port":                func(c *NetworkConfiguration) { c.Peers[0].Scopes[0].Port = 22 },
		"unknown_scope":             func(c *NetworkConfiguration) { c.Peers[0].Scopes[0].Capability = "execute_everything" },
		"retired_on_machine_access": func(c *NetworkConfiguration) { c.Peers[0].Scopes[0].Capability = "retired" },
		"terminal_on_retired_session": func(c *NetworkConfiguration) {
			c.Peers[0].Scopes[0].ResourceKind = "retired_session"
		},
		"expired": func(c *NetworkConfiguration) { c.IssuedAt = time.Now().Unix() - 2; c.ExpiresAt = time.Now().Unix() - 1 },
		"future": func(c *NetworkConfiguration) {
			c.IssuedAt = time.Now().Add(derpquic.MaxClockSkew + time.Minute).Unix()
			c.ExpiresAt = c.IssuedAt + 300
		},
		"missing_scope_expiry": func(c *NetworkConfiguration) { c.Peers[0].Scopes[0].ExpiresAt = 0 },
		"scope_expired":        func(c *NetworkConfiguration) { c.Peers[0].Scopes[0].ExpiresAt = c.IssuedAt },
		"address_collision":    func(c *NetworkConfiguration) { c.Peers[0].Identity.VirtualAddress = c.Self.VirtualAddress },
		"oversized_peers": func(c *NetworkConfiguration) {
			for len(c.Peers) <= peernetwork.MaxEndpoints {
				c.Peers = append(c.Peers, c.Peers[0])
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			a, c, priv, _ := networkTestAuthority(t)
			mutate(&c)
			if name == "scope_expired" {
				if err := a.Apply(t.Context(), networkToken(t, priv, c)); err != nil {
					t.Fatal("retained signed scope rejected", err)
				}
				if a.Allows("machine_test", "grant_test", "terminal", "dial") {
					t.Fatal("expired scope admitted new operation")
				}
				if release, err := a.TrackAdmittedScope("machine_test", "grant_test", "terminal", "dial"); err == nil {
					release()
					t.Fatal("expired scope gained a new live-operation ref")
				}
				return
			}
			// A scope of a kind or capability this build does not know (a newer server's) and a peer left without
			// scopes authorize nothing; they never fail the rest of the configuration (peernetwork.DropUnknownScopes).
			switch name {
			case "ungranted", "unknown_scope", "retired_on_machine_access", "terminal_on_retired_session":
				if err := a.Apply(context.Background(), networkToken(t, priv, c)); err != nil {
					t.Fatal("a configuration with an unknown scope was refused whole:", err)
				}
				if a.Allows("machine_test", "grant_test", "terminal", "dial") || a.Allows("machine_test", "grant_test", "retired", "dial") || a.Allows("machine_test", "grant_test", "execute_everything", "dial") {
					t.Fatal("an unknown scope authorized an operation")
				}
				return
			}
			if err := a.Apply(context.Background(), networkToken(t, priv, c)); err == nil {
				t.Fatal("invalid authority accepted")
			}
			if a.Allows("machine_test", "grant_test", "terminal", "dial") {
				t.Fatal("invalid authority installed")
			}
		})
	}
	a, c, priv, _ := networkTestAuthority(t)
	token := networkToken(t, priv, c)
	token = token[:len(token)-4] + "AAAA"
	if a.Apply(context.Background(), token) == nil {
		t.Fatal("invalid signature accepted")
	}
}

func TestNetworkAuthorityRejectsRetiredMachineRelayClaims(t *testing.T) {
	a, c, priv, _ := networkTestAuthority(t)
	if err := a.Apply(context.Background(), networkTokenWithRetiredRelayPairs(t, priv, c)); err == nil {
		t.Fatal("retired enrolled-machine relay claim was accepted")
	}
	if a.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatal("retired relay claim installed network authority")
	}
}

func TestNetworkAuthorityAcceptsSignedCrossAccountPeer(t *testing.T) {
	a, cfg, private, _ := networkTestAuthority(t)
	cfg.Peers[0].Identity.AccountID = "shared_machine_owner"
	if err := a.Apply(t.Context(), networkToken(t, private, cfg)); err != nil {
		t.Fatal(err)
	}
	if !a.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatal("signed cross-account machine scope was not installed")
	}
}

func TestNetworkAdmissionDoesNotAuthorizeApplicationStreams(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	cfg.Peers[0].Scopes = []NetworkScope{{ResourceKind: "machine_network", ResourceID: "network_pair", ResourceGeneration: 1, Capability: "connect", Direction: "dial", Port: 443, ExpiresAt: cfg.ExpiresAt}}
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	for _, resource := range []string{"grant_test", "machine_test", "", "*"} {
		for _, capability := range []string{"terminal", "exec", "private_access", "file_transfer", "managed_ssh", "config_compare"} {
			if a.Allows("machine_test", resource, capability, "dial") {
				t.Fatalf("network admission authorized %s / %s", resource, capability)
			}
		}
	}
	cfg.Generation++
	cfg.Peers[0].Identity.AccountID = "another_account"
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err == nil {
		t.Fatal("cross-account personal network admission accepted")
	}
}

func TestExactApplicationScopeRejectsWildcardRequests(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	for _, resource := range []string{"machine_test", "", "*", "other_grant"} {
		if a.Allows("machine_test", resource, "terminal", "dial") {
			t.Fatalf("ungranted resource %q accepted", resource)
		}
	}
}

func TestPersonalMachinePeersHaveOnlyNetworkAdmission(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	cfg.Self.Role, cfg.Self.MachineID, cfg.Self.MachineGeneration = "machine", cfg.Self.EndpointID, 1
	a.options.Self = cfg.Self
	cfg.Peers[0].Scopes = []NetworkScope{{ResourceKind: "machine_network", ResourceID: "network_pair", ResourceGeneration: 1, Capability: "connect", Direction: "dial", Port: 443, ExpiresAt: cfg.ExpiresAt}}
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal("personal machine network admission rejected:", err)
	}
	cfg.Generation++
	cfg.Peers[0].Scopes[0].ResourceKind = "machine_access"
	cfg.Peers[0].Scopes[0].Capability = "terminal"
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err == nil {
		t.Fatal("machine-to-machine network admission gained a terminal scope")
	}
}

func TestReorderedNetworkAuthorityKeepsCurrentButConflictingGenerationFailsClosed(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	cfg.Generation = 2
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	older := cfg
	older.Generation = 1
	if err := a.Apply(t.Context(), networkToken(t, signer, older)); !errors.Is(err, ErrStaleAuthority) || !a.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatalf("reordered authority retired valid grants: %v", err)
	}
	cfg.Peers[0].Scopes[0].ResourceID = "conflicting_grant"
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); !errors.Is(err, ErrAuthority) || a.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatalf("conflicting generation did not fail closed: %v", err)
	}
}

// During an update both workers store here. An answer older than what the other one stored must not count as this one's
// newest: it would miss the revocation in between until its next regular renewal.
func TestAnOlderAnswerDoesNotLeaveAWorkerBehindTheOther(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	other, err := NewAuthority(a.options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	between, revoked := cfg, cfg
	between.Generation, revoked.Generation, revoked.Peers = 2, 3, nil
	if err := other.Apply(t.Context(), networkToken(t, signer, revoked)); err != nil {
		t.Fatal(err)
	}
	answers := []NetworkConfiguration{between, between, between, revoked}
	client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
		next := answers[0]
		answers = answers[1:]
		return networkToken(t, signer, next), nil
	}}
	if err := a.Refresh(t.Context(), client); !errors.Is(err, ErrStaleAuthority) {
		t.Fatalf("two answers older than the stored configuration: %v, want an error that is retried", err)
	}
	if err := a.Refresh(t.Context(), client); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Peer("machine_test"); !errors.Is(err, ErrAdmission) {
		t.Fatal("the revocation the other worker applied did not reach this one:", err)
	}
}

func TestNetworkAuthorityRotationReplayRestartAndFailedWrite(t *testing.T) {
	a, c, priv, secrets := networkTestAuthority(t)
	ctx := context.Background()
	token := networkToken(t, priv, c)
	if err := a.Apply(ctx, token); err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(ctx, token); err != nil {
		t.Fatal("identical replay rejected:", err)
	}
	changed := c
	changed.Peers = nil
	if !errors.Is(a.Apply(ctx, networkToken(t, priv, changed)), ErrAuthority) {
		t.Fatal("same generation change accepted")
	}
	if err := a.Apply(ctx, token); err != nil {
		t.Fatal(err)
	}
	public, generation, err := a.PrepareKey(true)
	if err != nil || generation != 1 {
		t.Fatal("prepare rotation failed")
	}
	publicAgain, _, err := a.PrepareKey(true)
	if err != nil || publicAgain != public {
		t.Fatal("pending key lost")
	}
	c.Generation++
	c.Self.KeyGeneration++
	c.Self.WireGuardPublicKey = public
	secrets.fail = true
	if a.Apply(ctx, networkToken(t, priv, c)) == nil {
		t.Fatal("failed durable write installed authority")
	}
	if a.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatal("traffic admitted after storage failure")
	}
	secrets.fail = false
	if err := a.Apply(ctx, networkToken(t, priv, c)); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewAuthority(a.options)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if !errors.Is(restarted.Apply(ctx, token), ErrStaleAuthority) {
		t.Fatal("restart revived old authority")
	}
	if err := restarted.Apply(ctx, networkToken(t, priv, c)); err != nil {
		t.Fatal(err)
	}
	c.Generation++
	c.Peers = nil
	if err := restarted.Apply(ctx, networkToken(t, priv, c)); err != nil {
		t.Fatal(err)
	}
	if restarted.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatal("empty replacement retained peer")
	}
}

// F21-01 (offline until revoked): past the configuration's exp, a partition keeps the last verified state. Each
// scope still ends at its own expiry, and an expired token is never installed (replay).
func TestNetworkAuthorityPartitionKeepsVerifiedStatePastRefreshHint(t *testing.T) {
	a, c, priv, _ := networkTestAuthority(t)
	// Unix timestamps truncate fractional seconds. Leave at least one full
	// second for signing and applying before testing the actual expiry.
	c.ExpiresAt = time.Now().Unix() + 2
	c.Peers[0].Scopes = append(c.Peers[0].Scopes, NetworkScope{ResourceKind: "machine_access", ResourceID: "grant_short", ResourceGeneration: 1, Capability: "terminal", Direction: "dial", Port: 443, ExpiresAt: c.ExpiresAt})
	if err := a.Apply(context.Background(), networkToken(t, priv, c)); err != nil {
		t.Fatal(err)
	}
	if a.OutOfSync() {
		t.Fatal("a fresh configuration reported out of sync")
	}
	time.Sleep(time.Until(time.Unix(c.ExpiresAt, 0)) + 50*time.Millisecond)
	if !a.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatal("partition past the refresh hint dropped a grant that has not expired")
	}
	if _, err := a.Peer("machine_test"); err != nil {
		t.Fatal("partition past the refresh hint dropped the peer:", err)
	}
	if a.Allows("machine_test", "grant_short", "terminal", "dial") {
		t.Fatal("partition extended a grant past its own expiry")
	}
	if !a.OutOfSync() {
		t.Fatal("configuration past its refresh hint not reported out of sync")
	}
	if !errors.Is(a.Apply(context.Background(), networkToken(t, priv, c)), ErrExpiredAuthority) {
		t.Fatal("expired replay accepted")
	}
}

// storageWaitBudget is how long the waits on the stalled-storage goroutine may take before the test calls it hung:
// a loaded CI runner missed one second (run 42947015214); a real stall never returns, so a longer budget still fails it.
const storageWaitBudget = 5 * time.Second

func TestNetworkAuthorityExpiryDoesNotWaitForStorage(t *testing.T) {
	a, c, signer, store := networkTestAuthority(t)
	c.ExpiresAt = time.Now().Unix() + 3 // Unix() floors: 2-3 s for Apply under load
	c.Peers[0].Scopes[0].ExpiresAt = c.ExpiresAt
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	store.onSet = func() { close(started); <-release }
	c.Generation++
	token := networkToken(t, signer, c)
	finished := make(chan error, 1)
	go func() { finished <- a.Apply(t.Context(), token) }()
	select {
	case <-started:
	case <-time.After(storageWaitBudget):
		t.Fatal("storage mutation not started")
	}
	time.Sleep(time.Until(time.Unix(c.ExpiresAt, 0)) + 20*time.Millisecond)
	checked := make(chan bool, 1)
	go func() { checked <- a.Allows("machine_test", "grant_test", "terminal", "dial") }()
	select {
	case allowed := <-checked:
		if allowed {
			t.Fatal("stalled storage extended authority")
		}
	case <-time.After(storageWaitBudget):
		t.Fatal("expiry blocked behind storage")
	}
	close(release)
	select {
	case err := <-finished:
		if !errors.Is(err, ErrExpiredAuthority) {
			t.Fatal("expired late installation was not rejected", err)
		}
	case <-time.After(storageWaitBudget):
		t.Fatal("storage completion did not release apply")
	}
}

func TestNetworkAllocatedUDPRotationRemovalAndAdmittedLifetime(t *testing.T) {
	t.Setenv("IN_TS_TEST", "true")
	dm := integration.RunDERPAndSTUN(t, func(string, ...any) {}, "127.0.0.1")
	cli, c, signer, _ := networkTestAuthority(t)
	machineKey := key.NewNode()
	machineBinding := networkTestBinding("machine", "machine_test", "fd7a:115c:a1e0::2", machineKey)
	c.Peers[0].Identity = machineBinding
	machine, err := NewAuthority(AuthorityOptions{Store: config.ProfileStore{Path: shorttemp.Dir(t), Secrets: &networkTestStore{values: map[string]string{}}}, Issuer: c.Issuer, Self: machineBinding, Keys: cli.options.Keys})
	if err != nil {
		t.Fatal(err)
	}
	defer machine.Close()
	if err := machine.state(func(s *config.PeerNetworkState) error {
		k := machineKey.Raw32()
		s.PendingKey = append([]byte(nil), k[:]...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m := c
	m.Self = machineBinding
	m.Peers = []NetworkPeer{{Identity: c.Self, Scopes: append([]NetworkScope(nil), c.Peers[0].Scopes...)}}
	m.Peers[0].Scopes[0].Direction = "accept"
	apply := func(a *Authority, c NetworkConfiguration) {
		t.Helper()
		if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
			t.Fatal(err)
		}
	}
	apply(cli, c)
	apply(machine, m)
	server, err := machine.Listen(dm.Regions[1])
	if err != nil {
		t.Fatal(err)
	}
	exchange := func() (*Packet, *Packet) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		client, err := cli.Client(server.Address(), machineBinding.EndpointID)
		if err != nil {
			t.Fatal(err)
		}
		out, err := client.Dial(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = out.Close() })
		if _, err := out.Write([]byte("authority")); err != nil {
			t.Fatal(err)
		}
		in, err := server.Accept(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = in.Close() })
		_ = in.SetDeadline(time.Now().Add(3 * time.Second))
		_ = out.SetDeadline(time.Now().Add(3 * time.Second))
		var buf [32]byte
		n, err := in.Read(buf[:])
		if err != nil || string(buf[:n]) != "authority" {
			t.Fatal("allocated payload not received", err)
		}
		if in.LocalAddr().String() != "[fd7a:115c:a1e0::2]:443" {
			t.Fatal("server used key-derived address")
		}
		if _, err := in.Write([]byte("verified")); err != nil {
			t.Fatal(err)
		}
		n, err = out.Read(buf[:])
		if err != nil || string(buf[:n]) != "verified" {
			t.Fatal("allocated reply not received", err)
		}
		return out, in
	}
	out, in := exchange()
	liveClient, err := cli.Client(server.Address(), machineBinding.EndpointID)
	if err != nil {
		t.Fatal(err)
	}
	if cli.RetireIdleClient(liveClient) {
		t.Fatal("failed extra dial retired an admitted UDP flow")
	}
	// Identical refresh must preserve active traffic.
	c.Generation++
	m.Generation++
	apply(cli, c)
	apply(machine, m)
	if _, err := out.Write([]byte("refresh")); err != nil {
		t.Fatal("refresh closed client", err)
	}
	var buf [32]byte
	if _, err := in.Read(buf[:]); err != nil {
		t.Fatal("refresh closed server flow", err)
	}
	// Released transport retains authority but reacquires usable engine leases.
	idleClient, err := cli.Client(server.Address(), machineBinding.EndpointID)
	if err != nil {
		t.Fatal(err)
	}
	_ = out.Close()
	_ = in.Close()
	if !cli.RetireIdleClient(idleClient) {
		t.Fatal("released UDP client could not retire its stale route")
	}
	out, in = exchange()
	if cli.RetireIdleClient(idleClient) {
		t.Fatal("late transport failure retired a replacement client")
	}
	_ = server.Close()
	server, err = machine.Listen(dm.Regions[1])
	if err != nil {
		t.Fatal(err)
	}
	// Native QUIC releases its failed packet before retiring the cached route.
	restartedClient, err := cli.Client(server.Address(), machineBinding.EndpointID)
	if err != nil {
		t.Fatal(err)
	}
	_ = out.Close()
	_ = in.Close()
	if !cli.RetireIdleClient(restartedClient) {
		t.Fatal("failed idle engine route was retained")
	}
	out, in = exchange()
	// Revoke both views. An already-held lease cannot keep exchanging payloads.
	cPeers, mPeers := c.Peers, m.Peers
	c.Generation++
	m.Generation++
	c.Peers = nil
	m.Peers = nil
	apply(cli, c)
	apply(machine, m)
	if _, err := in.Write([]byte("revoked")); err == nil {
		t.Fatal("revoked server lease stayed writable")
	}
	if _, err := out.Write([]byte("revoked")); err == nil {
		t.Fatal("revoked client lease stayed writable")
	}
	// Restore with a rotated key at the same allocated address.
	public, _, err := cli.PrepareKey(true)
	if err != nil {
		t.Fatal(err)
	}
	c.Generation++
	m.Generation++
	c.Peers = cPeers
	m.Peers = mPeers
	c.Self.KeyGeneration++
	c.Self.WireGuardPublicKey = public
	m.Peers[0].Identity = c.Self
	apply(machine, m)
	apply(cli, c)
	_, in = exchange()
	m.Generation++
	// Unix() floors, so +3 leaves 2-3 s for Apply to run under load before the snapshot expires.
	m.ExpiresAt = time.Now().Unix() + 3
	apply(machine, m)
	// The snapshot expires for new admission, while the admitted packet flow remains usable.
	time.Sleep(time.Until(time.Unix(m.ExpiresAt, 0)) + 20*time.Millisecond)
	if _, err := in.Write([]byte("admitted")); err != nil {
		t.Fatal("credential expiry closed admitted socket", err)
	}
	m.Generation++
	m.IssuedAt = time.Now().Unix()
	m.ExpiresAt = m.IssuedAt + 60
	m.Peers = nil
	apply(machine, m)
	if _, err := in.Write([]byte("revoked")); err == nil {
		t.Fatal("revocation retained admitted socket")
	}

}

func TestNetworkDescriptorUsesSignedPeerAndAdmittedRegion(t *testing.T) {
	authority, configuration, signer, _ := networkTestAuthority(t)
	defer authority.Close()
	if err := authority.Apply(t.Context(), networkToken(t, signer, configuration)); err != nil {
		t.Fatal(err)
	}
	authority.relay.mu.Lock()
	authority.relay.nodes = map[tailcfg.DERPRegionID]RegionalNode{
		regionalID("relay_descriptor"): {NodeID: "relay_descriptor", NodeGeneration: 1, ProcessEpoch: "epoch_descriptor", Region: "test", EndpointHost: "relay.example.test", EndpointQUICPort: 443},
	}
	authority.relay.mu.Unlock()
	descriptor, err := authority.Descriptor(configuration.Peers[0].Identity.EndpointID)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := mesh.ParseAddr(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	peerKey, _ := publicKey(configuration.Peers[0].Identity.WireGuardPublicKey)
	disco, _ := parseDiscoKey(configuration.Peers[0].Identity.DiscoPublicKey)
	if parsed.ServerPublic.NodePublic != peerKey || parsed.ServerDiscoPublic.DiscoPublic != disco || !parsed.PresharedKey.IsZero() || len(parsed.Region) != 1 || parsed.Region[0].Nodes[0].HostName != "relay.example.test" {
		t.Fatalf("descriptor did not preserve signed peer and admitted region: %+v", parsed)
	}
}

// This test consumes signatures produced by the real SQL-backed server test.
func TestNetworkProducedConfiguration(t *testing.T) {
	path := os.Getenv("PAPERBOAT_NETWORK_FIXTURE")
	if path == "" {
		t.Skip("requires SQL producer fixture")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Issuer            string         `json:"issuer"`
		KeyID             string         `json:"signing_key_id"`
		Public            string         `json:"signing_public_key"`
		CLI               NetworkBinding `json:"cli"`
		Machine           NetworkBinding `json:"machine"`
		CLIPrivate        string         `json:"cli_private_key"`
		MachinePrivate    string         `json:"machine_private_key"`
		CLIConfig         string         `json:"cli_configuration"`
		MachineConfig     string         `json:"machine_configuration"`
		Revoked           string         `json:"revoked_cli_configuration"`
		InitialCLIConfig  string         `json:"initial_cli_configuration"`
		InitialCLIPrivate string         `json:"initial_cli_private_key"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	clear(raw)
	pub, err := base64.RawURLEncoding.DecodeString(f.Public)
	if err != nil {
		t.Fatal(err)
	}
	create := func(self NetworkBinding, private, token string) *Authority {
		t.Helper()
		root := shorttemp.Dir(t)
		a, err := NewAuthority(AuthorityOptions{Store: config.ProfileStore{Path: root, Secrets: config.FileSecretStore{Dir: filepath.Join(root, "secrets")}}, Issuer: f.Issuer, Self: self, Keys: networkTestKeys{f.KeyID: ed25519.PublicKey(pub)}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Close() })
		k, err := base64.RawURLEncoding.DecodeString(private)
		if err != nil {
			t.Fatal(err)
		}
		defer clear(k)
		if err := a.state(func(s *config.PeerNetworkState) error { s.PendingKey = append([]byte(nil), k...); return nil }); err != nil {
			t.Fatal(err)
		}
		if err := a.Apply(context.Background(), token); err != nil {
			t.Fatal("actual server config rejected:", err)
		}
		return a
	}
	cli := create(f.CLI, f.InitialCLIPrivate, f.InitialCLIConfig)
	rotated, err := base64.RawURLEncoding.DecodeString(f.CLIPrivate)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(rotated)
	if err := cli.state(func(s *config.PeerNetworkState) error { s.PendingKey = append([]byte(nil), rotated...); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := cli.Apply(t.Context(), f.CLIConfig); err != nil {
		t.Fatal("actual rotated configuration rejected:", err)
	}
	_ = create(f.Machine, f.MachinePrivate, f.MachineConfig)
	if len(cli.current.Peers) == 0 {
		t.Fatal("producer supplied no granted peer")
	}
	if err := cli.Apply(context.Background(), f.Revoked); err != nil {
		t.Fatal("actual revocation rejected:", err)
	}
	if len(cli.current.Peers) != 0 {
		t.Fatal("actual revoked grant retained")
	}
}

func TestNetworkIssuedAtToleratesClockSkewWithoutExtendingExpiry(t *testing.T) {
	a, c, signer, _ := networkTestAuthority(t)
	token := networkToken(t, signer, c)
	limit := int64(peernetwork.MaxClockSkew / time.Second)
	for _, seconds := range []int64{1, 3, 60, 600, limit} { // 600: a machine whose clock is 10 minutes behind (X-27)
		if _, _, err := a.verify(t.Context(), token, time.Unix(c.IssuedAt-seconds, 0), false); err != nil {
			t.Fatalf("%ds clock skew: %v", seconds, err)
		}
	}
	if _, _, err := a.verify(t.Context(), token, time.Unix(c.IssuedAt-limit-1, 0), false); err == nil {
		t.Fatal("excessive clock skew accepted")
	}
	if _, _, err := a.verify(t.Context(), token, time.Unix(c.ExpiresAt, 0), false); err == nil {
		t.Fatal("expired authority accepted")
	}
}

func TestConfigCompareAdmissionIsExactAndCannotOpenTerminal(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	cfg.Peers[0].Scopes = []NetworkScope{{ResourceKind: "config_compare", ResourceID: "assignment_1", ResourceGeneration: 1, Capability: "config_compare", Direction: "dial", Port: 443, ExpiresAt: cfg.ExpiresAt}}
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	if !a.Allows("machine_test", "assignment_1", "config_compare", "dial") {
		t.Fatal("exact compare admission rejected")
	}
	if a.Allows("machine_test", "assignment_2", "config_compare", "dial") || a.Allows("machine_test", "assignment_1", "terminal", "dial") {
		t.Fatal("compare admission expanded authority")
	}
}

func TestNetworkRunRenewsShortSignedValidityAndRecoversAfterExpiry(t *testing.T) {
	a, c, signer, _ := networkTestAuthority(t)
	var failing atomic.Bool
	// A renewal and the switch to failing are one step, so the last expiry the test waits out is final.
	var renewalMu sync.Mutex
	var latest int64
	stalled := make(chan struct{}, 1)
	resume := make(chan struct{})
	renewed := make(chan int64, 32)
	client := networkAPIFunc{configuration: func(ctx context.Context, _ string) (string, error) {
		renewalMu.Lock()
		if failing.Load() {
			renewalMu.Unlock()
			select {
			case stalled <- struct{}{}:
			default:
			}
			select {
			case <-resume:
			case <-ctx.Done():
				return "", ctx.Err()
			}
			return "", &api.APIError{Status: 503, Code: "peer_network_unavailable"}
		}
		c.Generation++
		c.IssuedAt = time.Now().Unix()
		// Strictly later than the last one: an endpoint report can renew within the same wall-clock second.
		c.ExpiresAt = max(c.IssuedAt+3, latest+1)
		c.Peers[0].Scopes[0].ExpiresAt = c.ExpiresAt
		token := networkToken(t, signer, c)
		latest = c.ExpiresAt
		renewalMu.Unlock()
		renewed <- c.ExpiresAt
		return token, nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, client) }()
	defer func() { cancel(); <-done }()
	await := func() int64 {
		t.Helper()
		select {
		case expiry := <-renewed:
			return expiry
		case <-time.After(5 * time.Second):
			t.Fatal("short-lived authority was not renewed")
			return 0
		}
	}
	first := await()
	for !a.Allows("machine_test", "grant_test", "terminal", "dial") {
		time.Sleep(time.Millisecond)
	}
	descriptor, err := a.Descriptor("machine_test")
	if err != nil {
		t.Fatal(err)
	}
	attached, err := a.Client(descriptor, "machine_test")
	if err != nil {
		t.Fatal(err)
	}
	second := await()
	if time.Now().Unix() >= first || second <= first || !a.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatal("renewal did not preserve valid authority before expiry")
	}
	again, err := a.Client(descriptor, "machine_test")
	if err != nil || again != attached {
		t.Fatal("valid renewal replaced the attached native client", err)
	}
	renewalMu.Lock()
	failing.Store(true)
	last := latest
	renewalMu.Unlock()
	deadline := time.NewTimer(time.Until(time.Unix(last, 0)) + 500*time.Millisecond)
	defer deadline.Stop()
	<-deadline.C
	if a.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatal("failed renewal extended a grant past its own expiry")
	}
	if _, err := a.Descriptor("machine_test"); !errors.Is(err, ErrAdmission) {
		t.Fatalf("expired grant lost its typed admission cause: %T", err)
	}
	select {
	case <-stalled:
	default:
		t.Fatal("refresh did not stall across expiry")
	}
	failing.Store(false)
	close(resume)
	await()
	limit := time.Now().Add(time.Second)
	for !a.Allows("machine_test", "grant_test", "terminal", "dial") && time.Now().Before(limit) {
		time.Sleep(10 * time.Millisecond)
	}
	if !a.Allows("machine_test", "grant_test", "terminal", "dial") {
		t.Fatal("fresh signed authority did not recover")
	}
}

func TestNetworkScopeExpiryRejectsNewWorkAndPreservesAdmittedClient(t *testing.T) {
	a, c, signer, _ := networkTestAuthority(t)
	short := time.Now().Unix() + 2
	c.Peers[0].Scopes[0].ExpiresAt = short
	live := c.Peers[0].Scopes[0]
	live.ResourceID = "live_files"
	live.Capability = "file_transfer"
	live.ExpiresAt = c.ExpiresAt
	c.Peers[0].Scopes = append(c.Peers[0].Scopes, live)
	only := networkTestBinding("machine", "machine_expiring", "fd7a:115c:a1e0::3", key.NewNode())
	c.Peers = append(c.Peers, NetworkPeer{Identity: only, Scopes: []NetworkScope{c.Peers[0].Scopes[0]}})
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	descriptor, err := a.Descriptor("machine_test")
	if err != nil {
		t.Fatal(err)
	}
	attached, err := a.Client(descriptor, "machine_test")
	if err != nil {
		t.Fatal(err)
	}
	onlyDescriptor, err := a.Descriptor("machine_expiring")
	if err != nil {
		t.Fatal(err)
	}
	expiredClient, err := a.Client(onlyDescriptor, "machine_expiring")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(time.Unix(short, 0)))
	withdrawalDeadline := time.Now().Add(time.Second)
	for {
		if _, err := a.Peer("machine_expiring"); errors.Is(err, ErrAdmission) {
			break
		}
		if time.Now().After(withdrawalDeadline) {
			t.Fatal("expired-only peer was not withdrawn")
		}
		time.Sleep(time.Millisecond)
	}
	if a.Allows("machine_test", "grant_test", "terminal", "dial") || !a.Allows("machine_test", "live_files", "file_transfer", "dial") {
		t.Fatal("resource expiry widened or discarded unrelated authority")
	}
	again, err := a.Client(descriptor, "machine_test")
	if err != nil || again != attached {
		t.Fatal("expired unrelated scope replaced live native client", err)
	}
	if _, err := a.Descriptor("machine_expiring"); !errors.Is(err, ErrAdmission) {
		t.Fatal("expired-only peer retained admission", err)
	}
	probeCtx, cancelProbe := context.WithTimeout(t.Context(), time.Second)
	defer cancelProbe()
	if _, err := expiredClient.Dial(probeCtx); !errors.Is(err, net.ErrClosed) {
		t.Fatal("expired-only native client remained usable", err)
	}
	c.Generation++
	c.Peers = c.Peers[:1]
	c.Peers[0].Scopes[1].ExpiresAt = live.ExpiresAt - 1
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	again, err = a.Client(descriptor, "machine_test")
	if err != nil || again != attached {
		t.Fatal("credential lifetime change replaced admitted client", err)
	}
	c.Generation++
	c.Peers = nil
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	if _, err := attached.Dial(probeCtx); !errors.Is(err, net.ErrClosed) {
		t.Fatal("revoked client admitted work", err)
	}

}

func TestNetworkReceiptPrunesExpiredScopesAfterSignedValidation(t *testing.T) {
	for _, invalid := range []string{"", "expired_invalid_shape", "expired_scope_overflow"} {
		t.Run(invalid, func(t *testing.T) {
			a, c, signer, _ := networkTestAuthority(t)
			now := time.Now().Unix()
			c.IssuedAt = now - 5
			c.ExpiresAt = c.IssuedAt + 300
			old := c.Peers[0].Scopes[0]
			old.ExpiresAt = now - 1
			live := old
			live.ResourceID = "live_files"
			live.Capability = "file_transfer"
			live.ExpiresAt = c.ExpiresAt
			c.Peers[0].Scopes = []NetworkScope{old, live}
			only := networkTestBinding("machine", "machine_expired", "fd7a:115c:a1e0::3", key.NewNode())
			c.Peers = append(c.Peers, NetworkPeer{Identity: only, Scopes: []NetworkScope{old}})
			if invalid == "expired_invalid_shape" {
				c.Peers[1].Scopes[0].Port = 22
			}
			if invalid == "expired_scope_overflow" {
				for i := 0; i <= peernetwork.MaxScopes; i++ {
					scope := old
					scope.ResourceID = fmt.Sprintf("old_%d", i)
					c.Peers[1].Scopes = append(c.Peers[1].Scopes, scope)
				}
			}
			token := networkToken(t, signer, c)
			err := a.Apply(t.Context(), token)
			if invalid != "" {
				if !errors.Is(err, ErrAuthority) {
					t.Fatal("expired malformed/bounded scopes bypassed validation", err)
				}
				return
			}
			if err != nil {
				t.Fatal("valid delayed configuration rejected", err)
			}
			if a.Allows("machine_test", "grant_test", "terminal", "dial") || !a.Allows("machine_test", "live_files", "file_transfer", "dial") {
				t.Fatal("delayed scope projection lost resource fences")
			}
			if _, err := a.Peer("machine_expired"); !errors.Is(err, ErrAdmission) {
				t.Fatal("expired-only peer retained admission", err)
			}
			descriptor, err := a.Descriptor("machine_test")
			if err != nil {
				t.Fatal(err)
			}
			attached, err := a.Client(descriptor, "machine_test")
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Apply(t.Context(), token); err != nil {
				t.Fatal("identical signed retry changed generation fence", err)
			}
			again, err := a.Client(descriptor, "machine_test")
			if err != nil || again != attached {
				t.Fatal("valid delayed retry replaced live native client", err)
			}
		})
	}
}

// The server sends every computer of the account (9ef2e3be); the shared test account has 69. This
// client refused any configuration over 64 peers or 128 scopes with a bare ErrAuthority, and any over
// 128 KiB (about 100 peers), so fresh carriers on that account exited 1 at start (2026-10-22).
func TestNetworkAuthorityAcceptsAConfigurationForALargeAccount(t *testing.T) {
	a, c, signer, _ := networkTestAuthority(t)
	template := c.Peers[0]
	c.Peers = nil
	for index := range 150 {
		peer := template
		peer.Identity = networkTestBinding("machine", fmt.Sprintf("machine_%03d", index), fmt.Sprintf("fd7a:115c:a1e0::%x", index+16), key.NewNode())
		terminal := template.Scopes[0]
		exec := terminal
		exec.Capability = "exec"
		peer.Scopes = []NetworkScope{terminal, exec}
		c.Peers = append(c.Peers, peer)
	}
	token := networkToken(t, signer, c)
	if len(token) <= 128<<10 {
		t.Fatalf("fixture token is %d bytes; it must exceed the old 128 KiB bound", len(token))
	}
	if err := a.Apply(t.Context(), token); err != nil {
		t.Fatalf("configuration with %d peers, %d scopes, %d bytes: %v", len(c.Peers), 2*len(c.Peers), len(token), err)
	}
	if !a.Allows("machine_149", "grant_test", "exec", "dial") {
		t.Fatal("the last peer of a large configuration is not admitted")
	}
}

// P1 (F21-18): while any scope was admitted, every engine fetched its signed configuration every second,
// about 10,000 requests a second for 10,000 machines in sessions. Renewal now follows the schedule and
// the server's announcements only.
func TestAdmittedScopeDoesNotPollTheConfigurationEverySecond(t *testing.T) {
	a, c, signer, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	release, err := a.TrackAdmittedScope("machine_test", "grant_test", "terminal", "dial")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var fetches atomic.Int32
	client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
		fetches.Add(1)
		c.Generation++
		return networkToken(t, signer, c), nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, client) }()
	time.Sleep(3500 * time.Millisecond)
	cancel()
	<-done
	if got := fetches.Load(); got > 1 {
		t.Fatalf("%d configuration fetches in 3.5 s with an admitted scope; want the initial one only", got)
	}
}

// A refresh requested while another refresh is applying its configuration must still run: the applied
// configuration's wake re-armed the regular cadence over it, so an announced withdrawal waited for the
// next renewal (seen as a flaky TestLiveNativeScopeObservesAnnouncedWithdrawalWithinASecond).
func TestRequestDuringARefreshIsNotLostToTheAppliedConfigurationWake(t *testing.T) {
	for round := range 10 {
		a, c, signer, _ := networkTestAuthority(t)
		fetched := make(chan struct{}, 4)
		client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
			c.Generation++
			if len(fetched) == 0 {
				a.RequestRefresh() // pending before this refresh applies its configuration
			}
			fetched <- struct{}{}
			return networkToken(t, signer, c), nil
		}}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- a.Run(ctx, client) }()
		<-fetched
		select {
		case <-fetched:
		// The window spans applying the first configuration, the on-demand spacing and the second fetch, which passed
		// 2.5 s under -race on a loaded Windows runner. A lost request waits for the next renewal, minutes away.
		case <-time.After(20 * time.Second):
			t.Fatalf("round %d: the requested refresh never ran", round)
		}
		cancel()
		<-done
	}
}

// N5: a peer entry may carry the peer's own candidate addresses so the engine can reach it with no relay. The
// client accepts the field before the server sends it; anything but a few canonical ip:port addresses refuses
// the configuration, as any other malformed signed field does.
func TestPeerEntriesMayCarryCandidateEndpoints(t *testing.T) {
	for name, c := range map[string]struct {
		endpoints []string
		ok        bool
	}{
		"absent":         {nil, true},
		"lan and public": {[]string{"192.168.1.20:41641", "203.0.113.7:41641", "[2001:db8::7]:41641"}, true},
		"too many":       {[]string{"10.0.0.1:1", "10.0.0.1:2", "10.0.0.1:3", "10.0.0.1:4", "10.0.0.1:5", "10.0.0.1:6", "10.0.0.1:7", "10.0.0.1:8", "10.0.0.1:9"}, false},
		"duplicate":      {[]string{"10.0.0.1:41641", "10.0.0.1:41641"}, false},
		"no port":        {[]string{"10.0.0.1:0"}, false},
		"not canonical":  {[]string{"010.0.0.1:41641"}, false},
		"zone":           {[]string{"[fe80::1%eth0]:41641"}, false},
		"hostname":       {[]string{"relay.example.test:41641"}, false},
		"unspecified":    {[]string{"0.0.0.0:41641"}, false},
		"multicast":      {[]string{"224.0.0.251:5353"}, false},
		"loopback":       {[]string{"127.0.0.1:41641"}, false},
		"ipv4-mapped":    {[]string{"[::ffff:192.168.1.20]:41641"}, false},
	} {
		a, cfg, signer, _ := networkTestAuthority(t)
		cfg.Peers[0].Endpoints = c.endpoints
		err := a.Apply(t.Context(), networkToken(t, signer, cfg))
		if (err == nil) != c.ok {
			t.Errorf("%s: apply error %v, want accepted=%v", name, err, c.ok)
		}
	}
}

// A signed peer with a low-order disco key is left out; the configuration and its other peers stay in use, and a
// running engine takes the remaining contacts.
func TestSignedPeerWithALowOrderDiscoKeyIsIgnoredAlone(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	bad := cfg.Peers[0]
	bad.Identity = networkTestBinding("machine", "machine_bad", "fd7a:115c:a1e0::3", key.NewNode())
	bad.Identity.DiscoPublicKey = base64.RawURLEncoding.EncodeToString(append([]byte{1}, make([]byte, 31)...))
	bad.Scopes = slices.Clone(bad.Scopes)
	bad.Scopes[0].ResourceID = "grant_bad"
	cfg.Peers = append(cfg.Peers, bad)
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	contacts := a.peerContactsLocked()
	peers, _ := a.peersLocked()
	a.mu.Unlock()
	good, _ := publicKey(cfg.Peers[0].Identity.WireGuardPublicKey)
	if _, ok := contacts[good]; !ok || len(contacts) != 1 {
		t.Fatalf("contacts %+v, want only the good peer", contacts)
	}
	engine := &mesh.Server{Key: key.NewNode(), LocalAddr: netip.MustParseAddr("fd7a:115c:a1e0::9"), AllowedPeers: peers, ServedUDPPorts: []filter.PortRange{}}
	if err := engine.Start(); err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if err := engine.SetPeerContacts(contacts); err != nil {
		t.Fatal(err)
	}
	if err := engine.EnsureRelayPeer(good, contacts[good].Disco); err != nil {
		t.Fatalf("the good peer is refused: %v", err)
	}
}

// The signed endpoints reach the engine as the peer's direct contact, keyed by its WireGuard key with its
// disco key; withdrawing endpoints preserves that signed identity for inbound admission.
func TestSignedEndpointsBecomeDirectContacts(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	cfg.Peers[0].Endpoints = []string{"192.168.1.20:41641"}
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	contacts := a.peerContactsLocked()
	a.mu.Unlock()
	peer, _ := publicKey(cfg.Peers[0].Identity.WireGuardPublicKey)
	contact, ok := contacts[peer]
	if !ok || len(contacts) != 1 || contact.Disco.IsZero() || len(contact.Endpoints) != 1 || contact.Endpoints[0].String() != "192.168.1.20:41641" {
		t.Fatalf("contacts %+v", contacts)
	}
	if !a.PeerHasEndpoints(cfg.Peers[0].Identity.EndpointID) || a.PeerHasEndpoints("machine_unknown") {
		t.Fatal("PeerHasEndpoints does not follow the signed configuration")
	}
	cfg.Generation++
	cfg.Peers[0].Endpoints = nil
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	if a.PeerHasEndpoints(cfg.Peers[0].Identity.EndpointID) {
		t.Fatal("a peer whose endpoints were withdrawn still counts as directly reachable")
	}
	a.mu.Lock()
	contacts = a.peerContactsLocked()
	a.mu.Unlock()
	if contact, ok := contacts[peer]; !ok || contact.Disco.IsZero() || len(contact.Endpoints) != 0 {
		t.Fatal("withdrawing endpoints also withdrew the signed inbound peer")
	}
}

// A native operation of any scope kind the configuration may carry can be tracked as admitted; the kinds come from
// the shared list (shared/peernetwork), not a copy.
func TestEveryAcceptedScopeKindCanBeTrackedAsAdmitted(t *testing.T) {
	a, c, signer, _ := networkTestAuthority(t)
	base := c.Peers[0].Scopes[0]
	kinds := map[string]string{"inspector": "inspector", "config_compare": "config_compare", "recording": "recording"}
	for kind, capability := range kinds {
		s := base
		s.ResourceKind, s.ResourceID, s.Capability = kind, kind+"_1", capability
		c.Peers[0].Scopes = append(c.Peers[0].Scopes, s)
	}
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	for kind, capability := range kinds {
		release, err := a.TrackAdmittedScope(c.Peers[0].Identity.EndpointID, kind+"_1", capability, base.Direction)
		if err != nil {
			t.Fatalf("%s scope not trackable: %v", kind, err)
		}
		release()
	}
}

// X-27: a refused configuration names the tripped check (never a bare "authority is invalid"), and a Self that
// differs from the pinned identity is its own error naming the fields.
func TestNetworkAuthorityRefusalNamesTheTrippedCheck(t *testing.T) {
	a, c, signer, _ := networkTestAuthority(t)
	token := networkToken(t, signer, c)
	_, _, err := a.verify(t.Context(), token, time.Unix(c.IssuedAt-3600, 0), false)
	if !errors.Is(err, ErrAuthority) || !strings.Contains(err.Error(), "configuration lifetime") || !strings.Contains(err.Error(), "iat") {
		t.Fatalf("clock refusal does not name the lifetime check: %v", err)
	}
	parts := strings.Split(token, ".")
	if _, _, err := a.verify(t.Context(), parts[0]+"."+parts[1]+"."+parts[0], time.Now(), false); !errors.Is(err, ErrAuthority) || !strings.Contains(err.Error(), "signature does not verify with key") {
		t.Fatalf("bad signature: %v", err)
	}
	other := c
	other.Self.QUICCertificateFingerprint = hex.EncodeToString(make([]byte, 32))
	other.Self.EndpointGeneration += 5
	_, _, err = a.verify(t.Context(), networkToken(t, signer, other), time.Now(), false)
	if !errors.Is(err, ErrAuthority) || !errors.Is(err, ErrSelfMismatch) || !strings.Contains(err.Error(), "quic_certificate_fingerprint") || !strings.Contains(err.Error(), "endpoint_generation") {
		t.Fatalf("self mismatch does not name the fields: %v", err)
	}
}

// X-27: a server holding another identity for this machine than the pinned one (a renewed certificate) is
// registered over once, not refused on every refresh forever; the outcome reaches OnAuthority either way.
func TestNetworkRefreshRegistersAgainOnASelfMismatchAndReportsTheRefusal(t *testing.T) {
	a, c, signer, _ := networkTestAuthority(t)
	var outcomes []error
	a.options.OnAuthority = func(err error) { outcomes = append(outcomes, err) }
	stale := c
	stale.Self.QUICCertificateFingerprint = hex.EncodeToString(make([]byte, 32))
	registered := 0
	client := networkAPIFunc{
		register: func(_ context.Context, r api.PeerNetworkRegistration) (api.PeerNetworkRegistrationResult, error) {
			registered++
			if r.QUICCertificateFingerprint != a.options.Self.QUICCertificateFingerprint {
				t.Error("registration did not carry the pinned certificate fingerprint")
			}
			return api.PeerNetworkRegistrationResult{KeyGeneration: c.Self.KeyGeneration, VirtualAddress: c.Self.VirtualAddress}, nil
		},
		configuration: func(context.Context, string) (string, error) { return networkToken(t, signer, stale), nil },
	}
	for range 2 {
		if err := a.Refresh(t.Context(), client); !errors.Is(err, ErrSelfMismatch) {
			t.Fatalf("refresh: %v", err)
		}
	}
	if registered != 1 {
		t.Fatalf("registered %d times; once per %v is the bound", registered, reregisterAfter)
	}
	if len(outcomes) != 2 || outcomes[0] == nil || !strings.Contains(outcomes[0].Error(), "quic_certificate_fingerprint") {
		t.Fatalf("refusals not reported with the tripped field: %v", outcomes)
	}
	client.configuration = func(context.Context, string) (string, error) { c.Generation++; return networkToken(t, signer, c), nil }
	if err := a.Refresh(t.Context(), client); err != nil || outcomes[len(outcomes)-1] != nil {
		t.Fatalf("accepted configuration: %v %v", err, outcomes)
	}
}

// F21-164: one machine's pb commands share one daemon endpoint, so its admitted inventory holds every terminal and
// viewer at once: 100 terminals and a shared terminal with 50 viewers fit; the bound still refuses one more.
func TestAdmittedInventoryHoldsHundredTerminalsAndFiftyViewers(t *testing.T) {
	a, c, signer, _ := networkTestAuthority(t)
	base := c.Peers[0].Scopes[0]
	for i := 0; i <= api.MaxAdmittedNetworkScopes; i++ {
		s := base
		s.ResourceID = fmt.Sprintf("grant_scale_%03d", i)
		c.Peers[0].Scopes = append(c.Peers[0].Scopes, s)
	}
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	peer := c.Peers[0].Identity.EndpointID
	var releases []func()
	defer func() {
		for _, release := range releases {
			release()
		}
	}()
	for i := 0; i < api.MaxAdmittedNetworkScopes; i++ {
		release, err := a.TrackAdmittedScope(peer, fmt.Sprintf("grant_scale_%03d", i), base.Capability, base.Direction)
		if err != nil {
			t.Fatalf("admitted scope %d of %d refused: %v", i+1, api.MaxAdmittedNetworkScopes, err)
		}
		releases = append(releases, release)
	}
	if api.MaxAdmittedNetworkScopes < 151 {
		t.Fatalf("the inventory holds %d scopes, fewer than 100 terminals + 1 owner + 50 viewers", api.MaxAdmittedNetworkScopes)
	}
	if _, err := a.TrackAdmittedScope(peer, fmt.Sprintf("grant_scale_%03d", api.MaxAdmittedNetworkScopes), base.Capability, base.Direction); !errors.Is(err, ErrAdmission) {
		t.Fatalf("a scope past the bound was admitted: %v", err)
	}
}

// A machine that never connected to a relay (it only published private addresses) reports no home relay; a dial to it
// can say so. Without a relay on this engine nobody has one, and that says nothing about any machine.
func TestPeersWithoutRelayFollowTheSignedHomeRelay(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	id := cfg.Peers[0].Identity.EndpointID
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	if got := a.PeersWithoutRelay(); got != nil {
		t.Fatalf("an engine with no relay named %v", got)
	}
	a.mu.Lock()
	a.clientRelay = true
	a.mu.Unlock()
	if got := a.PeersWithoutRelay(); !got[id] {
		t.Fatalf("a peer with no home relay is missing from %v", got)
	}
	cfg.Generation++
	cfg.Peers[0].HomeRelay = "node_relay_b"
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	if got := a.PeersWithoutRelay(); got[id] {
		t.Fatalf("a peer homed on a relay is listed in %v", got)
	}
}

// hop-89: a peer's signed home relay reaches the engine as its contact's home region, so a peer that restarted on
// the other relay is sent its handshake there; an oversized value refuses the configuration like any malformed field.
func TestSignedHomeRelayBecomesTheContactsHome(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	cfg.Peers[0].HomeRelay = "node_relay_b"
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	contacts := a.peerContactsLocked()
	a.mu.Unlock()
	peer, _ := publicKey(cfg.Peers[0].Identity.WireGuardPublicKey)
	if got := contacts[peer].Home; got != regionalID("node_relay_b") {
		t.Fatalf("contact home %d, want %d", got, regionalID("node_relay_b"))
	}
	b, cfg, signer, _ := networkTestAuthority(t)
	cfg.Peers[0].HomeRelay = strings.Repeat("n", 129)
	if err := b.Apply(t.Context(), networkToken(t, signer, cfg)); err == nil {
		t.Fatal("an oversized home relay was accepted")
	}
}
