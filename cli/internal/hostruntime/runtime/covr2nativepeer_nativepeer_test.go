//go:build darwin || linux || windows

package runtime

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"tailscale.com/tailcfg"
)

var errCovR2NativePeerLoopEnded = errors.New("covr2nativepeer accept loop ended sentinel")
var errCovR2NativePeerAuthorityRefused = errors.New("covr2nativepeer authority listen sentinel")

// The private-access dial is the last guard before a signed binding may open a
// non-TCP target: nil context and every non-"tcp" network are refused with the
// binding sentinel, while "tcp" really connects (and real dial failures are not
// mis-labelled as binding refusals).
func TestCovR2NativePeerPrivateDialRefusesNilContextAndOtherNetworks(t *testing.T) {
	for _, network := range []string{"unix", "ip", ""} {
		conn, err := productionNativePrivateDial(context.Background(), network, "127.0.0.1:9")
		if conn != nil || !errors.Is(err, server.ErrNativePrivateBinding) {
			t.Errorf("network %q: conn=%v err=%v, want binding refusal", network, conn != nil, err)
		}
	}
	//lint:ignore SA1012 This test verifies that a nil context is refused.
	if conn, err := productionNativePrivateDial(nil, "tcp", "127.0.0.1:9"); conn != nil || !errors.Is(err, server.ErrNativePrivateBinding) {
		t.Fatalf("nil context: conn=%v err=%v, want binding refusal", conn != nil, err)
	}
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := closed.Addr().String()
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if conn, err := productionNativePrivateDial(context.Background(), "tcp", address); conn != nil || err == nil || errors.Is(err, server.ErrNativePrivateBinding) {
		t.Fatalf("closed port: conn=%v err=%v, want a dial error that is not the binding sentinel", conn != nil, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	served := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			served <- acceptErr
			return
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
			served <- err
			return
		}
		var request [1]byte
		if _, err := io.ReadFull(conn, request[:]); err != nil {
			served <- err
			return
		}
		if request[0] != 'x' {
			served <- errors.New("covr2nativepeer echo request byte mismatch")
			return
		}
		_, err = conn.Write([]byte("y"))
		served <- err
	}()
	conn, err := productionNativePrivateDial(context.Background(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if refused, err := productionNativePrivateDial(cancelled, "tcp", listener.Addr().String()); refused != nil || !errors.Is(err, context.Canceled) || errors.Is(err, server.ErrNativePrivateBinding) {
		t.Fatalf("cancelled context: conn=%v err=%v, want context.Canceled, not the binding sentinel", refused != nil, err)
	}
	if _, err := conn.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	var response [1]byte
	if _, err := io.ReadFull(conn, response[:]); err != nil || response[0] != 'y' {
		t.Fatalf("echo response = %q, %v", response[0], err)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("echo server did not answer")
	}
}

type covR2NativePeerKeys map[string]ed25519.PublicKey

func (k covR2NativePeerKeys) Lookup(_ context.Context, id string) (ed25519.PublicKey, bool, error) {
	public, ok := k[id]
	return public, ok, nil
}

func covR2NativePeerPinnedSelf(role string) tailnet.NetworkBinding {
	fingerprint := sha256.Sum256([]byte("covR2NativePeer-quic-" + role))
	self := tailnet.NetworkBinding{
		AccountID:                  "account_test",
		EndpointID:                 "cli_test",
		Role:                       role,
		EndpointGeneration:         1,
		QUICCertificateFingerprint: hex.EncodeToString(fingerprint[:]),
		QUICPublicKey:              base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32)),
	}
	if role == "machine" {
		self.EndpointID = "machine_test"
		self.MachineID = "machine_test"
		self.MachineGeneration = 1
	}
	return self
}

func covR2NativePeerNewAuthority(t *testing.T, self tailnet.NetworkBinding, keys tailnet.NetworkKeys) *tailnet.Authority {
	t.Helper()
	root := t.TempDir()
	authority, err := tailnet.NewAuthority(tailnet.AuthorityOptions{
		Store:  clientconfig.ProfileStore{Path: filepath.Join(root, "peer-network"), Secrets: clientconfig.FileSecretStore{Dir: filepath.Join(root, "peer-network", "secrets")}},
		Issuer: "https://api.example.test", Self: self, Keys: keys,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authority.Close() })
	return authority
}

// A bind refusal from the authority must surface as the typed listener error
// keeping its cause and listener_bind stage, without starting an accept loop
// or installing stop/listening state the supervisor could later wait on.
func TestCovR2NativePeerListenPrimaryWrapsAuthorityRefusal(t *testing.T) {
	authority := covR2NativePeerNewAuthority(t, covR2NativePeerPinnedSelf("machine"), covR2NativePeerKeys{})
	owner := &covR2NativePeerOwnerFake{}
	generation := &productionNativePeerGeneration{
		authority:   authority,
		run:         context.Background(),
		serve:       func(context.Context, *native.Session) error { return nil },
		errors:      make(chan error, 1),
		listenOwner: owner.listen,
	}
	err := generation.listenPrimary()
	var listenerErr nativePeerListenerError
	if !errors.As(err, &listenerErr) {
		t.Fatalf("listenPrimary error = %v, want nativePeerListenerError", err)
	}
	if !errors.Is(err, tailnet.ErrAuthority) {
		t.Fatalf("listenPrimary error = %v, want the authority refusal preserved", err)
	}
	if listenerErr.DiagnosticStage() != "listener_bind" || listenerErr.DiagnosticCode() != "native_private_failed" {
		t.Fatalf("diagnostics = %q/%q, want listener_bind/native_private_failed", listenerErr.DiagnosticStage(), listenerErr.DiagnosticCode())
	}
	if generation.stopListen != nil || generation.listening != nil {
		t.Fatal("failed listen installed stop/listening state")
	}
	if calls := owner.calls(); calls != 0 {
		t.Fatalf("owner accept loop started %d times after the authority refused", calls)
	}
	if len(generation.errors) != 0 {
		t.Fatal("failed listen sent an error to the generation supervisor")
	}
}

// covR2NativePeerOwnerFake is an Owner.Listen stand-in: it records each call's
// context, blocks until that context ends (gated for the first call so a test
// can hold the loop in its ending state), then returns the loop-ended sentinel.
type covR2NativePeerOwnerFake struct {
	mu          sync.Mutex
	ctxs        []context.Context
	gateFirst   chan struct{}
	releaseOnce sync.Once
}

func (f *covR2NativePeerOwnerFake) listen(ctx context.Context, _ *tailcfg.DERPRegion, _ func(context.Context, *native.Session) error) error {
	f.mu.Lock()
	f.ctxs = append(f.ctxs, ctx)
	call := len(f.ctxs)
	gate := f.gateFirst
	f.mu.Unlock()
	<-ctx.Done()
	if call == 1 && gate != nil {
		<-gate
	}
	return errCovR2NativePeerLoopEnded
}

func (f *covR2NativePeerOwnerFake) release() {
	f.releaseOnce.Do(func() {
		if f.gateFirst != nil {
			close(f.gateFirst)
		}
	})
}

func (f *covR2NativePeerOwnerFake) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.ctxs)
}

func (f *covR2NativePeerOwnerFake) callContext(call int) context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ctxs[call-1]
}

func covR2NativePeerFakeGeneration(t *testing.T, listenAuthority func(*tailcfg.DERPRegion) error, owner *covR2NativePeerOwnerFake) *productionNativePeerGeneration {
	t.Helper()
	run, cancel := context.WithCancel(context.Background())
	generation := &productionNativePeerGeneration{
		run:             run,
		serve:           func(context.Context, *native.Session) error { return nil },
		errors:          make(chan error, 4),
		listenAuthority: listenAuthority,
		listenOwner:     owner.listen,
	}
	t.Cleanup(func() {
		owner.release()
		cancel()
		done := make(chan struct{})
		go func() {
			generation.done.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("native peer accept loops did not end")
		}
	})
	return generation
}

func covR2NativePeerWaitOwnerCalls(t *testing.T, owner *covR2NativePeerOwnerFake, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for owner.calls() < want {
		if time.Now().After(deadline) {
			t.Fatalf("owner accept loop %d did not start (%d calls)", want, owner.calls())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// restartListener must end and await the first accept loop before renewing,
// replace the stop/listening pair with the new loop's, and suppress the ended
// loop's error so the supervisor does not rebuild the whole generation.
func TestCovR2NativePeerRestartListenerRefreshesAndSuppressesEndedLoop(t *testing.T) {
	owner := &covR2NativePeerOwnerFake{gateFirst: make(chan struct{})}
	var authorityCalls atomic.Int32
	generation := covR2NativePeerFakeGeneration(t, func(*tailcfg.DERPRegion) error {
		authorityCalls.Add(1)
		return nil
	}, owner)
	var refreshes atomic.Int32
	var refreshedAfterEnd atomic.Bool
	var firstListening chan struct{}
	generation.requestRefresh = func() {
		refreshes.Add(1)
		select {
		case <-firstListening:
			refreshedAfterEnd.Store(true)
		default:
		}
	}
	if err := generation.listenPrimary(); err != nil {
		t.Fatal(err)
	}
	covR2NativePeerWaitOwnerCalls(t, owner, 1)
	firstListening = generation.listening
	if firstListening == nil {
		t.Fatal("listenPrimary installed no listening channel")
	}
	restarted := make(chan error, 1)
	go func() { restarted <- generation.restartListener() }()
	deadline := time.Now().Add(100 * time.Millisecond)
	for time.Now().Before(deadline) {
		if refreshes.Load() != 0 || owner.calls() != 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if refreshes.Load() != 0 {
		t.Fatal("restart refreshed before the ended accept loop was awaited")
	}
	owner.release()
	select {
	case err := <-restarted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("restartListener did not return after the first loop ended")
	}
	covR2NativePeerWaitOwnerCalls(t, owner, 2)
	if refreshes.Load() != 1 || !refreshedAfterEnd.Load() {
		t.Fatalf("refreshes=%d afterEnd=%v, want exactly one refresh after the loop ended", refreshes.Load(), refreshedAfterEnd.Load())
	}
	if got := authorityCalls.Load(); got != 2 {
		t.Fatalf("authority listens=%d, want 2 (initial and restart)", got)
	}
	if generation.listening == nil || generation.listening == firstListening {
		t.Fatal("restart did not replace the listening channel")
	}
	if generation.stopListen == nil {
		t.Fatal("restart installed no stop function for the new loop")
	}
	select {
	case <-firstListening:
	default:
		t.Fatal("first listening channel was not closed")
	}
	if err := owner.callContext(1).Err(); err == nil {
		t.Fatal("first accept loop context was not cancelled")
	}
	if len(generation.errors) != 0 {
		t.Fatalf("ended loop's error reached the supervisor: %v", <-generation.errors)
	}
}

func TestCovR2NativePeerRestartListenerNilRefreshAndFailedRelisten(t *testing.T) {
	t.Run("failed re-listen surfaces the refusal", func(t *testing.T) {
		owner := &covR2NativePeerOwnerFake{}
		var authorityCalls atomic.Int32
		generation := covR2NativePeerFakeGeneration(t, func(*tailcfg.DERPRegion) error {
			if authorityCalls.Add(1) == 2 {
				return errCovR2NativePeerAuthorityRefused
			}
			return nil
		}, owner)
		if err := generation.listenPrimary(); err != nil {
			t.Fatal(err)
		}
		covR2NativePeerWaitOwnerCalls(t, owner, 1)
		firstListening := generation.listening
		err := generation.restartListener()
		var listenerErr nativePeerListenerError
		if !errors.As(err, &listenerErr) || !errors.Is(err, errCovR2NativePeerAuthorityRefused) {
			t.Fatalf("restart error = %v, want the typed listener error keeping the authority refusal", err)
		}
		if listenerErr.DiagnosticStage() != "listener_bind" {
			t.Fatalf("diagnostic stage = %q, want listener_bind", listenerErr.DiagnosticStage())
		}
		if got := authorityCalls.Load(); got != 2 {
			t.Fatalf("authority listens=%d, want 2", got)
		}
		if calls := owner.calls(); calls != 1 {
			t.Fatalf("owner accept loops=%d, want 1 (no new loop after the refusal)", calls)
		}
		if generation.listening != firstListening {
			t.Fatal("failed re-listen replaced the listening channel")
		}
		if len(generation.errors) != 0 {
			t.Fatalf("ended loop's error reached the supervisor: %v", <-generation.errors)
		}
	})
	t.Run("nil refresh still restarts the loop", func(t *testing.T) {
		owner := &covR2NativePeerOwnerFake{}
		generation := covR2NativePeerFakeGeneration(t, func(*tailcfg.DERPRegion) error { return nil }, owner)
		if err := generation.listenPrimary(); err != nil {
			t.Fatal(err)
		}
		covR2NativePeerWaitOwnerCalls(t, owner, 1)
		firstListening := generation.listening
		if err := generation.restartListener(); err != nil {
			t.Fatal(err)
		}
		covR2NativePeerWaitOwnerCalls(t, owner, 2)
		if generation.listening == nil || generation.listening == firstListening {
			t.Fatal("restart with nil refresh did not replace the listening channel")
		}
		if len(generation.errors) != 0 {
			t.Fatalf("ended loop's error reached the supervisor: %v", <-generation.errors)
		}
	})
}

type covR2NativePeerNetworkAPI struct{ err error }

func (a covR2NativePeerNetworkAPI) RegisterPeerNetwork(context.Context, api.PeerNetworkRegistration) (api.PeerNetworkRegistrationResult, error) {
	return api.PeerNetworkRegistrationResult{}, a.err
}

func (a covR2NativePeerNetworkAPI) PeerNetworkConfiguration(context.Context, api.PeerNetworkConfigurationRequest) (api.PeerNetworkConfigurationResult, error) {
	return api.PeerNetworkConfigurationResult{}, a.err
}

func covR2NativePeerToken(t *testing.T, signer ed25519.PrivateKey, configuration tailnet.NetworkConfiguration) string {
	t.Helper()
	header, err := json.Marshal(map[string]string{"alg": "EdDSA", "typ": "paperboat-network-config+jwt", "kid": "cov_key"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(configuration)
	if err != nil {
		t.Fatal(err)
	}
	data := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(body)
	return data + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(signer, []byte(data)))
}

// covR2NativePeerAppliedAuthority stands up an authority with a verified
// configuration in force, so OutOfSync can turn true when a renewal fails.
func covR2NativePeerAppliedAuthority(t *testing.T) *tailnet.Authority {
	t.Helper()
	signerPublic, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pinned := covR2NativePeerPinnedSelf("cli")
	authority := covR2NativePeerNewAuthority(t, pinned, covR2NativePeerKeys{"cov_key": signerPublic})
	public, generation, err := authority.PrepareKey(false)
	if err != nil {
		t.Fatal(err)
	}
	self := pinned
	self.KeyGeneration = generation + 1
	self.WireGuardPublicKey = public
	self.DiscoPublicKey = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	self.VirtualAddress = "fd7a:115c:a1e0::1"
	now := time.Now().Unix()
	configuration := tailnet.NetworkConfiguration{Version: 1, Issuer: "https://api.example.test", Audience: "paperboat-network", IssuedAt: now, ExpiresAt: now + 300, Generation: 1, Self: self}
	if err := authority.Apply(t.Context(), covR2NativePeerToken(t, signer, configuration)); err != nil {
		t.Fatal(err)
	}
	return authority
}

// paperboatAnswering decides online vs offline admission clause by clause: no
// generation, no authority, an unhealthy event stream, or an out-of-sync
// authority each independently report offline; only all healthy reports online.
func TestCovR2NativePeerPaperboatAnsweringClauses(t *testing.T) {
	fresh := covR2NativePeerNewAuthority(t, covR2NativePeerPinnedSelf("machine"), covR2NativePeerKeys{})
	if fresh.OutOfSync() {
		t.Fatal("precondition: fresh authority without a configuration is out of sync")
	}
	service := func(generation *productionNativePeerGeneration, events *machineevents.Subscription) *productionNativePeerService {
		return &productionNativePeerService{config: productionNativePeerConfig{networkEvents: events}, current: generation}
	}
	withFresh := &productionNativePeerGeneration{authority: fresh}
	withoutAuthority := &productionNativePeerGeneration{}
	for _, test := range []struct {
		name    string
		service *productionNativePeerService
		want    bool
	}{
		{"no generation", service(nil, nil), false},
		{"generation without authority", service(withoutAuthority, nil), false},
		{"authority without event stream", service(withFresh, nil), true},
	} {
		if got := test.service.paperboatAnswering(); got != test.want {
			t.Errorf("%s: answering=%v, want %v", test.name, got, test.want)
		}
	}
	hub := machineevents.NewPushed()
	subscription := hub.Subscribe(machineevents.TopicPeerNetwork)
	if subscription.Healthy() {
		t.Fatal("precondition: pushed subscription healthy before any push")
	}
	hub.Push(nil, false)
	if subscription.Healthy() {
		t.Fatal("precondition: pushed subscription healthy after an unhealthy push")
	}
	if service(withFresh, subscription).paperboatAnswering() {
		t.Fatal("unhealthy event stream still reported answering")
	}
	hub.Push(nil, true)
	if !subscription.Healthy() {
		t.Fatal("precondition: pushed subscription unhealthy after a healthy push")
	}
	if !service(withFresh, subscription).paperboatAnswering() {
		t.Fatal("healthy event stream with a fresh authority did not report answering")
	}
	if service(nil, subscription).paperboatAnswering() {
		t.Fatal("healthy event stream without a generation reported answering")
	}
	if service(withoutAuthority, subscription).paperboatAnswering() {
		t.Fatal("healthy event stream without an authority reported answering")
	}
	hub.Push(nil, false)
	if service(withFresh, subscription).paperboatAnswering() {
		t.Fatal("event stream going unhealthy was not observed")
	}

	applied := covR2NativePeerAppliedAuthority(t)
	if applied.OutOfSync() {
		t.Fatal("precondition: applied authority is out of sync before any renewal")
	}
	outOfSync := service(&productionNativePeerGeneration{authority: applied}, nil)
	if !outOfSync.paperboatAnswering() {
		t.Fatal("in-sync applied authority did not report answering")
	}
	refreshCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	renewalErr := &api.APIError{Status: 503, Code: "peer_network_unavailable", Message: "control unavailable"}
	if err := applied.Refresh(refreshCtx, covR2NativePeerNetworkAPI{err: renewalErr}); !errors.Is(err, renewalErr) {
		t.Fatalf("refresh error = %v, want the 503 renewal refusal", err)
	}
	if !applied.OutOfSync() {
		t.Fatal("precondition: authority not out of sync after a failed renewal")
	}
	if outOfSync.paperboatAnswering() {
		t.Fatal("out-of-sync authority still reported answering")
	}
}
