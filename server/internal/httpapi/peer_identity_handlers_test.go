package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	wire "github.com/pinksaucepasta/paperboat/shared/peeridentity"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/peeridentity"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

type recordingBootstrapper struct {
	request peeridentity.BootstrapRequest
	result  wire.Certificate
	err     error
}

func (b *recordingBootstrapper) Bootstrap(_ context.Context, request peeridentity.BootstrapRequest) (wire.Certificate, error) {
	b.request = request
	return b.result, b.err
}

type failingBootstrapKeyReadback struct {
	*recordingBootstrapper
	err error
}

func (b failingBootstrapKeyReadback) TransportKeys(context.Context, string, time.Time) (peeridentity.AccountRoot, error) {
	return peeridentity.AccountRoot{}, b.err
}

type transportKeyReaderFunc func(context.Context, string, time.Time) (peeridentity.AccountRoot, error)

func (f transportKeyReaderFunc) TransportKeys(ctx context.Context, userID string, now time.Time) (peeridentity.AccountRoot, error) {
	return f(ctx, userID, now)
}

func TestE2EEBootstrapBindsAuthenticatedCLISession(t *testing.T) {
	rootPublic := bytes.Repeat([]byte{3}, 32)
	raw := bytes.Repeat([]byte{4}, 172)
	rootFingerprint := sha256.Sum256(rootPublic)
	certificateFingerprint := sha256.Sum256(raw)
	issued := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	expires := issued.Add(time.Hour)
	keyID, _ := peeridentity.KeyID(rootPublic)
	document := wire.BootstrapRequestDocument{RootPublicKey: base64.RawURLEncoding.EncodeToString(rootPublic), Certificate: wire.CertificateDocument{Version: 1, AccountID: "account_01", KeyID: keyID, EndpointID: "cli_session_01", Role: "cli", Generation: 1, Serial: 1, IssuedAt: issued.Format(time.RFC3339), ExpiresAt: expires.Format(time.RFC3339), Certificate: base64.RawURLEncoding.EncodeToString(raw), CertificateFingerprint: hex.EncodeToString(certificateFingerprint[:])}}
	body, _ := json.Marshal(document)
	bootstrapper := &recordingBootstrapper{result: wire.Certificate{AccountID: "account_01", KeyID: keyID, Role: wire.RoleCLI, EndpointID: "cli_session_01", Generation: 1, Serial: 1, IssuedAt: issued, ExpiresAt: expires, RootFingerprint: rootFingerprint, Fingerprint: certificateFingerprint, Raw: raw}}
	request := httptest.NewRequest(http.MethodPost, "/v1/e2ee/bootstrap", bytes.NewReader(body))
	request.Header.Set("Idempotency-Key", "operation_bootstrap_01")
	request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "account_01"}, Client: &auth.ClientPrincipal{SessionID: "cli_session_01"}}))
	response := httptest.NewRecorder()
	e2eeBootstrap(bootstrapper).ServeHTTP(response, request)
	if response.Code != http.StatusCreated || bootstrapper.request.CLIClientSessionID != "cli_session_01" || bootstrapper.request.Expected.EndpointID != "cli_session_01" || !bytes.Equal(bootstrapper.request.RootPublicKey, rootPublic) {
		t.Fatalf("status=%d request=%+v body=%s", response.Code, bootstrapper.request, response.Body.String())
	}
}

func TestPeerKeysOperationalFailureKeepsCauseAtHTTPBoundary(t *testing.T) {
	store := &supportTestStore{}
	reports, err := supportreport.New(store, supportreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = reports.Run(runCtx); close(done) }()
	defer func() { cancel(); <-done }()

	const (
		reference        = "support_12345678-1234-4234-8234-123456789abc"
		correlationValue = "correlation_peer_keys_01"
		requestIDValue   = "request_peer_keys_01"
		privateCause     = "PEER_KEYS_STORAGE_SECRET"
	)
	request := httptest.NewRequest(http.MethodGet, "/v1/peer-keys", nil)
	request.Header.Set("Support-Reference", reference)
	request.Header.Set("Correlation-Id", correlationValue)
	request.Header.Set("Request-Id", requestIDValue)
	request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "account_01"}, Client: &auth.ClientPrincipal{SessionID: "cli_session_01"}}))
	response := httptest.NewRecorder()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	reports.SetLogger(logger)
	readErr := errors.Join(syscall.ECONNREFUSED, errors.New(privateCause))
	reader := transportKeyReaderFunc(func(context.Context, string, time.Time) (peeridentity.AccountRoot, error) {
		return peeridentity.AccountRoot{}, readErr
	})
	handler := requestID(correlationID(supportMiddleware(reports, logger, transportKeysGet(reader))))
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), privateCause) || strings.Contains(logs.String(), privateCause) {
		t.Fatalf("status=%d response=%s logs=%s", response.Code, response.Body.String(), logs.String())
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		records := append([]supportreport.Record(nil), store.records...)
		store.mu.Unlock()
		if len(records) != 0 {
			if len(records) != 1 {
				t.Fatalf("captured %d peer key read failures, want one", len(records))
			}
			record := records[0]
			if record.Cause != "connection_refused" || record.Errno != int(syscall.ECONNREFUSED) || record.HTTPStatus != http.StatusServiceUnavailable || record.Code != "temporarily_unavailable" || record.Reference != reference || record.CorrelationID != correlationValue || record.RequestID != requestIDValue {
				t.Fatalf("HTTP boundary lost the read cause or request identity: %+v", record)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("peer key read failure was not captured")
}

func TestE2EEBootstrapReadbackFailureIsObservedAfterCommit(t *testing.T) {
	store := &supportTestStore{}
	reports, err := supportreport.New(store, supportreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = reports.Run(runCtx); close(done) }()
	defer func() { cancel(); <-done }()

	const (
		reference        = "support_12345678-1234-4234-8234-123456789abc"
		correlationValue = "correlation_bootstrap_readback_01"
		requestIDValue   = "request_bootstrap_readback_01"
		privateCause     = "ROOT_READBACK_SECRET"
	)
	rootPublic := bytes.Repeat([]byte{3}, 32)
	raw := bytes.Repeat([]byte{4}, 172)
	rootFingerprint := sha256.Sum256(rootPublic)
	certificateFingerprint := sha256.Sum256(raw)
	issued := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	expires := issued.Add(time.Hour)
	keyID, _ := peeridentity.KeyID(rootPublic)
	document := wire.BootstrapRequestDocument{RootPublicKey: base64.RawURLEncoding.EncodeToString(rootPublic), Certificate: wire.CertificateDocument{Version: 1, AccountID: "account_01", KeyID: keyID, EndpointID: "cli_session_01", Role: "cli", Generation: 1, Serial: 1, IssuedAt: issued.Format(time.RFC3339), ExpiresAt: expires.Format(time.RFC3339), Certificate: base64.RawURLEncoding.EncodeToString(raw), CertificateFingerprint: hex.EncodeToString(certificateFingerprint[:])}}
	body, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	bootstrapper := &recordingBootstrapper{result: wire.Certificate{AccountID: "account_01", KeyID: keyID, Role: wire.RoleCLI, EndpointID: "cli_session_01", Generation: 1, Serial: 1, IssuedAt: issued, ExpiresAt: expires, RootFingerprint: rootFingerprint, Fingerprint: certificateFingerprint, Raw: raw}}
	request := httptest.NewRequest(http.MethodPost, "/v1/e2ee/bootstrap", bytes.NewReader(body))
	request.Header.Set("Idempotency-Key", "operation_bootstrap_01")
	request.Header.Set("Support-Reference", reference)
	request.Header.Set("Correlation-Id", correlationValue)
	request.Header.Set("Request-Id", requestIDValue)
	request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "account_01"}, Client: &auth.ClientPrincipal{SessionID: "cli_session_01"}}))
	response := httptest.NewRecorder()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	reports.SetLogger(logger)
	mixedReadbackFailure := errors.Join(syscall.EIO, errors.New(privateCause))
	service := failingBootstrapKeyReadback{recordingBootstrapper: bootstrapper, err: mixedReadbackFailure}
	handler := requestID(correlationID(supportMiddleware(reports, logger, e2eeBootstrap(service))))
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated || strings.Contains(response.Body.String(), privateCause) || strings.Contains(logs.String(), privateCause) {
		t.Fatalf("status=%d response=%s logs=%s", response.Code, response.Body.String(), logs.String())
	}
	var envelope struct {
		Data wire.BootstrapDocument `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Data.KeyID != keyID || len(envelope.Data.TrustedKeys) != 1 || envelope.Data.TrustedKeys[0].KeyID != keyID {
		t.Fatalf("committed bootstrap fallback identity missing: data=%+v err=%v", envelope.Data, err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		records := append([]supportreport.Record(nil), store.records...)
		store.mu.Unlock()
		if len(records) != 0 {
			if len(records) != 1 {
				t.Fatalf("captured %d readback failures, want one observation", len(records))
			}
			record := records[0]
			if record.Outcome != "failed" || record.Severity != "warning" || record.Stage != "service_error" || record.Code != "temporarily_unavailable" || record.Cause != "system_error" || record.Errno != int(syscall.EIO) || record.Reference != reference || record.CorrelationID != correlationValue || record.RequestID != requestIDValue || record.OwnerID != "account_01" {
				t.Fatalf("readback observation lost committed request identity or cause: %+v", record)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("committed bootstrap readback failure was not observed")
}

func TestE2EEBootstrapReportsSecretSafeValidationStage(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/v1/e2ee/bootstrap", bytes.NewBufferString(`{"root_public_key":"not-base64","certificate":{"version":1,"account_id":"account_01","endpoint_id":"cli_session_01","role":"cli","generation":1,"serial":1}}`))
	request.Header.Set("Idempotency-Key", "operation_bootstrap_01")
	request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "account_01"}, Client: &auth.ClientPrincipal{SessionID: "cli_session_01"}}))
	response := httptest.NewRecorder()
	e2eeBootstrap(&recordingBootstrapper{}).ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !bytes.Contains(response.Body.Bytes(), []byte(`"stage":"root_public_key_encoding"`)) || bytes.Contains(response.Body.Bytes(), []byte("not-base64")) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestE2EEBootstrapReportsSafeServiceErrorClass(t *testing.T) {
	rootPublic := bytes.Repeat([]byte{3}, 32)
	raw := bytes.Repeat([]byte{4}, 172)
	certificateFingerprint := sha256.Sum256(raw)
	issued := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	keyID, _ := peeridentity.KeyID(rootPublic)
	document := wire.BootstrapRequestDocument{RootPublicKey: base64.RawURLEncoding.EncodeToString(rootPublic), Certificate: wire.CertificateDocument{Version: 1, AccountID: "account_01", KeyID: keyID, EndpointID: "cli_session_01", Role: "cli", Generation: 1, Serial: 1, IssuedAt: issued.Format(time.RFC3339), ExpiresAt: issued.Add(time.Hour).Format(time.RFC3339), Certificate: base64.RawURLEncoding.EncodeToString(raw), CertificateFingerprint: hex.EncodeToString(certificateFingerprint[:])}}
	body, _ := json.Marshal(document)
	request := httptest.NewRequest(http.MethodPost, "/v1/e2ee/bootstrap", bytes.NewReader(body))
	request.Header.Set("Idempotency-Key", "operation_bootstrap_01")
	request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "account_01"}, Client: &auth.ClientPrincipal{SessionID: "cli_session_01"}}))
	response := httptest.NewRecorder()
	e2eeBootstrap(&recordingBootstrapper{err: wire.ErrInvalid}).ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !bytes.Contains(response.Body.Bytes(), []byte(`"stage":"service"`)) || !bytes.Contains(response.Body.Bytes(), []byte(`"reason":"invalid"`)) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}
