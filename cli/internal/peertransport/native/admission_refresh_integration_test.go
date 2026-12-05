package native_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/nativesession"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=native-admission-refresh-regression
	"tailscale.com/tstest/integration"
)

func TestNativeNewResourceRefreshAndRejectedStreamIsolation(t *testing.T) {
	t.Setenv("IN_TS_TEST", "true")
	dm := integration.RunDERPAndSTUN(t, func(string, ...any) {}, "127.0.0.1")
	signerPublic, signerPrivate, _ := ed25519.GenerateKey(rand.Reader)
	clientTLS, clientFingerprint := testTLS(t, "cli")
	serverTLS, serverFingerprint := testTLS(t, "machine")
	clientBinding := tailnet.NetworkBinding{AccountID: "account_test", EndpointID: "cli_test", Role: "cli", EndpointGeneration: 1, QUICCertificateFingerprint: clientFingerprint, VirtualAddress: "fd7a:115c:a1e0::1"}
	serverBinding := tailnet.NetworkBinding{AccountID: "account_test", EndpointID: "machine_test", Role: "machine", MachineID: "machine_test", EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: serverFingerprint, VirtualAddress: "fd7a:115c:a1e0::2"}
	filter := &directFilter{}
	filter.allowDERP.Store(true)
	clientAuthority := testAuthority(t, clientBinding, testKeys{"native_test": signerPublic}, filter)
	serverAuthority := testAuthority(t, serverBinding, testKeys{"native_test": signerPublic})
	clientBinding.WireGuardPublicKey, clientBinding.KeyGeneration = prepareBinding(t, clientAuthority)
	serverBinding.WireGuardPublicKey, serverBinding.KeyGeneration = prepareBinding(t, serverAuthority)
	now := time.Now().Unix()
	clientConfig := testConfiguration(now, 1, clientBinding, serverBinding, "dial")
	serverConfig := testConfiguration(now, 1, serverBinding, clientBinding, "accept")
	applyTestConfiguration(t, clientAuthority, signerPrivate, clientConfig)
	applyTestConfiguration(t, serverAuthority, signerPrivate, serverConfig)

	// Only the dialing endpoint has observed the new operation initially.
	clientConfig.Generation++
	added := clientConfig.Peers[0].Scopes[0]
	added.ResourceID = "grant_new"
	clientConfig.Peers[0].Scopes = append(clientConfig.Peers[0].Scopes, added)
	applyTestConfiguration(t, clientAuthority, signerPrivate, clientConfig)
	var refreshes atomic.Int32
	var refreshMode atomic.Int32
	var lagUntil atomic.Int32
	refreshMode.Store(4) // the first-use path below: the refresh adds grant_new at once
	var clientRefreshes atomic.Int32
	var clientAdds atomic.Int32 // the client refresh on which grant_client_lag reaches the client's signed state
	clientOwner, err := native.NewOwner(native.Config{Authority: clientAuthority, TLS: clientTLS, RefreshAuthority: func(context.Context) error {
		if clientRefreshes.Add(1) != clientAdds.Load() {
			return nil
		}
		clientConfig.Generation++
		scope := clientConfig.Peers[0].Scopes[0]
		scope.ResourceID = "grant_client_lag"
		clientConfig.Peers[0].Scopes = append(clientConfig.Peers[0].Scopes, scope)
		applyTestConfiguration(t, clientAuthority, signerPrivate, clientConfig)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer clientOwner.Close()
	serverOwner, err := native.NewOwner(native.Config{Authority: serverAuthority, TLS: serverTLS, RefreshAuthority: func(ctx context.Context) error {
		attempt := refreshes.Add(1)
		if refreshMode.Load() == 1 {
			return errors.New("refresh failed")
		}
		if refreshMode.Load() == 2 {
			return context.Canceled
		}
		if refreshMode.Load() == 3 && attempt == lagUntil.Load() {
			return nil // the signed state lags the operation the server just issued
		}
		if refreshMode.Load() == 0 {
			return nil // the server never adds this scope
		}
		serverConfig.Generation++
		scope := serverConfig.Peers[0].Scopes[0]
		scope.ResourceID = "grant_new"
		if refreshMode.Load() == 3 {
			scope.ResourceID = "grant_lagged"
		}
		present := false
		for _, existing := range serverConfig.Peers[0].Scopes {
			present = present || existing.ResourceID == scope.ResourceID
		}
		if !present {
			serverConfig.Peers[0].Scopes = append(serverConfig.Peers[0].Scopes, scope)
		}
		applyTestConfiguration(t, serverAuthority, signerPrivate, serverConfig)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer serverOwner.Close()
	blockedStarted := make(chan struct{})
	blockedRelease := make(chan struct{})
	releaseBlocked := sync.OnceFunc(func() { close(blockedRelease) })
	defer releaseBlocked()
	var temporaryCalls atomic.Int32
	var acceptedSessions atomic.Int32
	apps, err := nativesession.New(nativesession.Config{Authorize: func(admitCtx context.Context, h streamauth.Header) (string, error) {
		if h.Credential == "blocked" {
			close(blockedStarted)
			select {
			case <-blockedRelease:
				return "grant_test", nil
			case <-admitCtx.Done():
				return "", admitCtx.Err()
			}
		}
		if h.Credential == "starting" {
			if temporaryCalls.Add(1) == 1 {
				return "", &native.AdmissionRefusal{Code: native.AdmissionUnavailable, Err: errors.New("worker starting")}
			}
			return "grant_test", nil
		}
		if h.Credential == "never-ready" {
			return "", &native.AdmissionRefusal{Code: native.AdmissionUnavailable, Err: errors.New("worker starting")}
		}
		if h.Credential == "invalid" {
			return "", errors.New("denied")
		}
		return h.Credential, nil
	}, ServeStream: func(_ context.Context, _ streamauth.Header, c net.Conn) error { _, err := io.Copy(c, c); return err }, ServeTransfer: func(context.Context, net.Conn) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	server, err := serverAuthority.Listen(dm.Regions[1])
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = serverOwner.Listen(ctx, dm.Regions[1], func(ctx context.Context, session *native.Session) error {
			acceptedSessions.Add(1)
			return apps.Serve(ctx, session)
		})
	}()
	defer func() { cancel(); serverOwner.Close(); <-done; apps.Wait() }()
	session, err := clientOwner.Dial(ctx, server.Address(), "machine_test", peerquic.ClassInteractive)
	if err != nil {
		t.Fatal(err)
	}
	rawOpen := func(id, credential, resource string) (net.Conn, error) {
		h, e := streamauth.New(id, "terminal", id, credential, time.Now().Add(time.Minute), 1<<20)
		if e != nil {
			t.Fatal(e)
		}
		return session.OpenAuthorized(ctx, h, resource, "terminal")
	}
	deny := func(id, credential, resource string) {
		t.Helper()
		c, e := rawOpen(id, credential, resource)
		if c != nil {
			c.Close()
		}
		var refusal *native.AdmissionRefusal
		if !errors.As(e, &refusal) || refusal.Code != native.AdmissionDenied {
			t.Error("admission did not return a typed permanent refusal")
		}
	}
	open := func(id, credential, resource string) net.Conn {
		t.Helper()
		c, e := rawOpen(id, credential, resource)
		if e != nil {
			t.Fatal(e)
		}
		c.SetDeadline(time.Now().Add(5 * time.Second))
		return c
	}
	echo := func(c net.Conn) {
		t.Helper()
		if e := c.SetDeadline(time.Now().Add(3 * time.Second)); e != nil {
			t.Fatal(e)
		}
		if _, e := c.Write([]byte("x")); e != nil {
			t.Fatal(e)
		}
		var b [1]byte
		if _, e := io.ReadFull(c, b[:]); e != nil || b[0] != 'x' {
			t.Fatalf("echo failed: %v", e)
		}
	}
	existing := open("existing", "grant_test", "grant_test")
	defer existing.Close()
	echo(existing)
	// A signed path refresh must not discard keys of this admitted QUIC peer.
	// Drop new WireGuard initiations, as the r12 underlay did after its refusal;
	// application admission on the existing connection must still finish.
	filter.blockHandshakes.Store(true)
	echo(existing)
	clientConfig.Generation++
	clientConfig.Peers[0].Endpoints = []string{"192.0.2.10:41000"}
	applyTestConfiguration(t, clientAuthority, signerPrivate, clientConfig)
	refreshedHeader, err := streamauth.New("refreshed", "terminal", "refreshed", "grant_test", time.Now().Add(time.Minute), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	admissionCtx, cancelAdmission := context.WithTimeout(ctx, time.Second)
	refreshed, admissionErr := session.OpenAuthorized(admissionCtx, refreshedHeader, "grant_test", "terminal")
	cancelAdmission()
	filter.blockHandshakes.Store(false)
	if admissionErr != nil {
		t.Fatalf("contact refresh blocked admission on the established QUIC connection: %v", admissionErr)
	}
	echo(refreshed)
	refreshed.Close()
	echo(existing)
	deny("bad", "invalid", "grant_test")
	var b [1]byte
	starting := open("starting", "starting", "grant_test")
	echo(starting)
	starting.Close()
	if temporaryCalls.Load() < 2 || acceptedSessions.Load() != 1 {
		t.Fatal("temporary admission refusal did not recover on the same QUIC connection")
	}
	neverHeader, e := streamauth.New("never", "terminal", "never", "never-ready", time.Now().Add(time.Minute), 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	// Long enough for the first refusal to come back over DERP on a slow runner (Windows CI took >500 ms).
	neverCtx, cancelNever := context.WithTimeout(ctx, 3*time.Second)
	_, neverErr := session.OpenAuthorized(neverCtx, neverHeader, "grant_test", "terminal")
	cancelNever()
	// A host that keeps refusing until the deadline is named as such, not as a bare timeout (G-47).
	if !errors.Is(neverErr, context.DeadlineExceeded) || !strings.Contains(fmt.Sprint(neverErr), "host refused") {
		t.Fatalf("an admission the host kept refusing ended with %v", neverErr)
	}
	blockedHeader, e := streamauth.New("blocked", "terminal", "blocked", "blocked", time.Now().Add(time.Minute), 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	blockedCtx, cancelBlocked := context.WithCancel(ctx)
	defer cancelBlocked()
	type openResult struct {
		conn net.Conn
		err  error
	}
	blockedDone := make(chan openResult, 1)
	go func() {
		c, e := session.OpenAuthorized(blockedCtx, blockedHeader, "grant_test", "terminal")
		blockedDone <- openResult{c, e}
	}()
	select {
	case <-blockedStarted:
	case <-ctx.Done():
		t.Fatal("blocked authorization never reached target")
	}
	cancelBlocked()
	select {
	case result := <-blockedDone:
		if result.conn != nil {
			result.conn.Close()
		}
		releaseBlocked()
		if !errors.Is(result.err, context.Canceled) {
			t.Fatal("pending admission did not preserve caller cancellation")
		}
	case <-time.After(time.Second):
		releaseBlocked()
		t.Fatal("pending admission did not cancel promptly")
	}
	echo(existing)
	if acceptedSessions.Load() != 1 {
		t.Fatal("cancelling admission replaced the QUIC connection")
	}

	if refreshes.Load() != 0 {
		t.Fatal("invalid credential triggered refresh")
	}
	echo(existing)
	fresh := open("fresh", "grant_new", "grant_new")
	defer fresh.Close()
	echo(fresh)
	if refreshes.Load() != 1 {
		t.Fatalf("refreshes=%d", refreshes.Load())
	}
	// A valid credential whose scope never arrives is denied after the catch-up window, with more than one refresh;
	// a refresh that fails denies at once with one.
	for _, mode := range []int32{0, 1, 2} {
		refreshMode.Store(mode)
		before := refreshes.Load()
		deny("denied", "not_in_current_scope", "grant_test")
		echo(existing)
		if got := refreshes.Load() - before; mode == 0 && got < 2 || mode != 0 && got != 1 {
			t.Fatalf("mode %d: refresh attempts=%d", mode, got)
		}
	}
	// F21-164: the first refresh answers before the server's signed state holds the operation it just issued; the host
	// reads its own write on the next refresh and admits instead of denying for good.
	clientConfig.Generation++
	laggedScope := clientConfig.Peers[0].Scopes[0]
	laggedScope.ResourceID = "grant_lagged"
	clientConfig.Peers[0].Scopes = append(clientConfig.Peers[0].Scopes, laggedScope)
	applyTestConfiguration(t, clientAuthority, signerPrivate, clientConfig)
	refreshMode.Store(3)
	lagUntil.Store(refreshes.Load() + 1)
	lagged := open("lagged", "grant_lagged", "grant_lagged")
	echo(lagged)
	lagged.Close()
	// The same on the dialing end: the host already holds grant_client_lag, the client's own signed state gets it only on
	// its second refresh; the client reads its own write instead of refusing the dial.
	serverConfig.Generation++
	hostScope := serverConfig.Peers[0].Scopes[0]
	hostScope.ResourceID = "grant_client_lag"
	serverConfig.Peers[0].Scopes = append(serverConfig.Peers[0].Scopes, hostScope)
	applyTestConfiguration(t, serverAuthority, signerPrivate, serverConfig)
	clientAdds.Store(clientRefreshes.Load() + 2)
	clientLag := open("client_lag", "grant_client_lag", "grant_client_lag")
	echo(clientLag)
	clientLag.Close()
	echo(existing)
	// Invalid or incomplete admission belongs to that stream, not every
	// authorized application already sharing its QUIC connection.
	for _, kind := range []string{"expired", "malformed", "unknown_consumer", "incomplete"} {
		h, e := streamauth.New("bad_header", "terminal", "bad_header", "grant_test", time.Now().Add(time.Minute), 1<<20)
		if e != nil {
			t.Fatal(e)
		}
		if kind == "expired" {
			h.DeadlineUnix = time.Now().Add(-time.Second).Unix()
		}
		if kind == "unknown_consumer" {
			h.Consumer = "unsupported"
		}
		encoded, e := json.Marshal(h)
		if e != nil {
			t.Fatal(e)
		}
		if kind == "malformed" {
			encoded = []byte("not-json-frame")
		}
		length := len(encoded)
		if kind == "incomplete" {
			length += 10
		}
		raw, e := session.Open(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if e = raw.SetDeadline(time.Now().Add(12 * time.Second)); e != nil {
			t.Fatal(e)
		}
		var size [4]byte
		binary.BigEndian.PutUint32(size[:], uint32(length))
		if _, e = raw.Write(append(size[:], encoded...)); e != nil {
			t.Fatal(e)
		}
		_, readErr := raw.Read(b[:])
		raw.Close()
		if readErr == nil {
			t.Fatalf("%s header accepted", kind)
		}
		if timeout, ok := readErr.(net.Error); ok && timeout.Timeout() {
			t.Fatalf("%s header admission was not bounded", kind)
		}
		echo(existing)
	}
	// Ending one operation must revoke its stream without dropping another
	// still-authorized operation sharing the same native peer connection.
	serverConfig.Generation++
	serverConfig.Peers[0].Scopes = serverConfig.Peers[0].Scopes[:1]
	applyTestConfiguration(t, serverAuthority, signerPrivate, serverConfig)
	if err := existing.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	echo(existing)
	if err := fresh.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.Read(b[:]); err == nil {
		t.Fatal("withdrawn operation retained its stream")
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("withdrawn stream was not actively closed")
	}
}
