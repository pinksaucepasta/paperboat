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
func TestTunnelWakePeerDedupsAndClearsWaking(t *testing.T) {
	// One P makes the dead-runtime check deterministic: the spawned goroutine cannot run (and delete its
	// entry) before the synchronous check that follows WakePeer.
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)

	var nilTunnel *PeerTerminalTunnel
	nilTunnel.WakePeer("machine_covr2") // mutation: drop the nil guard and this panics
	(&PeerTerminalTunnel{}).WakePeer("machine_covr2")

	deadDone := make(chan struct{})
	close(deadDone)
	testDead := &cliNativeRuntime{done: deadDone, authority: &tailnet.Authority{}}
	(&PeerTerminalTunnel{nativeRuntime: testDead}).WakePeer("machine_covr2")
	if _, present := testDead.waking.Load("machine_covr2"); present {
		t.Fatal("WakePeer on a dead runtime started a wake") // mutation: drop !runtime.alive()
	}
	for range 100 {
		runtime.Gosched()
		if _, present := testDead.waking.Load("machine_covr2"); present {
			t.Fatal("WakePeer on a dead runtime started a wake")
		}
	}

	waitAbsent := func(testRuntime *cliNativeRuntime) {
		t.Helper()
		testDeadline := time.Now().Add(2 * time.Second)
		for {
			if _, present := testRuntime.waking.Load("machine_covr2"); !present {
				return
			}
			if time.Now().After(testDeadline) {
				t.Fatal("WakePeer in-flight entry was never deleted after its dial failed") // mutation: drop the defer Delete
			}
			time.Sleep(time.Millisecond)
		}
	}

	// A wake already in flight for the machine is left alone: no second dial, entry untouched.
	testLive := &cliNativeRuntime{done: make(chan struct{}), authority: &tailnet.Authority{}}
	testLive.waking.Store("machine_covr2", struct{}{})
	(&PeerTerminalTunnel{nativeRuntime: testLive}).WakePeer("machine_covr2")
	for range 100 {
		runtime.Gosched()
		if _, present := testLive.waking.Load("machine_covr2"); !present {
			t.Fatal("WakePeer replaced an in-flight wake instead of deduping") // mutation: drop the running check
		}
	}

	// A live runtime records the wake synchronously, then the goroutine clears it when its dial fails
	// (nil owner); a later wake starts again.
	testRunning := &cliNativeRuntime{done: make(chan struct{}), authority: &tailnet.Authority{}}
	testTunnel := &PeerTerminalTunnel{nativeRuntime: testRunning}
	testTunnel.WakePeer("machine_covr2")
	if _, present := testRunning.waking.Load("machine_covr2"); !present {
		t.Fatal("WakePeer did not record the in-flight wake") // mutation: drop the LoadOrStore
	}
	waitAbsent(testRunning)
	testTunnel.WakePeer("machine_covr2")
	if _, present := testRunning.waking.Load("machine_covr2"); !present {
		t.Fatal("WakePeer after the previous wake finished did not start a new wake")
	}
	waitAbsent(testRunning)
}

// RegisterNetwork refuses an invalid call before touching config, propagates credential and profile
// failures without any server request, and registers exactly once on success (a second call resumes the
// verified registration without asking Paperboat again).
func TestTunnelRegisterNetworkRefusesBadCredentialAndRegistersOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	issuer := "https://api.example.test"

	var nilTunnel *PeerTerminalTunnel
	if err := nilTunnel.RegisterNetwork(ctx); !errors.Is(err, ErrPeerTerminalInvalid) {
		t.Fatalf("nil tunnel: err=%v, want ErrPeerTerminalInvalid", err) // mutation: drop the guard and this panics
	}
	//lint:ignore SA1012 This test verifies that a nil context is refused.
	if err := (&PeerTerminalTunnel{}).RegisterNetwork(nil); !errors.Is(err, ErrPeerTerminalInvalid) {
		t.Fatalf("nil ctx: err=%v, want ErrPeerTerminalInvalid", err) // mutation: drop the ctx check and this panics on the nil Auth
	}

	countingClient := func(testCalls *atomic.Int32) *http.Client {
		return &http.Client{Transport: substrateTransport(func(*http.Request) (*http.Response, error) {
			testCalls.Add(1)
			return nil, errors.New("unexpected HTTP request")
		})}
	}

	credentialErr := errors.New("covr2 credential refused")
	var refusedCalls atomic.Int32
	testRefused := &PeerTerminalTunnel{config: PeerTerminalConfig{
		Issuer: issuer, Store: connectedStore(t), Auth: failingAuth{err: credentialErr},
		HTTPClient: countingClient(&refusedCalls),
	}}
	if err := testRefused.RegisterNetwork(ctx); !errors.Is(err, credentialErr) || refusedCalls.Load() != 0 {
		t.Fatalf("failing credential: err=%v calls=%d, want the credential error and no request", err, refusedCalls.Load()) // mutation: swallow the error and the profile error replaces it
	}

	var noProfileCalls atomic.Int32
	noProfile := &PeerTerminalTunnel{config: PeerTerminalConfig{
		Issuer: issuer, Store: connectedStore(t), Auth: &rotatingNativeAuth{token: "covr2-token"},
		HTTPClient: countingClient(&noProfileCalls),
	}}
	if err := noProfile.RegisterNetwork(ctx); !errors.Is(err, config.ErrNoCredentials) || noProfileCalls.Load() != 0 {
		t.Fatalf("missing profile: err=%v calls=%d, want ErrNoCredentials and no request", err, noProfileCalls.Load()) // mutation: swallow the error and ResolveLocal's error replaces it
	}

	const accountID, cliID, machineID = "account_covr2", "cli_covr2", "machine_covr2"
	store := connectedStore(t)
	identity, _, _ := connectedEndpointAuthority(t, store, issuer, accountID, cliID, machineID)
	t.Cleanup(identity.Clear)
	if err := store.Save(config.Profile{Issuer: issuer, Account: config.Account{ID: accountID}, CLIClientSessionID: cliID, AccessExpiresAt: time.Now().Add(time.Hour)}, config.Credential{AccessToken: "covr2-token", RefreshToken: "covr2-refresh"}); err != nil {
		t.Fatal(err)
	}
	quicPublicKey := base64.RawURLEncoding.EncodeToString(identity.LocalCertificate.Claims.QUICPublicKey)
	testFingerprint := identity.LocalCertificate.Fingerprint()
	testTrusted := identity.TrustedKeys[0]
	testKeys := []api.E2EEKey{{KeyID: testTrusted.KeyID, PublicKey: base64.RawURLEncoding.EncodeToString(testTrusted.PublicKey), Fingerprint: hex.EncodeToString(testTrusted.Fingerprint[:]), Generation: 1}}
	testCertificate := identity.LocalCertificate
	testDocument := api.EndpointCertificateDocument{Version: 1, AccountID: testCertificate.Claims.AccountID, KeyID: testTrusted.KeyID, EndpointID: testCertificate.Claims.EndpointID, Role: "cli", Generation: 1, Serial: testCertificate.Claims.Serial, IssuedAt: testCertificate.Claims.IssuedAt.Format(time.RFC3339), ExpiresAt: testCertificate.Claims.ExpiresAt.Format(time.RFC3339), Certificate: base64.RawURLEncoding.EncodeToString(identity.LocalCertificateRaw), CertificateFingerprint: testCertificate.Fingerprint()}
	testSignerPublic, testSignerPrivate, _ := ed25519.GenerateKey(rand.Reader)

	var testMu sync.Mutex
	var testRegistrations []api.PeerNetworkRegistration
	configs := 0
	var testSelf tailnet.NetworkBinding
	respond := func(request *http.Request, data any) (*http.Response, error) {
		body, _ := json.Marshal(map[string]any{"data": data})
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: request}, nil
	}
	httpClient := &http.Client{Transport: substrateTransport(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Path {
		case "/.well-known/jwks.json":
			body := fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","use":"sig","alg":"EdDSA","kid":"connected_key","x":"%s"}]}`, base64.RawURLEncoding.EncodeToString(testSignerPublic))
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
		case "/v1/peer-keys":
			return respond(request, api.PeerTransportKeySet{Version: 1, TrustedKeys: testKeys})
		case fmt.Sprintf("/v1/endpoints/%s/certificates/1", cliID):
			return respond(request, testDocument)
		case "/v1/peer-network/register":
			var registration api.PeerNetworkRegistration
			if err := json.NewDecoder(request.Body).Decode(&registration); err != nil {
				return nil, err
			}
			_ = request.Body.Close()
			testMu.Lock()
			testRegistrations = append(testRegistrations, registration)
			testSelf = tailnet.NetworkBinding{AccountID: accountID, EndpointID: cliID, Role: "cli", EndpointGeneration: 1, KeyGeneration: registration.ExpectedKeyGeneration + 1, WireGuardPublicKey: registration.WireGuardPublicKey, DiscoPublicKey: registration.DiscoPublicKey, QUICCertificateFingerprint: registration.QUICCertificateFingerprint, QUICPublicKey: quicPublicKey, VirtualAddress: "fd7a:115c:a1e0::91"}
			testGeneration, virtualAddress := testSelf.KeyGeneration, testSelf.VirtualAddress
			testMu.Unlock()
			return respond(request, api.PeerNetworkRegistrationResult{KeyGeneration: testGeneration, VirtualAddress: virtualAddress})
		case "/v1/peer-network/config":
			testMu.Lock()
			self := testSelf
			configs++
			testMu.Unlock()
			now := time.Now().Unix()
			configuration := tailnet.NetworkConfiguration{Version: 1, Issuer: issuer, Audience: "paperboat-network", IssuedAt: now, ExpiresAt: now + 300, Generation: 1, Self: self}
			return respond(request, api.PeerNetworkConfigurationResult{Configuration: connectedSignedJWT(t, testSignerPrivate, "paperboat-network-config+jwt", configuration)})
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
		t.Fatal("RegisterNetwork:", err) // mutation: drop the error check and this closes a nil authority
	}
	testMu.Lock()
	testRegistered := append([]api.PeerNetworkRegistration(nil), testRegistrations...)
	configCalls := configs
	testMu.Unlock()
	if len(testRegistered) != 1 || configCalls != 1 {
		t.Fatalf("registrations=%d config calls=%d, want exactly one of each", len(testRegistered), configCalls)
	}
	if testRegistered[0].WireGuardPublicKey == "" || testRegistered[0].QUICCertificateFingerprint != testFingerprint {
		t.Fatalf("registration=%+v, want this endpoint's key and fingerprint %s", testRegistered[0], testFingerprint)
	}
	if err := peer.RegisterNetwork(ctx); err != nil {
		t.Fatal("second RegisterNetwork:", err)
	}
	testMu.Lock()
	testRegistered, configCalls = testRegistrations, configs
	testMu.Unlock()
	if len(testRegistered) != 1 || configCalls != 1 {
		t.Fatalf("second call: registrations=%d config calls=%d, want the verified registration resumed, no new request", len(testRegistered), configCalls)
	}
}

// NativeTransport reports a machine in NoPath only when its last failure is inside noPathWindow and after
// its last success; Reached and Failed always carry the last dial times. No tunnel, runtime or authority
// yields the zero value.
func TestTunnelNativeTransportNoPathWindow(t *testing.T) {
	now := time.Now()
	recentFailure := now.Add(-time.Minute)
	recentSuccess := now.Add(-30 * time.Second)
	testOldFailure := now.Add(-3 * time.Minute)
	olderSuccess := now.Add(-2 * time.Minute)

	testRuntime := &cliNativeRuntime{authority: &tailnet.Authority{}}
	testRuntime.failedDials.Store("machine_recent", recentFailure)
	testRuntime.failedDials.Store("machine_recovered", recentFailure)
	testRuntime.reachedDials.Store("machine_recovered", recentSuccess)
	testRuntime.failedDials.Store("machine_stale", testOldFailure)
	testRuntime.failedDials.Store("machine_after_success", recentFailure)
	testRuntime.reachedDials.Store("machine_after_success", olderSuccess)

	got := (&PeerTerminalTunnel{nativeRuntime: testRuntime}).NativeTransport()

	wantFailed := map[string]time.Time{
		"machine_recent": recentFailure, "machine_recovered": recentFailure,
		"machine_stale": testOldFailure, "machine_after_success": recentFailure,
	}
	if len(got.Failed) != len(wantFailed) {
		t.Fatalf("Failed=%v, want %v", got.Failed, wantFailed)
	}
	for machineID, at := range wantFailed {
		if !got.Failed[machineID].Equal(at) {
			t.Fatalf("Failed[%s]=%v, want %v", machineID, got.Failed[machineID], at)
		}
	}
	wantReached := map[string]time.Time{"machine_recovered": recentSuccess, "machine_after_success": olderSuccess}
	if len(got.Reached) != len(wantReached) {
		t.Fatalf("Reached=%v, want %v", got.Reached, wantReached)
	}
	for machineID, at := range wantReached {
		if !got.Reached[machineID].Equal(at) {
			t.Fatalf("Reached[%s]=%v, want %v", machineID, got.Reached[machineID], at)
		}
	}
	if len(got.NoPath) != 2 || !got.NoPath["machine_recent"].Equal(recentFailure) || !got.NoPath["machine_after_success"].Equal(recentFailure) {
		t.Fatalf("NoPath=%v, want only the recent failure and the failure after the last success", got.NoPath) // mutation: drop the window and machine_stale joins; drop failedAt.After(reached) and machine_recovered joins
	}
	if len(got.Paths) != 0 || got.Home.NodeID != "" || got.Relay.Redundancy != tailnet.RedundancyNone {
		t.Fatalf("Paths=%v Home=%+v Relay=%+v, want the zero authority's empty report", got.Paths, got.Home, got.Relay)
	}

	assertZero := func(name string, testTransport NativeTransport) {
		t.Helper()
		if testTransport.Paths != nil || testTransport.NoPath != nil || testTransport.Reached != nil || testTransport.Failed != nil {
			t.Fatalf("%s: %+v, want the zero NativeTransport", name, testTransport)
		}
	}
	var nilTunnel *PeerTerminalTunnel
	assertZero("nil tunnel", nilTunnel.NativeTransport()) // mutation: drop the nil guard and this panics
	assertZero("no runtime", (&PeerTerminalTunnel{}).NativeTransport())
	noAuthority := &cliNativeRuntime{}
	noAuthority.failedDials.Store("machine_recent", recentFailure)
	assertZero("nil authority", (&PeerTerminalTunnel{nativeRuntime: noAuthority}).NativeTransport()) // mutation: drop the authority check and PeerPaths panics on the nil authority
}
