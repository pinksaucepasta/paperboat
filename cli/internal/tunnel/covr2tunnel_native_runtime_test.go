package tunnel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/clientauthority"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
)

// WakePeer dedups per machine and always clears its in-flight entry; a nil tunnel, no runtime or a dead
// runtime start nothing. The successful-dial leg is covered by the native-connected integration tests.
func TestCovR2TunnelWakePeerDedupsAndClearsWaking(t *testing.T) {
	// One P makes the dead-runtime check deterministic: the spawned goroutine cannot run (and delete its
	// entry) before the synchronous check that follows WakePeer.
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)

	var covNilTunnel *PeerTerminalTunnel
	covNilTunnel.WakePeer("machine_covr2") // mutation: drop the nil guard at native_runtime.go:640 and this panics
	(&PeerTerminalTunnel{}).WakePeer("machine_covr2")

	covDeadDone := make(chan struct{})
	close(covDeadDone)
	covDead := &cliNativeRuntime{done: covDeadDone, authority: &tailnet.Authority{}}
	(&PeerTerminalTunnel{nativeRuntime: covDead}).WakePeer("machine_covr2")
	if _, covPresent := covDead.waking.Load("machine_covr2"); covPresent {
		t.Fatal("WakePeer on a dead runtime started a wake") // mutation: drop !runtime.alive() at native_runtime.go:646
	}
	for range 100 {
		runtime.Gosched()
		if _, covPresent := covDead.waking.Load("machine_covr2"); covPresent {
			t.Fatal("WakePeer on a dead runtime started a wake")
		}
	}

	covWaitAbsent := func(covRuntime *cliNativeRuntime) {
		t.Helper()
		covDeadline := time.Now().Add(2 * time.Second)
		for {
			if _, covPresent := covRuntime.waking.Load("machine_covr2"); !covPresent {
				return
			}
			if time.Now().After(covDeadline) {
				t.Fatal("WakePeer in-flight entry was never deleted after its dial failed") // mutation: drop the defer Delete at native_runtime.go:653
			}
			time.Sleep(time.Millisecond)
		}
	}

	// A wake already in flight for the machine is left alone: no second dial, entry untouched.
	covLive := &cliNativeRuntime{done: make(chan struct{}), authority: &tailnet.Authority{}}
	covLive.waking.Store("machine_covr2", struct{}{})
	(&PeerTerminalTunnel{nativeRuntime: covLive}).WakePeer("machine_covr2")
	for range 100 {
		runtime.Gosched()
		if _, covPresent := covLive.waking.Load("machine_covr2"); !covPresent {
			t.Fatal("WakePeer replaced an in-flight wake instead of deduping") // mutation: drop the running check at native_runtime.go:649-651
		}
	}

	// A live runtime records the wake synchronously, then the goroutine clears it when its dial fails
	// (nil owner, native_runtime.go:914); a later wake starts again.
	covRunning := &cliNativeRuntime{done: make(chan struct{}), authority: &tailnet.Authority{}}
	covTunnel := &PeerTerminalTunnel{nativeRuntime: covRunning}
	covTunnel.WakePeer("machine_covr2")
	if _, covPresent := covRunning.waking.Load("machine_covr2"); !covPresent {
		t.Fatal("WakePeer did not record the in-flight wake") // mutation: drop the LoadOrStore at native_runtime.go:649
	}
	covWaitAbsent(covRunning)
	covTunnel.WakePeer("machine_covr2")
	if _, covPresent := covRunning.waking.Load("machine_covr2"); !covPresent {
		t.Fatal("WakePeer after the previous wake finished did not start a new wake")
	}
	covWaitAbsent(covRunning)
}

// RegisterNetwork refuses an invalid call before touching config, propagates credential and profile
// failures without any server request, and registers exactly once on success (a second call resumes the
// verified registration without asking Paperboat again).
func TestCovR2TunnelRegisterNetworkRefusesBadCredentialAndRegistersOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	issuer := "https://api.example.test"

	var covNilTunnel *PeerTerminalTunnel
	if err := covNilTunnel.RegisterNetwork(ctx); !errors.Is(err, ErrPeerTerminalInvalid) {
		t.Fatalf("nil tunnel: err=%v, want ErrPeerTerminalInvalid", err) // mutation: drop the guard at native_runtime.go:770 and this panics
	}
	//lint:ignore SA1012 This test verifies that a nil context is refused.
	if err := (&PeerTerminalTunnel{}).RegisterNetwork(nil); !errors.Is(err, ErrPeerTerminalInvalid) {
		t.Fatalf("nil ctx: err=%v, want ErrPeerTerminalInvalid", err) // mutation: drop the ctx check at native_runtime.go:770 and this panics on the nil Auth
	}

	covCountingClient := func(covCalls *atomic.Int32) *http.Client {
		return &http.Client{Transport: substrateTransport(func(*http.Request) (*http.Response, error) {
			covCalls.Add(1)
			return nil, errors.New("unexpected HTTP request")
		})}
	}

	covCredentialErr := errors.New("covr2 credential refused")
	var covRefusedCalls atomic.Int32
	covRefused := &PeerTerminalTunnel{config: PeerTerminalConfig{
		Issuer: issuer, Store: connectedStore(t), Auth: failingAuth{err: covCredentialErr},
		HTTPClient: covCountingClient(&covRefusedCalls),
	}}
	if err := covRefused.RegisterNetwork(ctx); !errors.Is(err, covCredentialErr) || covRefusedCalls.Load() != 0 {
		t.Fatalf("failing credential: err=%v calls=%d, want the credential error and no request", err, covRefusedCalls.Load()) // mutation: swallow the error at native_runtime.go:774-776 and the profile error replaces it
	}

	var covNoProfileCalls atomic.Int32
	covNoProfile := &PeerTerminalTunnel{config: PeerTerminalConfig{
		Issuer: issuer, Store: connectedStore(t), Auth: &rotatingNativeAuth{token: "covr2-token"},
		HTTPClient: covCountingClient(&covNoProfileCalls),
	}}
	if err := covNoProfile.RegisterNetwork(ctx); !errors.Is(err, config.ErrNoCredentials) || covNoProfileCalls.Load() != 0 {
		t.Fatalf("missing profile: err=%v calls=%d, want ErrNoCredentials and no request", err, covNoProfileCalls.Load()) // mutation: swallow the error at native_runtime.go:778-780 and ResolveLocal's error replaces it
	}

	const accountID, cliID, machineID = "account_covr2", "cli_covr2", "machine_covr2"
	store := connectedStore(t)
	identity, _, _ := connectedEndpointAuthority(t, store, issuer, accountID, cliID, machineID)
	t.Cleanup(identity.Clear)
	if err := store.Save(config.Profile{Issuer: issuer, Account: config.Account{ID: accountID}, CLIClientSessionID: cliID, AccessExpiresAt: time.Now().Add(time.Hour)}, config.Credential{AccessToken: "covr2-token", RefreshToken: "covr2-refresh"}); err != nil {
		t.Fatal(err)
	}
	covQUICPublicKey := base64.RawURLEncoding.EncodeToString(identity.LocalCertificate.Claims.QUICPublicKey)
	covFingerprint := identity.LocalCertificate.Fingerprint()
	covTrusted := identity.TrustedKeys[0]
	covKeys := []api.E2EEKey{{KeyID: covTrusted.KeyID, PublicKey: base64.RawURLEncoding.EncodeToString(covTrusted.PublicKey), Fingerprint: hex.EncodeToString(covTrusted.Fingerprint[:]), Generation: 1}}
	covCertificate := identity.LocalCertificate
	covDocument := api.EndpointCertificateDocument{Version: 1, AccountID: covCertificate.Claims.AccountID, KeyID: covTrusted.KeyID, EndpointID: covCertificate.Claims.EndpointID, Role: "cli", Generation: 1, Serial: covCertificate.Claims.Serial, IssuedAt: covCertificate.Claims.IssuedAt.Format(time.RFC3339), ExpiresAt: covCertificate.Claims.ExpiresAt.Format(time.RFC3339), Certificate: base64.RawURLEncoding.EncodeToString(identity.LocalCertificateRaw), CertificateFingerprint: covCertificate.Fingerprint()}
	covSignerPublic, covSignerPrivate, _ := ed25519.GenerateKey(rand.Reader)

	var covMu sync.Mutex
	var covRegistrations []api.PeerNetworkRegistration
	covConfigs := 0
	var covSelf tailnet.NetworkBinding
	covRespond := func(request *http.Request, data any) (*http.Response, error) {
		body, _ := json.Marshal(map[string]any{"data": data})
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: request}, nil
	}
	httpClient := &http.Client{Transport: substrateTransport(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Path {
		case "/.well-known/jwks.json":
			body := fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","use":"sig","alg":"EdDSA","kid":"connected_key","x":"%s"}]}`, base64.RawURLEncoding.EncodeToString(covSignerPublic))
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
		case "/v1/peer-keys":
			return covRespond(request, api.PeerTransportKeySet{Version: 1, TrustedKeys: covKeys})
		case fmt.Sprintf("/v1/endpoints/%s/certificates/1", cliID):
			return covRespond(request, covDocument)
		case "/v1/peer-network/register":
			var registration api.PeerNetworkRegistration
			if err := json.NewDecoder(request.Body).Decode(&registration); err != nil {
				return nil, err
			}
			_ = request.Body.Close()
			covMu.Lock()
			covRegistrations = append(covRegistrations, registration)
			covSelf = tailnet.NetworkBinding{AccountID: accountID, EndpointID: cliID, Role: "cli", EndpointGeneration: 1, KeyGeneration: registration.ExpectedKeyGeneration + 1, WireGuardPublicKey: registration.WireGuardPublicKey, DiscoPublicKey: registration.DiscoPublicKey, QUICCertificateFingerprint: registration.QUICCertificateFingerprint, QUICPublicKey: covQUICPublicKey, VirtualAddress: "fd7a:115c:a1e0::91"}
			covGeneration, covVirtualAddress := covSelf.KeyGeneration, covSelf.VirtualAddress
			covMu.Unlock()
			return covRespond(request, api.PeerNetworkRegistrationResult{KeyGeneration: covGeneration, VirtualAddress: covVirtualAddress})
		case "/v1/peer-network/config":
			covMu.Lock()
			self := covSelf
			covConfigs++
			covMu.Unlock()
			now := time.Now().Unix()
			configuration := tailnet.NetworkConfiguration{Version: 1, Issuer: issuer, Audience: "paperboat-network", IssuedAt: now, ExpiresAt: now + 300, Generation: 1, Self: self}
			return covRespond(request, api.PeerNetworkConfigurationResult{Configuration: connectedSignedJWT(t, covSignerPrivate, "paperboat-network-config+jwt", configuration)})
		}
		return nil, fmt.Errorf("unexpected HTTP request %s", request.URL.Path)
	})}

	lifetime, cancelLifetime := context.WithCancel(context.Background())
	peer := &PeerTerminalTunnel{
		config:         PeerTerminalConfig{Issuer: issuer, Store: store, Auth: &rotatingNativeAuth{token: "covr2-token"}, HTTPClient: httpClient, TLS: &tls.Config{MinVersion: tls.VersionTLS13}, Now: time.Now},
		authorities:    clientauthority.NewCache(),
		lifetime:       lifetime,
		cancelLifetime: cancelLifetime,
	}
	t.Cleanup(func() { _ = peer.Close() })

	if err := peer.RegisterNetwork(ctx); err != nil {
		t.Fatal("RegisterNetwork:", err) // mutation: drop the error check at native_runtime.go:789-791 and this closes a nil authority
	}
	covMu.Lock()
	covRegistered := append([]api.PeerNetworkRegistration(nil), covRegistrations...)
	covConfigCalls := covConfigs
	covMu.Unlock()
	if len(covRegistered) != 1 || covConfigCalls != 1 {
		t.Fatalf("registrations=%d config calls=%d, want exactly one of each", len(covRegistered), covConfigCalls)
	}
	if covRegistered[0].WireGuardPublicKey == "" || covRegistered[0].QUICCertificateFingerprint != covFingerprint {
		t.Fatalf("registration=%+v, want this endpoint's key and fingerprint %s", covRegistered[0], covFingerprint)
	}
	if err := peer.RegisterNetwork(ctx); err != nil {
		t.Fatal("second RegisterNetwork:", err)
	}
	covMu.Lock()
	covRegistered, covConfigCalls = covRegistrations, covConfigs
	covMu.Unlock()
	if len(covRegistered) != 1 || covConfigCalls != 1 {
		t.Fatalf("second call: registrations=%d config calls=%d, want the verified registration resumed, no new request", len(covRegistered), covConfigCalls)
	}
}

// NativeTransport reports a machine in NoPath only when its last failure is inside noPathWindow and after
// its last success; Reached and Failed always carry the last dial times. No tunnel, runtime or authority
// yields the zero value.
func TestCovR2TunnelNativeTransportNoPathWindow(t *testing.T) {
	now := time.Now()
	covRecentFailure := now.Add(-time.Minute)
	covRecentSuccess := now.Add(-30 * time.Second)
	covOldFailure := now.Add(-3 * time.Minute)
	covOlderSuccess := now.Add(-2 * time.Minute)

	covRuntime := &cliNativeRuntime{authority: &tailnet.Authority{}}
	covRuntime.failedDials.Store("machine_recent", covRecentFailure)
	covRuntime.failedDials.Store("machine_recovered", covRecentFailure)
	covRuntime.reachedDials.Store("machine_recovered", covRecentSuccess)
	covRuntime.failedDials.Store("machine_stale", covOldFailure)
	covRuntime.failedDials.Store("machine_after_success", covRecentFailure)
	covRuntime.reachedDials.Store("machine_after_success", covOlderSuccess)

	got := (&PeerTerminalTunnel{nativeRuntime: covRuntime}).NativeTransport()

	covWantFailed := map[string]time.Time{
		"machine_recent": covRecentFailure, "machine_recovered": covRecentFailure,
		"machine_stale": covOldFailure, "machine_after_success": covRecentFailure,
	}
	if len(got.Failed) != len(covWantFailed) {
		t.Fatalf("Failed=%v, want %v", got.Failed, covWantFailed)
	}
	for machineID, at := range covWantFailed {
		if !got.Failed[machineID].Equal(at) {
			t.Fatalf("Failed[%s]=%v, want %v", machineID, got.Failed[machineID], at)
		}
	}
	covWantReached := map[string]time.Time{"machine_recovered": covRecentSuccess, "machine_after_success": covOlderSuccess}
	if len(got.Reached) != len(covWantReached) {
		t.Fatalf("Reached=%v, want %v", got.Reached, covWantReached)
	}
	for machineID, at := range covWantReached {
		if !got.Reached[machineID].Equal(at) {
			t.Fatalf("Reached[%s]=%v, want %v", machineID, got.Reached[machineID], at)
		}
	}
	if len(got.NoPath) != 2 || !got.NoPath["machine_recent"].Equal(covRecentFailure) || !got.NoPath["machine_after_success"].Equal(covRecentFailure) {
		t.Fatalf("NoPath=%v, want only the recent failure and the failure after the last success", got.NoPath) // mutation: drop the window at native_runtime.go:995 and machine_stale joins; drop failedAt.After(reached) and machine_recovered joins
	}
	if len(got.Paths) != 0 || got.Home.NodeID != "" || got.Relay.Redundancy != tailnet.RedundancyNone {
		t.Fatalf("Paths=%v Home=%+v Relay=%+v, want the zero authority's empty report", got.Paths, got.Home, got.Relay)
	}

	covAssertZero := func(name string, covTransport NativeTransport) {
		t.Helper()
		if covTransport.Paths != nil || covTransport.NoPath != nil || covTransport.Reached != nil || covTransport.Failed != nil {
			t.Fatalf("%s: %+v, want the zero NativeTransport", name, covTransport)
		}
	}
	var covNilTunnel *PeerTerminalTunnel
	covAssertZero("nil tunnel", covNilTunnel.NativeTransport()) // mutation: drop the nil guard at native_runtime.go:981 and this panics
	covAssertZero("no runtime", (&PeerTerminalTunnel{}).NativeTransport())
	covNoAuthority := &cliNativeRuntime{}
	covNoAuthority.failedDials.Store("machine_recent", covRecentFailure)
	covAssertZero("nil authority", (&PeerTerminalTunnel{nativeRuntime: covNoAuthority}).NativeTransport()) // mutation: drop the authority check at native_runtime.go:987 and PeerPaths panics on the nil authority
}
