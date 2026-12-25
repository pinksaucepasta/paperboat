package httpapi_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// accessRouter answers by path (401/429 for the refusal routes) and drops the credential headers the way a handler
// that consumed them may, so the end line must have captured them before the handler ran.
func accessRouter(t *testing.T, trusted []string) (http.Handler, *syncBuffer) {
	t.Helper()
	cfg := config.Default()
	cfg.HTTP.TrustedProxyCIDRs = trusted
	logs := &syncBuffer{}
	router := httpapi.NewRouter(httpapi.Options{
		Config: cfg,
		Logger: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		OverrideHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Del("Authorization")
			r.Header.Del("X-Paperboat-Machine-Identity")
			r.Header.Del("X-Paperboat-Machine-Proof")
			switch r.URL.Path {
			case "/v1/machine-control-renewals":
				w.WriteHeader(http.StatusUnauthorized)
			case "/v1/machine-peer-network/config":
				w.WriteHeader(http.StatusTooManyRequests)
			default:
				w.WriteHeader(http.StatusOK)
			}
		}),
	})
	return router, logs
}

func accessLines(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == "http_request" {
			out = append(out, record)
		}
	}
	return out
}

func testCredential(claims map[string]any, signature string) string {
	header, _ := json.Marshal(map[string]string{"alg": "EdDSA", "typ": "paperboat-credential+jwt", "kid": "k1"})
	payload, _ := json.Marshal(claims)
	return base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + signature
}

func testProof(claims map[string]any, signature string) string {
	payload, _ := json.Marshal(claims)
	envelope, _ := json.Marshal(map[string]string{"alg": "EdDSA", "payload": base64.RawURLEncoding.EncodeToString(payload), "signature": signature})
	return base64.RawURLEncoding.EncodeToString(envelope)
}

func serve(router http.Handler, method, path, remote string, headers map[string]string) {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remote
	req.Header.Set("User-Agent", "paperboat/1.2.3")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	router.ServeHTTP(httptest.NewRecorder(), req)
}

func TestAccessLogClientIPTrustsForwardedForOnlyFromTrustedProxy(t *testing.T) {
	router, logs := accessRouter(t, []string{"10.0.0.0/8"})
	serve(router, http.MethodGet, "/v1/ping", "10.1.2.3:4000", map[string]string{"X-Forwarded-For": "203.0.113.7"})
	serve(router, http.MethodGet, "/v1/ping", "198.51.100.9:4000", map[string]string{"X-Forwarded-For": "203.0.113.66"})
	serve(router, http.MethodGet, "/v1/ping", "198.51.100.10:4000", nil)
	lines := accessLines(t, logs.String())
	if len(lines) != 3 {
		t.Fatalf("want 3 end lines: %s", logs.String())
	}
	for i, want := range []string{"203.0.113.7", "198.51.100.9", "198.51.100.10"} {
		if lines[i]["client_ip"] != want {
			t.Fatalf("line %d client_ip = %v, want %s", i, lines[i]["client_ip"], want)
		}
	}
	if strings.Contains(logs.String(), "203.0.113.66") {
		t.Fatalf("spoofed X-Forwarded-For from an untrusted peer was logged: %s", logs.String())
	}
}

func TestAccessLogClaimedMachineAndCredentialHash(t *testing.T) {
	router, logs := accessRouter(t, nil)
	identityA := testCredential(map[string]any{"machine_id": "mach_alpha", "jti": "jtiAAAAAAAAAAAA"}, "sigAAAAAAAAAAAAAAAA")
	identityB := testCredential(map[string]any{"machine_id": "mach_alpha", "jti": "jtiBBBBBBBBBBBB"}, "sigBBBBBBBBBBBBBBBB")
	control := testCredential(map[string]any{"machine_id": "mach_ctrl", "jti": "jtiCCCCCCCCCCCC"}, "sigCCCCCCCCCCCCCCCC")
	proof := testProof(map[string]any{"helper_id": "hlp_1", "nonce": "n1"}, "proofsigAAAAAAAAAAA")
	serve(router, http.MethodGet, "/v1/tunnels/tun_1", "198.51.100.1:1", map[string]string{"X-Paperboat-Machine-Identity": identityA, "X-Paperboat-Machine-Proof": proof})
	serve(router, http.MethodPost, "/v1/machine-peer-network/config", "198.51.100.1:1", map[string]string{"X-Paperboat-Machine-Identity": identityA, "X-Paperboat-Machine-Proof": proof})
	serve(router, http.MethodPost, "/v1/machine-peer-network/config", "198.51.100.1:1", map[string]string{"X-Paperboat-Machine-Identity": identityB, "X-Paperboat-Machine-Proof": proof})
	serve(router, http.MethodPost, "/v1/machine-control-renewals", "198.51.100.1:1", map[string]string{"Authorization": "Bearer " + control, "X-Paperboat-Machine-Proof": proof})
	serve(router, http.MethodPost, "/v1/helper-identity-renewals", "198.51.100.1:1", map[string]string{"X-Paperboat-Machine-Proof": proof})
	lines := accessLines(t, logs.String())
	if len(lines) != 5 {
		t.Fatalf("want 5 end lines: %s", logs.String())
	}
	for i, want := range []string{"mach_alpha", "mach_alpha", "mach_alpha", "mach_ctrl"} {
		if lines[i]["claimed_machine_id"] != want || lines[i]["credential_hash"] == nil {
			t.Fatalf("line %d lacks claimed machine/hash: %v", i, lines[i])
		}
	}
	if lines[1]["status"] != float64(429) || lines[3]["status"] != float64(401) {
		t.Fatalf("refusals not logged as such: %v %v", lines[1], lines[3])
	}
	if lines[0]["credential_hash"] != lines[1]["credential_hash"] || lines[1]["credential_hash"] == lines[2]["credential_hash"] {
		t.Fatalf("hash does not group by credential: %v %v %v", lines[0]["credential_hash"], lines[1]["credential_hash"], lines[2]["credential_hash"])
	}
	if h, _ := lines[0]["credential_hash"].(string); len(h) != 16 {
		t.Fatalf("credential_hash = %q, want 16 hex", h)
	}
	if lines[4]["claimed_helper_id"] != "hlp_1" || lines[4]["credential_hash"] != nil {
		t.Fatalf("proof-only renewal: %v", lines[4])
	}
	if !strings.HasSuffix(strings.TrimSpace(strings.Split(logs.String(), "\n")[0]), `"client":"paperboat/1.2.3"}`) {
		t.Fatalf("client is not the last field: %s", logs.String())
	}
}

func TestAccessLogDropsHostileClaimedMachineID(t *testing.T) {
	router, logs := accessRouter(t, nil)
	for _, id := range []string{"mach\nmsg=forged", "mach x", strings.Repeat("a", 65), "mach\"}"} {
		serve(router, http.MethodGet, "/v1/tunnels/tun_1", "198.51.100.1:1", map[string]string{"X-Paperboat-Machine-Identity": testCredential(map[string]any{"machine_id": id}, "sigDDDDDDDDDDDD")})
	}
	serve(router, http.MethodGet, "/v1/tunnels/tun_1", "198.51.100.1:1", map[string]string{"X-Paperboat-Machine-Identity": "a.%%%%.b"})
	lines := accessLines(t, logs.String())
	if len(lines) != 5 {
		t.Fatalf("want 5 end lines: %s", logs.String())
	}
	for _, line := range lines {
		if _, ok := line["claimed_machine_id"]; ok {
			t.Fatalf("hostile claimed machine id logged: %v", line)
		}
		if line["credential_hash"] == nil {
			t.Fatalf("hostile credential not hashed: %v", line)
		}
	}
	if strings.Contains(logs.String(), "forged") {
		t.Fatalf("log injection: %s", logs.String())
	}
}

func TestAccessLogCorrelationIDOnlyWhenItDiffers(t *testing.T) {
	router, logs := accessRouter(t, nil)
	serve(router, http.MethodGet, "/v1/ping", "198.51.100.1:1", nil)
	serve(router, http.MethodGet, "/v1/ping", "198.51.100.1:1", map[string]string{"Correlation-Id": "cor_client_own"})
	lines := accessLines(t, logs.String())
	if len(lines) != 2 {
		t.Fatalf("want 2 end lines: %s", logs.String())
	}
	if _, ok := lines[0]["correlation_id"]; ok {
		t.Fatalf("correlation_id equal to support_reference repeated: %v", lines[0])
	}
	if lines[1]["correlation_id"] != "cor_client_own" {
		t.Fatalf("client correlation dropped: %v", lines[1])
	}
}

func TestAccessLogNeverLogsCredentialBytes(t *testing.T) {
	logs := &syncBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	defer slog.SetDefault(previous)
	router, routerLogs := accessRouter(t, nil)
	identity := testCredential(map[string]any{"machine_id": "mach_leak", "jti": "jtiSecretQ7w2Lm9Zp"}, "identitySigK3vN8xR2bT6")
	control := testCredential(map[string]any{"machine_id": "mach_leak", "jti": "jtiCtrlSecretH4yU1o"}, "controlSigP9eW5qJ7cD")
	proof := testProof(map[string]any{"helper_id": "hlp_leak", "nonce": "nonceSecretF2gT8kL"}, "proofSigM6aX3sV9nB")
	device := "pbd_deviceBearerSecretY5rE2wQ8"
	node := "node_bearerSecretU7iO4pA1sZ"
	for _, h := range []map[string]string{
		{"X-Paperboat-Machine-Identity": identity, "X-Paperboat-Machine-Proof": proof},
		{"Authorization": "Bearer " + control, "X-Paperboat-Machine-Proof": proof},
		{"X-Paperboat-Machine-Proof": proof},
		{"Authorization": "Bearer " + device},
		{"Authorization": "Bearer " + node},
	} {
		for _, path := range []string{"/v1/ping", "/v1/machine-control-renewals", "/v1/machine-peer-network/config"} {
			serve(router, http.MethodPost, path, "198.51.100.1:1", h)
		}
	}
	all := logs.String() + routerLogs.String()
	if len(accessLines(t, routerLogs.String())) != 15 {
		t.Fatalf("missing end lines: %s", routerLogs.String())
	}
	secrets := []string{identity, control, proof, device, node, "jtiSecretQ7w2Lm9Zp", "identitySigK3vN8xR2bT6", "jtiCtrlSecretH4yU1o", "controlSigP9eW5qJ7cD", "nonceSecretF2gT8kL", "proofSigM6aX3sV9nB"}
	for _, secret := range secrets {
		for i := 0; i+8 <= len(secret); i++ {
			if strings.Contains(all, secret[i:i+8]) {
				t.Fatalf("log carries credential bytes %q: %s", secret[i:i+8], all)
			}
		}
	}
}
