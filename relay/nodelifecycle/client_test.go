package nodelifecycle

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/relayshare"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	"tailscale.com/types/key"
)

func TestNativeRelayLifecycleRevokesConnectedCarrier(t *testing.T) {
	credential := strings.Repeat("test", 16)
	var revoke atomic.Bool
	var demandSeen atomic.Pointer[map[string]relayshare.Demand] // the last account_demand an observation carried
	var storedMu sync.Mutex
	var stored []derpquic.AuthoritySubject
	// The grant's generation; a revocation's min_generation is the next one.
	var account, endpoint string
	subjectGeneration := uint64(1)
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+credential {
			http.Error(w, "denied", http.StatusUnauthorized)
			return
		}
		var in struct {
			NodeID             string                       `json:"node_id"`
			ExpectedGeneration uint64                       `json:"expected_generation"`
			Generation         uint64                       `json:"node_generation"`
			Epoch              string                       `json:"process_epoch"`
			Subjects           []derpquic.AuthoritySubject  `json:"subjects"`
			AccountDemand      map[string]relayshare.Demand `json:"account_demand"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			http.Error(w, "invalid", 400)
			return
		}
		if len(in.AccountDemand) > 0 {
			demandSeen.Store(&in.AccountDemand)
		}
		gen := in.Generation
		if r.URL.Path == "/v1/relay/nodes/start" {
			gen = in.ExpectedGeneration + 1
		}
		out := Lease{NodeID: in.NodeID, Generation: gen, ProcessEpoch: in.Epoch, ExpiresAt: time.Now().Add(10 * time.Second).Unix(), Revocations: []Revocation{}}
		// Like the control plane, keep the last full subjects list: a steady node sends only its digest.
		storedMu.Lock()
		if in.Subjects != nil {
			stored = in.Subjects
		}
		subjects := stored
		storedMu.Unlock()
		if revoke.Load() {
			for _, subject := range subjects {
				out.Revocations = append(out.Revocations, Revocation{subject.AccountID, subject.EndpointID, subjectGeneration + 1})
			}
		}
		json.NewEncoder(w).Encode(out)
	}))
	defer api.Close()
	cfg := Config{URL: api.URL, HTTP: api.Client(), Credential: credential, NodeID: "relay", ExpectedGeneration: 1, StatePath: filepath.Join(t.TempDir(), "state")}
	account, endpoint = "account", "endpoint"
	if path := os.Getenv("PAPERBOAT_RELAY_LIFECYCLE_FIXTURE"); path != "" {
		var fixture struct {
			URL, Credential, NodeID, AccountID, EndpointID string
			Generation, SubjectGeneration                  uint64
			CA                                             []byte
		}
		raw, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(raw, &fixture) != nil {
			t.Fatal("cannot read lifecycle fixture")
		}
		cert, err := x509.ParseCertificate(fixture.CA)
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		roots.AddCert(cert)
		cfg.URL, cfg.Credential, cfg.NodeID, cfg.ExpectedGeneration = fixture.URL, fixture.Credential, fixture.NodeID, fixture.Generation
		cfg.HTTP = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}, Timeout: 5 * time.Second}
		defer cfg.HTTP.CloseIdleConnections()
		account, endpoint, subjectGeneration = fixture.AccountID, fixture.EndpointID, fixture.SubjectGeneration
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	lease, err := c.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pub, private, _ := ed25519.GenerateKey(rand.Reader)
	server, err := derpquic.NewServer(derpquic.Verifier{Issuer: "test", NodeID: cfg.NodeID, NodeGeneration: lease.Generation, ProcessEpoch: lease.ProcessEpoch, Keys: map[string]ed25519.PublicKey{"test": pub}})
	if err != nil {
		t.Fatal(err)
	}
	socket, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, socket, api.TLS.Clone()) }()
	defer func() { cancel(); server.Close(); <-done; server.Wait() }()
	for !server.Ready() {
		select {
		case <-ctx.Done():
			t.Fatal("relay not ready")
		case <-time.After(time.Millisecond):
		}
	}
	clientPublic, clientPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	clientDER, err := x509.CreateCertificate(rand.Reader, template, template, clientPublic, clientPrivate)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{clientDER}, PrivateKey: clientPrivate}
	fingerprint := sha256.Sum256(cert.Certificate[0])
	now := time.Now().Unix()
	grant := derpquic.Grant{RelayGrant: peernetwork.RelayGrant{Version: 1, Issuer: "test", Audience: "paperboat-relay", IssuedAt: now, ExpiresAt: now + 10, Generation: subjectGeneration, AccountID: account, EndpointID: endpoint, WireGuardPublicKey: derpquic.KeyString(key.NewNode().Public()), CertificateFingerprint: hex.EncodeToString(fingerprint[:]), NodeID: cfg.NodeID, NodeGeneration: lease.Generation, ProcessEpoch: lease.ProcessEpoch}}
	grant.QUICPublicKey = base64.RawURLEncoding.EncodeToString(clientPublic)
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"EdDSA","typ":"paperboat-relay-grant+jwt","kid":"test"}`))
	body, _ := json.Marshal(grant)
	unsigned := header + "." + base64.RawURLEncoding.EncodeToString(body)
	token := unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, []byte(unsigned)))
	tlsConfig := api.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	tlsConfig.ServerName = "127.0.0.1"
	tlsConfig.Certificates = []tls.Certificate{cert}
	carrier := derpquic.NewClient(derpquic.ClientConfig{Address: socket.LocalAddr().String(), TLS: tlsConfig, Credential: func(context.Context) (string, error) { return token, nil }})
	defer carrier.Close()
	if err = carrier.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if err = c.Observe(ctx, server, false); err != nil {
		t.Fatal(err)
	}
	if len(server.AuthoritySubjects()) != 1 {
		t.Fatal("admission metadata absent")
	}
	if err = carrier.Ping(ctx); err != nil {
		t.Fatal("ordinary observation broke carrier")
	}
	revoke.Store(true)
	if cfg.URL != api.URL {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL+"/test/native-relay/revoke", nil)
		req.Header.Set("Authorization", "Bearer "+cfg.Credential)
		resp, err := cfg.HTTP.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 204 {
			t.Fatal("real authority revocation failed")
		}
	}
	if err = c.Observe(ctx, server, false); err != nil {
		t.Fatal(err)
	}
	// The second observation reports what the connected account offered since the first opened the window (the control plane divides
	// the account's speed among its relays by it): the account is listed, with a non-negative rate.
	if seen := demandSeen.Load(); seen == nil {
		t.Fatal("the observation carried no account demand")
	} else if d, listed := (*seen)[account]; !listed || d.Offered < 0 || d.Held < 0 {
		t.Fatalf("account demand = %v, want the connected account %q listed", *seen, account)
	}
	deadline := time.Now().Add(time.Second)
	for server.Snapshot().Connections != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if server.Snapshot().Connections != 0 {
		t.Fatal("revocation did not close carrier")
	}
	replayed := derpquic.NewClient(derpquic.ClientConfig{Address: socket.LocalAddr().String(), TLS: tlsConfig, Credential: func(context.Context) (string, error) { return token, nil }})
	defer replayed.Close()
	if err = replayed.Connect(ctx); err == nil {
		t.Fatal("revoked grant readmitted")
	}
	// A lease that ran out is renewed, not a reason to stop: only an explicit refusal fences the relay (F21-01,
	// TestRelayKeepsServingWhileControlDoesNotAnswer).
	c.lease.ExpiresAt = time.Now().Unix()
	running, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	if err = c.Run(running, server); !errors.Is(err, context.DeadlineExceeded) || server.Snapshot().Draining || c.leaseExpiry() <= time.Now().Unix() {
		t.Fatalf("an expired lease: err %v, draining %v; want the relay serving with a renewed lease", err, server.Snapshot().Draining)
	}
}

func TestControlTraceFailureThenRecovery(t *testing.T) {
	var calls int
	var outcomes []string
	const reference = "support_01234567-89ab-4def-8123-456789abcdef"
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("sentry-trace") == "" || r.Header.Get("Support-Reference") != reference || r.Header.Get("baggage") != "" || r.Header.Get("traceparent") != "" {
			t.Fatalf("trace headers=%v", r.Header)
		}
		if calls == 1 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(Lease{NodeID: "relay", Generation: 2, ProcessEpoch: "epoch", ExpiresAt: time.Now().Add(10 * time.Second).Unix()})
	}))
	defer api.Close()
	client, err := New(Config{URL: api.URL, HTTP: api.Client(), Credential: strings.Repeat("test", 16), NodeID: "relay", ExpectedGeneration: 1, StatePath: filepath.Join(t.TempDir(), "state"), ControlTrace: func(_ context.Context, operation string) (string, string, func(string, string)) {
		if operation != "dependency_health" {
			t.Fatalf("operation=%s", operation)
		}
		return "0123456789abcdef0123456789abcdef-0123456789abcdef-1", reference, func(outcome, code string) { outcomes = append(outcomes, outcome+":"+code) }
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.post(context.Background(), "/v1/relay/nodes/observe", map[string]any{}); !errors.Is(err, ErrControl) {
		t.Fatalf("failure=%v", err)
	}
	if _, err = client.post(context.Background(), "/v1/relay/nodes/observe", map[string]any{}); err != nil {
		t.Fatalf("recovery=%v", err)
	}
	if got := strings.Join(outcomes, ","); got != "failed:unavailable,success:ok" {
		t.Fatalf("outcomes=%s", got)
	}
}

func TestControlCorrelationPropagatesWithoutTrace(t *testing.T) {
	const reference = "support_fedcba98-7654-4a32-8fed-cba987654321"
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Support-Reference") != reference || r.Header.Get("sentry-trace") != "" {
			t.Fatalf("correlation headers=%v", r.Header)
		}
		_ = json.NewEncoder(w).Encode(Lease{NodeID: "relay", Generation: 2, ProcessEpoch: "epoch", ExpiresAt: time.Now().Add(10 * time.Second).Unix()})
	}))
	defer api.Close()
	client, err := New(Config{URL: api.URL, HTTP: api.Client(), Credential: strings.Repeat("test", 16), NodeID: "relay", ExpectedGeneration: 1, StatePath: filepath.Join(t.TempDir(), "state"), ControlTrace: func(context.Context, string) (string, string, func(string, string)) {
		return "", reference, func(string, string) {}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.post(context.Background(), "/v1/relay/nodes/observe", map[string]any{}); err != nil {
		t.Fatal(err)
	}
}

func TestNativeRelayStartupStateRetryAndExclusiveOwner(t *testing.T) {
	var calls int
	var epoch string
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			NodeID     string `json:"node_id"`
			Generation uint64 `json:"expected_generation"`
			Epoch      string `json:"process_epoch"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		calls++
		if calls == 1 {
			epoch = in.Epoch
			http.Error(w, "lost response", http.StatusServiceUnavailable)
			return
		}
		if in.Epoch != epoch {
			t.Error("startup retry changed epoch")
		}
		json.NewEncoder(w).Encode(Lease{NodeID: in.NodeID, Generation: in.Generation + 1, ProcessEpoch: in.Epoch, ExpiresAt: time.Now().Add(10 * time.Second).Unix(), Revocations: []Revocation{}})
	}))
	defer api.Close()
	cfg := Config{URL: api.URL, HTTP: api.Client(), Credential: strings.Repeat("test", 16), NodeID: "relay", ExpectedGeneration: 1, StatePath: filepath.Join(t.TempDir(), "state")}
	first, _ := New(cfg)
	defer first.Close()
	if _, err := first.Start(context.Background()); err == nil {
		t.Fatal("failed control accepted")
	}
	second, _ := New(cfg)
	defer second.Close()
	if _, err := second.Start(context.Background()); err == nil {
		t.Fatal("duplicate process owner accepted")
	}
	first.Close()
	if _, err := second.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestNativeRelayControlRejectionFailsImmediately(t *testing.T) {
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "fenced", http.StatusConflict) }))
	defer api.Close()
	c, err := New(Config{URL: api.URL, HTTP: api.Client(), Credential: strings.Repeat("test", 16), NodeID: "relay", ExpectedGeneration: 1, StatePath: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	c.lease = Lease{NodeID: "relay", Generation: 1, ProcessEpoch: "epoch", ExpiresAt: time.Now().Add(10 * time.Second).Unix()}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	server, err := derpquic.NewServer(derpquic.Verifier{Issuer: "test", NodeID: "relay", NodeGeneration: 1, ProcessEpoch: "epoch", Keys: map[string]ed25519.PublicKey{"test": pub}})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err = c.Run(ctx, server); !errors.Is(err, ErrFenced) || !server.Snapshot().Draining {
		t.Fatal("fenced node retained control lease")
	}
}

func TestControlFailurePreservesCauseStatusAndRecovery(t *testing.T) {
	const reference = "support_01234567-89ab-4def-8123-456789abcdef"
	calls := 0
	var observed []error
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Support-Reference") != reference {
			t.Error("request reference lost")
		}
		if calls == 1 {
			http.Error(w, "PRIVATE_RESPONSE", http.StatusServiceUnavailable)
			return
		}
		if calls == 2 {
			http.Error(w, "PRIVATE_RESPONSE", http.StatusConflict)
			return
		}
		if calls == 3 {
			http.Error(w, `{"code":"update_required"}`, http.StatusUpgradeRequired)
			return
		}
		_ = json.NewEncoder(w).Encode(Lease{NodeID: "relay", Generation: 2, ProcessEpoch: "epoch", ExpiresAt: time.Now().Add(10 * time.Second).Unix()})
	}))
	defer api.Close()
	c, err := New(Config{URL: api.URL, HTTP: api.Client(), Credential: strings.Repeat("test", 16), NodeID: "relay", ExpectedGeneration: 1, StatePath: filepath.Join(t.TempDir(), "state"), ControlTrace: func(context.Context, string) (string, string, func(string, string)) {
		return "", reference, func(outcome, code string) {
			if outcome != "success" && code != "control_request_failed" {
				t.Error("typed attempt emitted generic duplicate")
			}
		}
	}, ControlFailure: func(_ context.Context, ref string, err error) {
		if ref != reference {
			t.Error("fault reference differs")
		}
		observed = append(observed, err)
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{503, 409, 426} {
		_, err = c.post(context.Background(), "/v1/relay/nodes/observe", struct{}{})
		var failure *RequestFailure
		if !errors.As(err, &failure) || failure.Status != status || strings.Contains(err.Error(), "PRIVATE") {
			t.Fatalf("status cause=%v", err)
		}
		if status == 409 && !errors.Is(err, ErrFenced) || status == 503 && !errors.Is(err, ErrControl) {
			t.Fatal("authority decision lost")
		}
		// Below the update floor: keep serving (not fenced), told to update.
		if status == 426 && (errors.Is(err, ErrFenced) || !errors.Is(err, ErrUpdateRequired)) {
			t.Fatalf("426 = %v, want update required and not fenced", err)
		}
	}
	if _, err = c.post(context.Background(), "/v1/relay/nodes/observe", struct{}{}); err != nil || len(observed) != 3 {
		t.Fatalf("recovery=%v faults=%d", err, len(observed))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = c.post(ctx, "/v1/relay/nodes/observe", struct{}{}); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrControl) {
		t.Fatalf("cancellation cause lost: %v", err)
	}
	original := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	wrapped := failure(original, 0, false)
	var operation *net.OpError
	if !errors.Is(wrapped, syscall.ECONNREFUSED) || !errors.As(wrapped, &operation) || operation != original {
		t.Fatal("original transport cause lost")
	}
}

// A field the control plane adds to the lease later must not fence the relay; trailing data still does.
func TestLeaseIgnoresUnknownFieldsAndRejectsTrailingData(t *testing.T) {
	for _, tc := range []struct {
		name, suffix string
		ok           bool
	}{{"unknown field", `,"future_field":{"x":1}}`, true}, {"trailing data", `}{}`, false}} {
		t.Run(tc.name, func(t *testing.T) {
			api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var in struct {
					NodeID     string `json:"node_id"`
					Generation uint64 `json:"expected_generation"`
					Epoch      string `json:"process_epoch"`
				}
				_ = json.NewDecoder(r.Body).Decode(&in)
				raw, _ := json.Marshal(Lease{NodeID: in.NodeID, Generation: in.Generation + 1, ProcessEpoch: in.Epoch, ExpiresAt: time.Now().Add(10 * time.Second).Unix(), Revocations: []Revocation{}})
				_, _ = w.Write(append(raw[:len(raw)-1], tc.suffix...))
			}))
			defer api.Close()
			client, err := New(Config{URL: api.URL, HTTP: api.Client(), Credential: strings.Repeat("test", 16), NodeID: "relay", ExpectedGeneration: 1, StatePath: filepath.Join(t.TempDir(), "state")})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if _, err := client.Start(context.Background()); (err == nil) != tc.ok {
				t.Fatalf("start error = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestRelayStartAcceptsLargeLease(t *testing.T) {
	const count = 4097
	speeds := make([]AccountSpeed, count)
	for i := range speeds {
		speeds[i] = AccountSpeed{Account: fmt.Sprintf("account_%04d_%s", i, strings.Repeat("a", 40)), Mbit: 5}
	}
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Epoch string `json:"process_epoch"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := json.NewEncoder(w).Encode(Lease{NodeID: "relay", Generation: 2, ProcessEpoch: in.Epoch,
			ExpiresAt: time.Now().Add(10 * time.Second).Unix(), AccountMbit: 10, AccountSpeeds: speeds}); err != nil {
			t.Error(err)
		}
	}))
	defer api.Close()
	client, err := New(Config{URL: api.URL, HTTP: api.Client(), Credential: strings.Repeat("test", 16),
		NodeID: "relay", ExpectedGeneration: 1, StatePath: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	lease, err := client.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(lease.AccountSpeeds) != count || lease.AccountSpeeds[count-1] != speeds[count-1] {
		t.Fatal("relay did not receive the complete lease")
	}
}

func TestControlRequestsCarryPaperboatUserAgent(t *testing.T) {
	var got string
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.UserAgent()
		_ = json.NewEncoder(w).Encode(Lease{NodeID: "relay", Generation: 2, ProcessEpoch: "epoch", ExpiresAt: time.Now().Add(10 * time.Second).Unix()})
	}))
	defer api.Close()
	client, err := New(Config{URL: api.URL, HTTP: api.Client(), Credential: strings.Repeat("test", 16), NodeID: "relay", Version: "1.2.3", ExpectedGeneration: 1, StatePath: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.post(context.Background(), "/v1/relay/nodes/observe", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if got != "paperboat/1.2.3" {
		t.Fatalf("User-Agent=%q, want paperboat/1.2.3", got)
	}
}

// A proxy's 502 while the server is down is not the server's answer, so the relay reports it (reporting.ControlFailure).
func TestRequestFailureKnowsWhoAnswered(t *testing.T) {
	for id, server := range map[string]bool{"req_1": true, "": false} {
		api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if id != "" {
				w.Header().Set("Request-Id", id)
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		c, err := New(Config{URL: api.URL, HTTP: api.Client(), Credential: strings.Repeat("test", 16), NodeID: "relay", ExpectedGeneration: 1, StatePath: filepath.Join(t.TempDir(), "state")})
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.post(context.Background(), "/v1/relay/nodes/observe", struct{}{})
		api.Close()
		var failure *RequestFailure
		if !errors.As(err, &failure) || failure.Status != http.StatusBadGateway || failure.DiagnosticAnswered() != server {
			t.Errorf("request id %q: %+v", id, failure)
		}
	}
}
