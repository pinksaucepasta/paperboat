package selfhost

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// parseCode, pinnedClient and the verify* helpers below are test-only copies of the
// deleted production helpers ParseCode, PinnedClient, VerifyInspection and
// VerifyReceipt (relay/selfhost/protocol.go): the live tests use them only as the
// client/signature oracle for the still-live Handler, CreateCode and signing code.
func parseCode(code string) (pin, secret []byte, err error) {
	parts := strings.Split(strings.TrimSpace(code), ".")
	if len(parts) != 3 || parts[0] != "pbh1" {
		return nil, nil, errors.New("invalid self-host code")
	}
	pin, err = encoding.DecodeString(parts[1])
	if err != nil || len(pin) != 32 {
		return nil, nil, errors.New("invalid self-host code")
	}
	secret, err = encoding.DecodeString(parts[2])
	if err != nil || len(secret) != 32 {
		return nil, nil, errors.New("invalid self-host code")
	}
	return
}

// pinnedClient trusts only the bootstrap public key carried in the local code.
func pinnedClient(pin []byte) (*http.Client, error) {
	if len(pin) != 32 {
		return nil, errors.New("invalid TLS public-key pin")
	}
	expected := append([]byte(nil), pin...)
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) != 1 {
			return errors.New("unexpected bootstrap certificate chain")
		}
		cert := cs.PeerCertificates[0]
		sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
		if subtle.ConstantTimeCompare(sum[:], expected) != 1 {
			return errors.New("self-host TLS public-key pin mismatch")
		}
		if time.Now().Before(cert.NotBefore) || time.Now().After(cert.NotAfter) {
			return errors.New("bootstrap certificate expired")
		}
		return nil
	}}, MaxIdleConns: 2, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 10 * time.Second, DisableKeepAlives: true}
	return &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

func verifyInspection(v Inspection) error {
	sig, err := encoding.DecodeString(v.Signature)
	if err != nil {
		return errors.New("invalid installation signature")
	}
	v.Signature = ""
	return verifySigned(v.InstallationKey, v, sig)
}

func verifyReceipt(v Receipt) error {
	sig, err := encoding.DecodeString(v.Signature)
	if err != nil {
		return errors.New("invalid installation signature")
	}
	v.Signature = ""
	return verifySigned(v.InstallationKey, v, sig)
}

func verifySigned(pub string, v any, sig []byte) error {
	key, err := encoding.DecodeString(pub)
	b, _ := json.Marshal(v)
	if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, b, sig) {
		return errors.New("invalid installation signature")
	}
	return nil
}

func testInstallation(t *testing.T, both bool) (string, string, *http.Client, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	c := Config{Name: "native-test", EndpointHost: "127.0.0.1", Listen: "127.0.0.1:18443", Components: []Component{{Capability: "relay", TCPPort: 7274, QUICPort: 7275, Region: "test", FailureDomain: "test-host"}}}
	if both {
		c.Components = append(c.Components, Component{Capability: "tunnel", TCPPort: 7272, QUICPort: 7273, Region: "test", FailureDomain: "test-host"})
	}
	if err := Initialize(dir, c); err != nil {
		t.Fatal(err)
	}
	code, _, _, err := CreateCode(dir)
	if err != nil {
		t.Fatal(err)
	}
	pin, secret, err := parseCode(code)
	if err != nil {
		t.Fatal(err)
	}
	client, err := pinnedClient(pin)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := TLSCertificate(dir)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(Handler(dir, nil, nil))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
	server.StartTLS()
	t.Cleanup(server.Close)
	return dir, encoding.EncodeToString(secret), client, server
}
func post(t *testing.T, client *http.Client, target, secret string, v any) (int, []byte) {
	t.Helper()
	b, _ := json.Marshal(v)
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, body
}
func testClaim(both bool) ClaimRequest {
	r := ClaimRequest{ClaimID: "claim-native", ScopeType: "team", ScopeID: "team-native", ControlURL: "https://control.example.test", JWKS: json.RawMessage(`{"keys":[{"kty":"OKP","crv":"Ed25519","kid":"key-native","x":"dGVzdA"}]}`), Revocations: json.RawMessage(`{"version":1,"revocations":[]}`), Components: []RegisteredComponent{{Capability: "relay", Registration: Registration{InstallationID: "relay-native", NodeID: "relay-node", RuntimeCredential: "runtime-test-credential-12345678901234567890", NodeGeneration: 1}}}}
	if both {
		r.Components = append(r.Components, RegisteredComponent{Capability: "tunnel", Registration: Registration{InstallationID: "tunnel-native", NodeID: "tunnel-node", RuntimeCredential: "runtime-test-credential-09876543210987654321", NodeGeneration: 1, UsageKeyID: "usage-native", EdgePool: "edge-native"}})
	}
	return r
}
func TestActualTLSClaimSingleUseRestartAndRuntimeFiles(t *testing.T) {
	dir, secret, client, server := testInstallation(t, true)
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	status, body := post(t, client, server.URL+"/v1/selfhost/inspect", secret, InspectRequest{Nonce: encoding.EncodeToString(nonce)})
	if status != 200 {
		t.Fatalf("inspect status %d", status)
	}
	var inspection Inspection
	if err := json.Unmarshal(body, &inspection); err != nil {
		t.Fatal(err)
	}
	if err := verifyInspection(inspection); err != nil {
		t.Fatal(err)
	}
	if len(inspection.Components) != 2 || inspection.Components[1].UsagePublicKey == "" || inspection.InfrastructureTLSCertificate == "" {
		t.Fatal("inspection omitted identity")
	}
	inspection.Name = "tampered"
	if verifyInspection(inspection) == nil {
		t.Fatal("accepted altered identity")
	}
	wrong := make([]byte, 32)
	status, _ = post(t, client, server.URL+"/v1/selfhost/claim", encoding.EncodeToString(wrong), testClaim(true))
	if status != 401 {
		t.Fatalf("wrong secret status %d", status)
	}
	status, body = post(t, client, server.URL+"/v1/selfhost/claim", secret, testClaim(true))
	if status != 200 {
		t.Fatalf("claim status %d", status)
	}
	var receipt Receipt
	if err := json.Unmarshal(body, &receipt); err != nil {
		t.Fatal(err)
	}
	if err := verifyReceipt(receipt); err != nil {
		t.Fatal(err)
	}
	if len(receipt.Components) != 2 {
		t.Fatal("claim omitted component")
	}
	for _, name := range []string{"selfhost.json", "tls.key", "relay/runtime.credential", "relay/runtime.args", "tunnel/runtime.credential", "tunnel/deployment.json", "tunnel/usage.key"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("protected file %s unavailable or insecure", name)
		}
	}
	var deployment map[string]any
	b, err := os.ReadFile(filepath.Join(dir, "tunnel", "deployment.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &deployment); err != nil {
		t.Fatal(err)
	}
	if deployment["self_hosted"] != true || deployment["preview_base_domain"] != "" || deployment["public_https_listen_address"] != "127.0.0.1:443" || deployment["carrier_tcp_listen_address"] != "127.0.0.1:7272" {
		t.Fatal("unconfigured tunnel domains were synthesized")
	}
	var relayArgs []string
	if b, err = os.ReadFile(filepath.Join(dir, "relay", "runtime.args")); err != nil || json.Unmarshal(b, &relayArgs) != nil {
		t.Fatal("relay runtime arguments unreadable")
	}
	if !slices.Contains(relayArgs, "-tunnel-listen") || !slices.Contains(relayArgs, "127.0.0.1:7276") {
		t.Fatalf("a relay beside an edge has no loopback carrier-tunnel listener: %v", relayArgs)
	}
	// An installed node from before the tunnel: `pbh install` restarts `pbh serve`, whose start re-exports the runtime
	// from the stored claim before any component starts (serve -> applyClaim; the supervisor starts on its notify).
	if err := writeJSON(filepath.Join(dir, "relay", "runtime.args"), slices.DeleteFunc(slices.Clone(relayArgs), func(v string) bool { return v == "-tunnel-listen" || v == "127.0.0.1:7276" })); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, stopServe := context.WithCancel(context.Background())
	served, notified := make(chan error, 1), make(chan struct{}, 1)
	go func() {
		served <- serve(serveCtx, dir, func(string) (net.Listener, error) { return listener, nil }, func() { notified <- struct{}{} }, nil)
	}()
	select {
	case <-notified:
	case err := <-served:
		t.Fatalf("serve ended before starting the runtime: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not start the runtime")
	}
	stopServe()
	<-served
	relayArgs = nil
	if b, err = os.ReadFile(filepath.Join(dir, "relay", "runtime.args")); err != nil || json.Unmarshal(b, &relayArgs) != nil {
		t.Fatal("relay runtime arguments unreadable after restart")
	}
	if !slices.Contains(relayArgs, "-tunnel-listen") {
		t.Fatalf("a restart of an installed relay+edge node did not re-export the tunnel listener: %v", relayArgs)
	}
	server.Config.Handler = Handler(dir, nil, nil) // Rebuild handler with no memory from the first claim.
	status, again := post(t, client, server.URL+"/v1/selfhost/claim", secret, testClaim(true))
	if status != 200 || !bytes.Equal(body, again) {
		t.Fatal("same claim was not idempotent after restart")
	}
	other := testClaim(true)
	other.ScopeID = "other-team"
	status, _ = post(t, client, server.URL+"/v1/selfhost/claim", secret, other)
	if status != 409 {
		t.Fatalf("competing claim status %d", status)
	}
	status, _ = post(t, client, server.URL+"/v1/selfhost/inspect", secret, InspectRequest{Nonce: encoding.EncodeToString(nonce)})
	if status != 200 {
		t.Fatalf("consumed code recovery inspect status %d", status)
	}
	if _, _, _, err := CreateCode(dir); err == nil {
		t.Fatal("created a second ownership code for claimed installation")
	}
}
func TestActualTLSExpiryAndDurablePartialClaimRecovery(t *testing.T) {
	dir, secret, client, server := testInstallation(t, false)
	s, err := load(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.ExpiresAt = time.Now().Add(-time.Second).Unix()
	if err := save(dir, s); err != nil {
		t.Fatal(err)
	}
	status, _ := post(t, client, server.URL+"/v1/selfhost/claim", secret, testClaim(false))
	if status != 410 {
		t.Fatalf("expired code status %d", status)
	}
	s.ExpiresAt = time.Now().Add(time.Minute).Unix()
	if err := save(dir, s); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "relay"), []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	status, _ = post(t, client, server.URL+"/v1/selfhost/claim", secret, testClaim(false))
	if status != 503 {
		t.Fatalf("partial claim status %d", status)
	}
	s, err = load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.Claim == nil || s.RuntimeReady {
		t.Fatal("partial claim not durably fenced")
	}
	s.ExpiresAt = time.Now().Add(-time.Second).Unix()
	if err := save(dir, s); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "relay")); err != nil {
		t.Fatal(err)
	}
	status, _ = post(t, client, server.URL+"/v1/selfhost/claim", secret, testClaim(false))
	if status != 200 {
		t.Fatalf("pending identical claim recovery after expiry status %d", status)
	}
}
func TestActualTLSConcurrentClaimFencesCompetingScope(t *testing.T) {
	dir, secret, client, server := testInstallation(t, false)
	_ = dir
	var wg sync.WaitGroup
	statuses := make(chan int, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req := testClaim(false)
			if i%2 == 1 {
				req.ScopeID = "other-team"
			}
			b, _ := json.Marshal(req)
			r, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/selfhost/claim", bytes.NewReader(b))
			r.Header.Set("Authorization", "Bearer "+secret)
			resp, err := client.Do(r)
			if err != nil {
				statuses <- 0
				return
			}
			resp.Body.Close()
			statuses <- resp.StatusCode
		}(i)
	}
	wg.Wait()
	close(statuses)
	success := 0
	for status := range statuses {
		switch status {
		case 200:
			success++
		case 409, 503:
		default:
			t.Fatalf("concurrent claim status %d", status)
		}
	}
	if success == 0 {
		t.Fatal("no concurrent claim succeeded")
	}
	s, err := load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !s.RuntimeReady || s.Claim == nil {
		t.Fatal("concurrent claim lost durable state")
	}
}
func TestServeCancellationReleasesListener(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	if err := Initialize(dir, Config{Name: "cancel", EndpointHost: "127.0.0.1", Listen: address, Components: []Component{{Capability: "relay", TCPPort: 7274, QUICPort: 7275, Region: "test", FailureDomain: "test"}}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, dir, func(string) (net.Listener, error) { return listener, nil }, nil, nil) }()
	deadline := time.Now().Add(time.Second)
	for {
		conn, err := net.DialTimeout("tcp", address, 50*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("claim listener did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	rebound, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal("claim listener leaked")
	}
	rebound.Close()
}
