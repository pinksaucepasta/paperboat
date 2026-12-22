package derpquic

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"go4.org/mem"
	"tailscale.com/types/key"
)

func TestRelayGenerationsKeepTheServingRootAndShareItsRevocation(t *testing.T) {
	f := newFixture(t)
	server, address, _ := f.start("127.0.0.1:0")
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	certA, certB := certificate(t), certificate(t)
	a, b := f.grant(ka, certA, "client"), f.grant(kb, certB, "machine")
	pairScopes(&a, &b)
	open := func(cert tls.Certificate, grant Grant, namespace [32]byte) *Client {
		client := NewClient(ClientConfig{Address: address, Namespace: namespace, GenerationDisco: key.NewDisco().Public(), TLS: &tls.Config{RootCAs: f.roots, ServerName: "localhost", Certificates: []tls.Certificate{cert}}, Credential: func(context.Context) (string, error) { return f.token(grant), nil }})
		t.Cleanup(func() { client.Close() })
		connect(t, client)
		return client
	}
	oldA, oldB := open(certA, a, [32]byte{}), open(certB, b, [32]byte{})
	if err := oldA.Send(kb, []byte("before")); err != nil {
		t.Fatal(err)
	}
	receive(t, oldB, ka, []byte("before"))
	namespace := sha256.Sum256([]byte("machine-signed-generation-certificate"))
	newA, newB := open(certA, a, namespace), open(certB, b, namespace)
	for _, pair := range [][2]*Client{{oldA, oldB}, {newA, newB}} {
		if err := pair[0].Send(kb, []byte("independent")); err != nil {
			t.Fatal(err)
		}
		receive(t, pair[1], ka, []byte("independent"))
	}
	if len(server.AuthoritySubjects()) != 2 {
		t.Fatal("transport generations created additional authority identities")
	}
	// A generation without a matching receiver must never fall through to
	// the primary carrier merely because its root key is authorized.
	isolated := open(certA, a, sha256.Sum256([]byte("other-generation")))
	dropped := server.Snapshot().Dropped
	if err := isolated.SendControl(kb, []byte("isolated")); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return server.Snapshot().Dropped > dropped })
	if err := server.Revoke(b.AccountID, b.EndpointID, 2); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return server.Snapshot().Connections == 3 })
	if err := oldA.Send(kb, []byte("revoked")); err != nil {
		t.Fatal(err)
	}
	if err := newA.Send(kb, []byte("revoked")); err != nil {
		t.Fatal(err)
	}
}

// A blocked UDP path must retain the primary connection while the delegated
// generation uses the same relay authority over HTTPS instead.
func TestRelayGenerationMixedQUICWSS(t *testing.T) {
	f := newFixture(t)
	server, address, _ := f.start("127.0.0.1:0")
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	ca, cb := certificate(t), certificate(t)
	a, b := f.grant(ka, ca, "client"), f.grant(kb, cb, "machine")
	pairScopes(&a, &b)
	primaryA, primaryB := f.client(address, ca, a), f.client(address, cb, b)
	connect(t, primaryA)
	connect(t, primaryB)
	namespace := sha256.Sum256([]byte("delegated-certificate"))
	client := NewClient(ClientConfig{Address: address, Namespace: namespace, GenerationDisco: key.NewDisco().Public(), TLS: &tls.Config{RootCAs: f.roots, ServerName: "localhost", Certificates: []tls.Certificate{ca}}, Credential: func(context.Context) (string, error) { return f.token(a), nil }})
	t.Cleanup(func() { client.Close() })
	connect(t, client)
	proxy, connects := connectProxy(t)
	fallback, _ := f.wss(server, cb, b, func(*http.Request) (*url.URL, error) { return proxy, nil })
	fallback.config.Namespace = namespace
	fallback.config.GenerationDisco = key.NewDisco().Public()
	connectWSS(t, fallback)
	if connects.Load() != 1 {
		t.Fatal("generation did not use the HTTPS proxy")
	}
	if err := client.Send(kb, []byte("delegated")); err != nil {
		t.Fatal(err)
	}
	receiveWSS(t, fallback, ka, []byte("delegated"))
	if err := fallback.Send(ka, []byte("reply")); err != nil {
		t.Fatal(err)
	}
	receive(t, client, kb, []byte("reply"))
	if err := primaryA.Send(kb, []byte("serving")); err != nil {
		t.Fatal(err)
	}
	receive(t, primaryB, ka, []byte("serving"))
	if err := server.Revoke(b.AccountID, b.EndpointID, 2); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return server.Snapshot().Connections == 2 })
}

func TestCachedMultipartGrantAdmitsGenerationWithoutNarrowingServingAuthority(t *testing.T) {
	f := newFixture(t)
	server, address, _ := f.start("127.0.0.1:0")
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	ca, cb := certificate(t), certificate(t)
	a, b := f.grant(ka, ca, "client"), f.grant(kb, cb, "machine")
	pairScopes(&a, &b)
	extra := a.Memberships[0]
	extra.ResourceID, extra.Capability = "extra_files", "file_transfer"
	second := a
	second.Memberships = []Scope{extra}
	credential := f.token(a) + "\n" + f.token(second)
	open := func(namespace [32]byte) *Client {
		var calls atomic.Int32
		c := NewClient(ClientConfig{Address: address, Namespace: namespace, GenerationDisco: key.NewDisco().Public(), TLS: &tls.Config{RootCAs: f.roots, ServerName: "localhost", Certificates: []tls.Certificate{ca}}, Credential: func(context.Context) (string, error) {
			if calls.Add(1) > 1 {
				return "", context.DeadlineExceeded
			}
			return credential, nil
		}})
		t.Cleanup(func() { c.Close() })
		connect(t, c)
		return c
	}
	oldA := open([32]byte{})
	eventually(t, func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return server.peers[ka] != nil && slices.Contains(server.peers[ka].grant.Memberships, extra)
	})
	oldB := f.client(address, cb, b)
	connect(t, oldB)
	if err := oldA.Send(kb, []byte("serving")); err != nil {
		t.Fatal(err)
	}
	receive(t, oldB, ka, []byte("serving"))
	namespace := sha256.Sum256([]byte("cached-multipart-generation"))
	nextA := open(namespace)
	nextB := NewClient(ClientConfig{Address: address, Namespace: namespace, GenerationDisco: key.NewDisco().Public(), TLS: &tls.Config{RootCAs: f.roots, ServerName: "localhost", Certificates: []tls.Certificate{cb}}, Credential: func(context.Context) (string, error) { return f.token(b), nil }})
	t.Cleanup(func() { nextB.Close() })
	connect(t, nextB)
	for _, pair := range [][2]*Client{{oldA, oldB}, {nextA, nextB}} {
		if err := pair[0].Send(kb, []byte("still-authorized")); err != nil {
			t.Fatal(err)
		}
		receive(t, pair[1], ka, []byte("still-authorized"))
	}
	// The same cached credential must survive QUIC-to-HTTPS fallback. A bad
	// later part must not publish even the otherwise valid first part.
	fallback, _ := f.wss(server, ca, a, nil)
	fallback.config.Namespace, fallback.config.GenerationDisco = namespace, key.NewDisco().Public()
	fallback.config.Credential = func(context.Context) (string, error) { return credential, nil }
	connectWSS(t, fallback)
	if err := fallback.Send(kb, []byte("fallback")); err != nil {
		t.Fatal(err)
	}
	receive(t, nextB, ka, []byte("fallback"))
	bad := NewClient(ClientConfig{Address: address, Namespace: sha256.Sum256([]byte("invalid-multipart")), GenerationDisco: key.NewDisco().Public(), TLS: &tls.Config{RootCAs: f.roots, ServerName: "localhost", Certificates: []tls.Certificate{ca}}, Credential: func(context.Context) (string, error) { return f.token(a) + "\nnot-a-signed-grant", nil }})
	defer bad.Close()
	if err := bad.Connect(t.Context()); !errors.Is(err, ErrAdmission) {
		t.Fatal("invalid later grant part was not refused", err)
	}
	if err := oldA.Send(kb, []byte("unchanged")); err != nil {
		t.Fatal(err)
	}
	receive(t, oldB, ka, []byte("unchanged"))
	if len(server.AuthoritySubjects()) != 2 {
		t.Fatal("multipart generation changed machine authority subjects")
	}
}

// a test VM run3b/run8: a staged carrier refreshes its own copy of the machine's
// grant. Same generation and authority, newer issue time, so a different
// signature. The relay must admit it beside the serving generation; a
// same-generation grant with different authority stays refused.
func TestRelayGenerationAdmitsReissuedGrantOfSameAuthority(t *testing.T) {
	f := newFixture(t)
	_, address, _ := f.start("127.0.0.1:0")
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	certA, certB := certificate(t), certificate(t)
	a, b := f.grant(ka, certA, "client"), f.grant(kb, certB, "machine")
	pairScopes(&a, &b)
	dial := func(cert tls.Certificate, grant Grant, namespace [32]byte) (*Client, error) {
		client := NewClient(ClientConfig{Address: address, Namespace: namespace, GenerationDisco: key.NewDisco().Public(), TLS: &tls.Config{RootCAs: f.roots, ServerName: "localhost", Certificates: []tls.Certificate{cert}}, Credential: func(context.Context) (string, error) { return f.token(grant), nil }})
		t.Cleanup(func() { client.Close() })
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := client.Connect(ctx); err != nil {
			return nil, err
		}
		// Admission is asynchronous to Connect; a refusal closes the connection.
		return client, client.SendControl(ka, []byte("probe"))
	}
	oldA, err := dial(certA, a, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	oldB, err := dial(certB, b, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	_ = oldB
	reissued := b
	reissued.IssuedAt, reissued.ExpiresAt = b.IssuedAt+1, b.ExpiresAt+1
	namespace := sha256.Sum256([]byte("staged-generation"))
	newB, err := dial(certB, reissued, namespace)
	if err != nil {
		t.Fatal("staged generation's reissued grant refused:", err)
	}
	newA, err := dial(certA, a, namespace)
	if err != nil {
		t.Fatal(err)
	}
	if err := newA.Send(kb, []byte("staged")); err != nil {
		t.Fatal(err)
	}
	receive(t, newB, ka, []byte("staged"))
	if err := oldA.Send(kb, []byte("serving")); err != nil {
		t.Fatal(err)
	}
	receive(t, oldB, ka, []byte("serving"))
	widened := b
	widened.IssuedAt = b.IssuedAt + 2
	widened.Memberships = append(slices.Clone(b.Memberships), b.Memberships[0])
	widened.Memberships[1].ResourceID = "widened"
	other, _ := dial(certB, widened, sha256.Sum256([]byte("conflicting-generation")))
	eventually(t, func() bool { return other == nil || other.Send(ka, []byte("x")) != nil })
}

// The disco key of a generation comes from the client unsigned. A low-order one ends that connection only: the relay and
// its other clients go on.
func TestGenerationWithALowOrderDiscoKeyIsRefusedAlone(t *testing.T) {
	f := newFixture(t)
	_, address, _ := f.start("127.0.0.1:0")
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	ca, cb := certificate(t), certificate(t)
	a, b := f.grant(ka, ca, "client"), f.grant(kb, cb, "machine")
	pairScopes(&a, &b)
	namespace := sha256.Sum256([]byte("low-order"))
	open := func(cert tls.Certificate, grant Grant, disco key.DiscoPublic) *Client {
		client := NewClient(ClientConfig{Address: address, Namespace: namespace, GenerationDisco: disco, TLS: &tls.Config{RootCAs: f.roots, ServerName: "localhost", Certificates: []tls.Certificate{cert}}, Credential: func(context.Context) (string, error) { return f.token(grant), nil }})
		t.Cleanup(func() { client.Close() })
		return client
	}
	good := open(cb, b, key.NewDisco().Public())
	connect(t, good)
	lowOrder := [32]byte{1}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := open(ca, a, key.DiscoPublicFromRaw32(mem.B(lowOrder[:]))).Connect(ctx); err == nil {
		t.Fatal("a generation with a low-order disco key was admitted")
	}
	sender := open(ca, a, key.NewDisco().Public())
	connect(t, sender)
	if err := sender.Send(kb, []byte("after")); err != nil {
		t.Fatal(err)
	}
	receive(t, good, ka, []byte("after"))
}

func TestParseKeyRefusesLowOrderKeys(t *testing.T) {
	lowOrder := [32]byte{1}
	if _, err := ParseKey(KeyString(key.NodePublicFromRaw32(mem.B(lowOrder[:])))); !errors.Is(err, ErrAdmission) {
		t.Fatalf("ParseKey of a low-order key = %v, want ErrAdmission", err)
	}
	want := key.NewNode().Public()
	if got, err := ParseKey(KeyString(want)); err != nil || got != want {
		t.Fatalf("ParseKey = %v, %v; want %v", got, err, want)
	}
}
