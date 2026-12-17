package configsync

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type rejectingTokens struct{ rejected []string }

func (*rejectingTokens) Token(context.Context) (string, error) { return "machine-identity", nil }
func (r *rejectingTokens) CredentialRejected(credential string) {
	r.rejected = append(r.rejected, credential)
}

// Golden run 2026-12-17: a superseded machine-control credential got 401 on /v1/config/credentials every 30 s for
// 28 minutes and nothing replaced it. A 401 there now tells the token source, which recovers at once; a 403 does not.
func TestControlClientReportsRefusedMachineCredential(t *testing.T) {
	now := time.Date(2026, 12, 17, 5, 27, 0, 0, time.UTC)
	status := http.StatusUnauthorized
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		writeTestJSON(t, w, map[string]any{"error": map[string]any{"code": "machine_identity_invalid"}})
	}))
	defer server.Close()
	tokens := &rejectingTokens{}
	client, err := NewControlClient(ControlClientConfig{
		BaseURL: server.URL, AllowedHosts: []string{"127.0.0.1"}, Identities: tokens,
		Proofs: &recordingProofSource{}, OperationID: func() (string, error) { return "operation", nil },
		Transport: server.Client().Transport, Clock: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Credential(context.Background()); !errors.Is(err, ErrAuthorization) {
		t.Fatalf("401 error = %v", err)
	}
	if len(tokens.rejected) != 1 || tokens.rejected[0] != "machine-identity" {
		t.Fatalf("refused credential reported %q, want the identity once", tokens.rejected)
	}
	status = http.StatusForbidden
	if _, err := client.Credential(context.Background()); !errors.Is(err, ErrAuthorization) {
		t.Fatalf("403 error = %v", err)
	}
	if len(tokens.rejected) != 1 {
		t.Fatalf("a 403 reported the credential refused: %q", tokens.rejected)
	}
}
