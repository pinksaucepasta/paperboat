package tunnel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
)

// N2: the daemon registered its peer identity on its first native operation, so every existing machine
// had to learn a new peer while the user's first command waited (the first ping from a just-paired
// machine lost its whole 10 s sample). The daemon now registers when it starts, and every later start (the engine's
// first use, a restart) resumes that registration from the configuration it verified while that is within its signed
// lifetime (RegisterOrRestore): the server sees one identity and the first command waits for no control-plane round
// trip. An expired configuration asks Paperboat first, so a peer revoked while the daemon was down is refused at once.
// P-15 (finding 1): registering first held every first command after a restart for up to 2 s (15 s with no cached
// configuration) while Paperboat was slow; Tailscale dials from its cached netmap and syncs control in the background.
func TestRegistrationAtStartIsTheIdentityTheEngineLaterRegisters(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	issuer := "https://api.example.test"
	accountID, cliID, machineID := "account_register", "cli_register", "machine_register"
	store := connectedStore(t)
	identity, _, _ := connectedEndpointAuthority(t, store, issuer, accountID, cliID, machineID)
	signerPublic, signerPrivate, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now().Unix()
	machine := tailnet.NetworkBinding{AccountID: accountID, EndpointID: machineID, Role: "machine", MachineID: machineID, EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: identity.MachineCertificate.Fingerprint(), QUICPublicKey: base64.RawURLEncoding.EncodeToString(identity.MachineCertificate.Claims.QUICPublicKey), VirtualAddress: "fd7a:115c:a1e0::92"}
	machineAuthority, err := tailnet.NewAuthority(tailnet.AuthorityOptions{Store: connectedStore(t), Issuer: issuer, Self: machine, Keys: connectedNetworkKeys{signerPublic}})
	if err != nil {
		t.Fatal(err)
	}
	defer machineAuthority.Close()
	if machine.WireGuardPublicKey, machine.KeyGeneration, err = machineAuthority.PrepareKey(false); err != nil {
		t.Fatal(err)
	}
	machine.KeyGeneration++
	machine.DiscoPublicKey, _ = machineAuthority.DiscoveryPublicKey()
	var mu sync.Mutex
	var registrations []api.PeerNetworkRegistration
	var self tailnet.NetworkBinding             // the registered identity the server signs configurations for
	var down, slow, revoked, denied, short bool // short: configurations expire a second after they are served
	networkAPI := connectedNetworkAPI{register: func(request api.PeerNetworkRegistration) (api.PeerNetworkRegistrationResult, error) {
		mu.Lock()
		defer mu.Unlock()
		if down {
			return api.PeerNetworkRegistrationResult{}, errors.New("dial tcp: i/o timeout")
		}
		// Like the server: a new key advances the key generation, the registered key keeps it.
		generation := request.ExpectedKeyGeneration + 1
		if len(registrations) > 0 && registrations[len(registrations)-1].WireGuardPublicKey == request.WireGuardPublicKey {
			generation = request.ExpectedKeyGeneration
		}
		registrations = append(registrations, request)
		self = tailnet.NetworkBinding{AccountID: accountID, EndpointID: cliID, Role: "cli", EndpointGeneration: 1, KeyGeneration: generation, WireGuardPublicKey: request.WireGuardPublicKey, DiscoPublicKey: request.DiscoPublicKey, QUICCertificateFingerprint: request.QUICCertificateFingerprint, QUICPublicKey: base64.RawURLEncoding.EncodeToString(identity.LocalCertificate.Claims.QUICPublicKey), VirtualAddress: "fd7a:115c:a1e0::91"}
		return api.PeerNetworkRegistrationResult{KeyGeneration: self.KeyGeneration, VirtualAddress: self.VirtualAddress}, nil
	}, config: func() (api.PeerNetworkConfigurationResult, error) {
		mu.Lock()
		isSlow := slow
		mu.Unlock()
		if isSlow { // a control plane that answers only after the restart's old 2 s grace
			time.Sleep(3 * time.Second)
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case down:
			return api.PeerNetworkConfigurationResult{}, errors.New("dial tcp: i/o timeout")
		case denied:
			return api.PeerNetworkConfigurationResult{}, &api.APIError{Status: 403, Code: "endpoint_revoked"}
		}
		cfg := connectedConfiguration(now, issuer, self, machine, "dial")
		if short {
			cfg.ExpiresAt = time.Now().Unix() + 1
		}
		if revoked {
			cfg.Generation, cfg.Peers = 2, nil
		}
		return api.PeerNetworkConfigurationResult{Configuration: connectedSignedJWT(t, signerPrivate, "paperboat-network-config+jwt", cfg)}, nil
	}}
	jwks := &http.Client{Transport: connectedRoundTripper(func(request *http.Request) (*http.Response, error) {
		mu.Lock()
		unreachable := down
		mu.Unlock()
		if unreachable {
			return nil, errors.New("dial tcp: i/o timeout")
		}
		if request.URL.Path != "/.well-known/jwks.json" {
			return nil, errors.New("unexpected HTTP request")
		}
		body := fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","use":"sig","alg":"EdDSA","kid":"connected_key","x":"%s"}]}`, base64.RawURLEncoding.EncodeToString(signerPublic))
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})}
	relayTrust := &tls.Config{MinVersion: tls.VersionTLS13}
	restart := func() *tailnet.Authority {
		t.Helper()
		authority, _, _, err := newCLINativeAuthority(ctx, issuer, store, networkAPI, jwks, relayTrust, accountID, cliID, identity, "", nil)
		if err != nil {
			t.Fatal("start:", err)
		}
		t.Cleanup(func() { _ = authority.Close() })
		return authority
	}
	setState := func(isDown, isSlow, isRevoked, isDenied bool) {
		mu.Lock()
		down, slow, revoked, denied = isDown, isSlow, isRevoked, isDenied
		mu.Unlock()
	}
	// At daemon start nothing is cached, so it registers; the first native operation resumes that registration.
	_ = restart().Close()
	if _, err := restart().Peer(machineID); err != nil {
		t.Fatal("the first native operation lost the daemon's registration:", err)
	}
	mu.Lock()
	if len(registrations) != 1 {
		t.Fatalf("%d registrations, want the daemon's one", len(registrations))
	}
	mu.Unlock()

	// Paperboat slow: the start resumes the verified configuration without waiting for it.
	setState(false, true, false, false)
	started := time.Now()
	if _, err := restart().Peer(machineID); err != nil || time.Since(started) > time.Second {
		t.Fatalf("restart with Paperboat slow: peer err %v after %v, want the cached peer at once", err, time.Since(started))
	}
	// A daemon restarted while Paperboat is unreachable (signing keys unreachable too) starts from the configuration
	// it last verified, like a machine waking from sleep.
	setState(true, false, false, false)
	if _, err := restart().Peer(machineID); err != nil {
		t.Fatal("restart with Paperboat unreachable lost the peer:", err)
	}
	// Revoked while up: the background refresh (Run's first renewal, at once) replaces the configuration, and a later
	// offline restart must not bring the peer back.
	setState(false, false, true, false)
	revokedAt := restart()
	if err := revokedAt.Refresh(ctx, networkAPI); err != nil {
		t.Fatal(err)
	}
	if _, err := revokedAt.Peer(machineID); !errors.Is(err, tailnet.ErrAdmission) {
		t.Fatalf("revoked peer after the refresh = %v, want refused", err)
	}
	setState(true, false, true, false)
	if _, err := restart().Peer(machineID); !errors.Is(err, tailnet.ErrAdmission) {
		t.Fatalf("revoked peer after an offline restart = %v, want refused", err)
	}
	// Revoked while the daemon was down, with the cached configuration past its lifetime and Paperboat reachable: the
	// restart asks Paperboat first, so the peer is refused at once, not after the background renewal.
	setState(false, false, false, false)
	mu.Lock()
	short = true
	mu.Unlock()
	if err := restart().Refresh(ctx, networkAPI); err != nil { // peer granted again, cached with a 1 s lifetime
		t.Fatal(err)
	}
	mu.Lock()
	short = false
	mu.Unlock()
	time.Sleep(2 * time.Second)
	setState(false, false, true, false)
	if _, err := restart().Peer(machineID); !errors.Is(err, tailnet.ErrAdmission) {
		t.Fatalf("peer revoked while the daemon was down, expired cache = %v, want refused at once", err)
	}
	// This endpoint refused (403): the refresh drops the restored authority and its cache, so nothing can be dialed
	// and no later restart restores it.
	setState(false, false, false, false)
	if err := restart().Refresh(ctx, networkAPI); err != nil { // peer granted again
		t.Fatal(err)
	}
	setState(false, false, false, true)
	refused := restart()
	if err := refused.Refresh(ctx, networkAPI); err == nil {
		t.Fatal("a refused endpoint's refresh succeeded")
	}
	if _, err := refused.Peer(machineID); err == nil {
		t.Fatal("a refused endpoint kept its restored peer")
	}
	setState(true, false, false, false)
	if authority, _, _, err := newCLINativeAuthority(ctx, issuer, store, networkAPI, jwks, relayTrust, accountID, cliID, identity, "", nil); err == nil {
		_, peerErr := authority.Peer(machineID)
		_ = authority.Close()
		if peerErr == nil {
			t.Fatal("a restart after the refusal restored the refused authority")
		}
	}
}
