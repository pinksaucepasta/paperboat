package httpapi

import (
	"bytes"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A credential carried in the body (helper enrollment) is hashed on the end line once the handler notes it, and its
// bytes never reach the log.
func TestAccessLogBodyCredentialHashedNotLogged(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"environment_id":"env_1","jti":"enrollJtiSecretW8q"}`))
	credential := "eyJhbGciOiJFZERTQSJ9." + payload + ".enrollSigSecretZ4m7Hn"
	handler := accessLog(logger, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		noteBodyCredential(r.Context(), credential)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/helper-enrollments", nil))
	line := buf.String()
	if !strings.Contains(line, "credential_hash="+credentialHash(credential)) || strings.Contains(line, "claimed_machine_id") {
		t.Fatalf("body credential not hashed: %s", line)
	}
	for _, secret := range []string{credential, "enrollJtiSecretW8q", "enrollSigSecretZ4m7Hn"} {
		for i := 0; i+8 <= len(secret); i++ {
			if strings.Contains(line, secret[i:i+8]) {
				t.Fatalf("log carries credential bytes %q: %s", secret[i:i+8], line)
			}
		}
	}
}

// The request timeout answers and the end line is written while the handler goroutine may still be noting the body's
// credential (a slow body): the race detector holds this.
func TestAccessLogBodyCredentialNotedAfterTimeout(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	noted := make(chan struct{})
	handler := accessLog(logger, nil, timeout(10*time.Millisecond, logger, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		defer close(noted)
		<-r.Context().Done()
		noteBodyCredential(r.Context(), "late.body.credential")
	})))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/helper-enrollments", nil))
	<-noted
}

// A request without credentials gets no machine fields (and is not decoded or hashed).
func TestCredentialLogEmptyWithoutCredentials(t *testing.T) {
	if attrs := captureCredentialLog(httptest.NewRequest(http.MethodGet, "/", nil)).attrs(); len(attrs) != 0 {
		t.Fatalf("attrs = %v", attrs)
	}
	if got := claimedID([]byte(`{"machine_id":["x"]}`), "machine_id"); got != "" {
		t.Fatalf("non-string id accepted: %q", got)
	}
}
