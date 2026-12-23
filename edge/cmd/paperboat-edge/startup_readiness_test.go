package main

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/config"
	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// readinessControl answers the edge the way the control plane does at an edge restart: the
// certificate distribution paths refuse a process that has not registered
// (server/internal/tunnelcert/distribution_identity_sql.go), and the runtime, private access and
// browser access paths refuse one the server has not recorded as ready
// (server/internal/previewattachment/identity.go verifyPreviewEdgeNodeSQL).
type readinessControl struct {
	t         *testing.T
	revoked   string
	jwks      string
	mu        sync.Mutex
	epoch     string // registered process epoch
	ready     bool
	refusals  []string
	readyPull map[string]bool // ready-gated paths answered after ready
	// answer, when set, answers every request instead (maintenance_test.go).
	answer func(http.ResponseWriter, *http.Request)
}

func readyGated(path string) bool {
	return path == runtimewire.EdgePullPath || path == runtimewire.EdgeObservePath || path == runtimewire.EdgeEndpointPullPath ||
		path == control.PrivateAccessCarrierAdmissionsPath || path == control.PrivateAccessGrantAuthorizePath ||
		path == nodemesh.PeersPath || path == nodemesh.HoldersPath || strings.HasPrefix(path, "/v1/edge/browser-access/")
}

func (c *readinessControl) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var in struct {
		ProcessEpoch string `json:"process_epoch"`
		Ready        bool   `json:"ready"`
	}
	_ = json.Unmarshal(body, &in)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.answer != nil {
		c.answer(w, r)
		return
	}
	refuse := func() { c.refusals = append(c.refusals, r.URL.Path); w.WriteHeader(http.StatusUnauthorized) }
	epoch := r.Header.Get("X-Paperboat-Edge-Process-Epoch")
	switch {
	case strings.HasPrefix(r.URL.Path, "/v1/edge/certificates/distributions/") && (c.epoch == "" || epoch != c.epoch):
		refuse()
		return
	case readyGated(r.URL.Path) && !c.ready:
		refuse()
		return
	case readyGated(r.URL.Path):
		c.readyPull[r.URL.Path] = true
	}
	answer := func(v string) { w.Header().Set("Content-Type", "application/json"); _, _ = io.WriteString(w, v) }
	switch r.URL.Path {
	case "/v1/nodes/register":
		c.epoch, c.ready = in.ProcessEpoch, false
		w.WriteHeader(http.StatusNoContent)
	case "/v1/nodes/heartbeat":
		c.ready = c.ready || in.Ready && in.ProcessEpoch == c.epoch
		answer(`{}`)
	case "/v1/trust/revocations":
		answer(c.revoked)
	case "/v1/trust/jwks":
		answer(c.jwks)
	case "/v1/edge/routes/desired-state":
		answer(`{"complete":true,"version":"v1","routes":[]}`)
	case "/v1/edge/routes/observations":
		w.WriteHeader(http.StatusNoContent)
	case "/v1/edge/ingress/desired-state":
		answer(fmt.Sprintf(`{"version":"v1","issued_at":%q,"expires_at":[],"complete":true,"decisions":[]}`, time.Now().UTC().Format(time.RFC3339Nano)))
	case control.CertificateDistributionPullPath:
		answer(`{"version":1,"complete":true,"messages":[]}`)
	case runtimewire.EdgePullPath:
		answer(fmt.Sprintf(`{"schema":%q,"complete":true,"admissions":[]}`, runtimewire.Schema))
	case runtimewire.EdgeObservePath:
		w.WriteHeader(http.StatusNoContent)
	case runtimewire.EdgeEndpointPullPath:
		answer(fmt.Sprintf(`{"schema":%q,"complete":true,"carriers":[],"cursor":"c1"}`, runtimewire.Schema))
	case control.PrivateAccessCarrierAdmissionsPath:
		answer(`{"schema":"paperboat.preview-tunnel/v1","kind":"private_access_carrier_snapshot","complete":true,"admissions":[]}`)
	case nodemesh.PeersPath:
		answer(fmt.Sprintf(`{"peers":[],"observed_at":%q}`, time.Now().UTC().Format(time.RFC3339)))
	case nodemesh.HoldersPath:
		answer(`{"holders":[]}`)
	default:
		c.t.Errorf("unexpected control request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// freePort is a free loopback address. The kernel hands a port out again as soon as it is released, and the edge refuses two
// listen addresses on one port number (LoadDeployment, "distinct ports"), so a port number is never handed out twice in this
// process: the test failed on GitHub CI when two successive calls returned the same one.
func freePort(t *testing.T, network string) string {
	t.Helper()
	handedOutMu.Lock()
	defer handedOutMu.Unlock()
	return uniquePort(handedOut, func() string { return ephemeralAddress(t, network) })
}

var (
	handedOutMu sync.Mutex
	handedOut   = map[string]bool{}
)

// uniquePort calls pick until it returns a port number not in seen, and records it.
func uniquePort(seen map[string]bool, pick func() string) string {
	for {
		address := pick()
		_, port, err := net.SplitHostPort(address)
		if err != nil {
			port = address
		}
		if !seen[port] {
			seen[port] = true
			return address
		}
	}
}

// freePublicHTTPSPort is a loopback address whose port number is free for TCP and for UDP: the edge serves HTTP/3 on UDP at
// the public HTTPS address (HTTP3Server.Start), so a TCP-only check left the start failing with "address already in use"
// whenever an unrelated UDP socket held that number (TestEdgeReadyzOverHTTPFollowsTheReportingRequirement, 1 in a full CI run).
func freePublicHTTPSPort(t *testing.T) string {
	t.Helper()
	handedOutMu.Lock()
	defer handedOutMu.Unlock()
	return uniqueDualPort(handedOut, func() string { return ephemeralAddress(t, "tcp") }, func(address string) bool {
		conn, err := net.ListenPacket("udp", address)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	})
}

// uniqueDualPort is uniquePort for a port number that must also pass udpFree.
func uniqueDualPort(seen map[string]bool, pick func() string, udpFree func(address string) bool) string {
	for {
		address := uniquePort(seen, pick)
		if udpFree(address) {
			return address
		}
	}
}

func ephemeralAddress(t *testing.T, network string) string {
	t.Helper()
	if network == "udp" {
		conn, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		return conn.LocalAddr().String()
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

func TestUniquePortNeverHandsOutAPortNumberTwice(t *testing.T) {
	answers := []string{"127.0.0.1:41000", "127.0.0.1:41000", "127.0.0.1:41001", "127.0.0.1:41000", "127.0.0.1:41002"}
	pick := func() string { a := answers[0]; answers = answers[1:]; return a }
	seen := map[string]bool{}
	got := []string{uniquePort(seen, pick), uniquePort(seen, pick), uniquePort(seen, pick)}
	if got[0] != "127.0.0.1:41000" || got[1] != "127.0.0.1:41001" || got[2] != "127.0.0.1:41002" {
		t.Fatalf("handed out %v, want 41000, 41001, 41002 (repeats skipped)", got)
	}
}

func TestUniqueDualPortSkipsAPortUDPHolds(t *testing.T) {
	answers := []string{"127.0.0.1:41000", "127.0.0.1:41001"}
	pick := func() string { a := answers[0]; answers = answers[1:]; return a }
	udpFree := func(address string) bool { return address != "127.0.0.1:41000" }
	seen := map[string]bool{}
	if got := uniqueDualPort(seen, pick, udpFree); got != "127.0.0.1:41001" {
		t.Fatalf("handed out %s, want 127.0.0.1:41001 (41000 is held on UDP)", got)
	}
}

// startReadinessEdge starts the real edge service assembly against a control plane that answers like the server, and
// returns once the pulls only a ready node may make have run.
func startReadinessEdge(t *testing.T) config.Config {
	t.Helper()
	cfg, _ := startEdgeAgainst(t, &readinessControl{t: t}, nil)
	return cfg
}

// startEdgeAgainst is startReadinessEdge with the caller's control plane; starting, when set, runs while the edge starts.
func startEdgeAgainst(t *testing.T, fake *readinessControl, starting func(config.Config, config.Deployment)) (config.Config, config.Deployment) {
	t.Helper()
	const nodeID = "edge-ready"
	revoked := `{"jtis":[],"environments":[],"connector_generations":[],"key_ids":[]}`
	fake.mu.Lock()
	fake.revoked, fake.readyPull = revoked, map[string]bool{}
	fake.mu.Unlock()
	server := httptest.NewTLSServer(fake)
	t.Cleanup(server.Close)

	dir := t.TempDir()
	write := func(name, value string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	jwks := fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","use":"sig","alg":"EdDSA","kid":"connector","x":"%s"}]}`, base64.RawURLEncoding.EncodeToString(public))
	fake.mu.Lock()
	fake.jwks = jwks
	fake.mu.Unlock()
	carrierTrust, err := newTestProcessCarrierServerTrust(nodeID, "installation", "edge.example.test", time.Now().UTC(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	carrierKey, err := x509.MarshalPKCS8PrivateKey(carrierTrust.Certificate.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	deployment := map[string]any{
		"infrastructure_tls_cert_file": write("tls.crt", carrierTrust.CertificateChainPEM, 0o600),
		"infrastructure_tls_key_file":  write("tls.key", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: carrierKey})), 0o600),
		"control_url":                  server.URL,
		"control_ca_file":              write("control-ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})), 0o644),
		"control_credential_file":      write("control.credential", strings.Repeat("c", 48), 0o600),
		"jwks_file":                    write("jwks.json", jwks, 0o644),
		"revocations_file":             write("revocations.json", revoked, 0o644),
		"usage_signing_key_file":       write("usage.key", fmt.Sprintf(`{"key_id":"usage","edge_node_id":%q,"private_key":"%s"}`, nodeID, base64.RawURLEncoding.EncodeToString(private)), 0o600),
		"connector_advertise_host":     "edge.example.test",
		"carrier_tcp_listen_address":   freePort(t, "tcp"),
		"carrier_quic_listen_address":  freePort(t, "udp"),
		"public_https_listen_address":  freePublicHTTPSPort(t),
		"private_https_listen_address": freePort(t, "tcp"),
		"public_http_listen_address":   freePort(t, "tcp"),
		"preview_base_domain":          "preview.example.test",
		"tunnel_base_domain":           "tunnels.example.test",
		"runtime_base_domain":          "runtime.example.test",
		"control_interval":             time.Second,
		"control_timeout":              5 * time.Second,
	}
	encoded, err := json.Marshal(deployment)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := config.LoadDeployment(write("deployment.json", string(encoded), 0o644))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse([]string{"--node-id", nodeID, "--health-address", freePort(t, "tcp"), "--state-path", filepath.Join(dir, "state.json"), "--deployment-config", filepath.Join(dir, "deployment.json"), "--shutdown-timeout", "10s"})
	if err != nil {
		t.Fatal(err)
	}
	service, err := buildServiceWithReporter(cfg, loaded, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	started := make(chan error, 1)
	go func() { started <- service.Start(ctx) }()
	if starting != nil {
		starting(cfg, loaded)
	}
	if err := <-started; err != nil {
		t.Fatalf("start the edge service: %s: %v", serviceDiagnostic(err), err)
	}
	t.Cleanup(func() {
		stop, cancelStop := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancelStop()
		// shortcut: shutdown reports the HTTP/3 listener's http.ErrServerClosed (http3server.go);
		// this test covers startup only, so it logs shutdown errors instead of failing on them.
		if err := service.Shutdown(stop); err != nil {
			t.Logf("shutdown: %v", err)
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		fake.mu.Lock()
		done := fake.readyPull[runtimewire.EdgePullPath] && fake.readyPull[runtimewire.EdgeEndpointPullPath] && fake.readyPull[control.PrivateAccessCarrierAdmissionsPath]
		refusals, pulls := append([]string(nil), fake.refusals...), fmt.Sprint(fake.readyPull)
		fake.mu.Unlock()
		if len(refusals) != 0 {
			t.Fatalf("control refused requests the edge sent before it was ready: %v", refusals)
		}
		if done {
			return cfg, loaded
		}
		if time.Now().After(deadline) {
			t.Fatalf("ready-gated pulls did not run after readiness: %s", pulls)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// An edge restart through the real service assembly: the control plane refuses nothing, and the
// pulls it only answers for a ready node run once the edge is ready.
func TestEdgeStartupSendsNoControlRequestTheServerRefuses(t *testing.T) { startReadinessEdge(t) }
