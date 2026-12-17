package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

func TestControlRequestPropagatesAndPreservesSupportReference(t *testing.T) {
	clientReference := "support_01234567-89ab-4def-8123-456789abcdef"
	serverReference := "support_fedcba98-7654-4210-8edc-ba9876543210"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if got := request.Header.Get(supportref.Header); got != clientReference {
			t.Errorf("Support-Reference = %q", got)
		}
		writer.Header().Set(supportref.Header, serverReference)
		writer.WriteHeader(http.StatusConflict)
		_, _ = writer.Write([]byte(`{"error":{"code":"conflict","message":"conflict"}}`))
	}))
	defer server.Close()

	ctx := supportref.WithContext(context.Background(), clientReference)
	err := New(server.URL, config.Credential{}, server.Client()).do(ctx, http.MethodGet, "/v1/test", nil, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.SupportReference != serverReference {
		t.Fatalf("error = %#v", err)
	}
	// One failure, one reference: the caller's report of it is filed under the server's, not the caller's own.
	wrapped := fmt.Errorf("sign in: %w", err)
	if got := supportref.FromError(wrapped); got != serverReference {
		t.Fatalf("FromError = %q, want the server's %q", got, serverReference)
	}
	if got := errorreport.ProjectFault(ctx, "paperboat-mobile", "login", "command", "command_failed", wrapped).SupportReference; got != serverReference {
		t.Fatalf("fault reference = %q, want the server's %q", got, serverReference)
	}
}

func TestSupportReferenceIsNotSentToObjectStorage(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if got := request.Header.Get(supportref.Header); got != "" {
			t.Errorf("Support-Reference leaked to upload host: %q", got)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	intent := DiagnosticUploadIntent{
		Schema: DiagnosticUploadIntentSchemaV1, IntentID: "diag_123", CorrelationID: "support_01234567-89ab-4def-8123-456789abcdef",
		State: "pending", ExpiresAt: time.Now().UTC().Add(time.Minute), UploadMethod: http.MethodPut,
		UploadURL: server.URL, UploadHeaders: map[string]string{"Content-Type": "application/octet-stream"},
	}
	client := New("https://control.invalid", config.Credential{}, server.Client())
	ctx := supportref.WithContext(context.Background(), "support_fedcba98-7654-4210-8edc-ba9876543210")
	if err := client.UploadDiagnosticBundle(ctx, intent, strings.NewReader("x"), 1); err != nil {
		t.Fatal(err)
	}
}

func TestControlErrorFallsBackToInvocationSupportReference(t *testing.T) {
	clientReference := "support_01234567-89ab-4def-8123-456789abcdef"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set(supportref.Header, "invalid")
		writer.WriteHeader(http.StatusInternalServerError)
		_, _ = writer.Write([]byte(`{"error":{"code":"internal","message":"failed"}}`))
	}))
	defer server.Close()

	err := New(server.URL, config.Credential{}, server.Client()).do(supportref.WithContext(context.Background(), clientReference), http.MethodGet, "/v1/test", nil, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.SupportReference != clientReference {
		t.Fatalf("error = %#v", err)
	}
}

func TestControlErrorAcceptsNestedSupportReference(t *testing.T) {
	serverReference := "support_fedcba98-7654-4210-8edc-ba9876543210"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusInternalServerError)
		_, _ = writer.Write([]byte(`{"error":{"code":"internal","message":"failed","support_reference":"` + serverReference + `"}}`))
	}))
	defer server.Close()
	err := New(server.URL, config.Credential{}, server.Client()).do(context.Background(), http.MethodGet, "/v1/test", nil, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.SupportReference != serverReference {
		t.Fatalf("error = %#v", err)
	}
}
