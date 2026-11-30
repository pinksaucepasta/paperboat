package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// During an update's handover the previous hostd answers the same address: the update's probe must tell them apart.
func TestVersionReadinessProbeRequiresTheCandidateVersion(t *testing.T) {
	answering := "2026.11.27.3"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		if answering != "" {
			writer.Header().Set(HealthVersionHeader, answering)
		}
		_, _ = writer.Write([]byte(`{"live":true}`))
	}))
	defer server.Close()
	probe, err := NewHTTPVersionReadinessProbe(server.URL+"/healthz", "2026.12.01.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := probe(context.Background()); !errors.Is(err, ErrLifecycleNotReady) {
		t.Fatalf("old version answering: %v", err)
	}
	answering = ""
	if err := probe(context.Background()); !errors.Is(err, ErrLifecycleNotReady) {
		t.Fatalf("no version header: %v", err)
	}
	answering = "2026.12.01.1"
	if err := probe(context.Background()); err != nil {
		t.Fatalf("candidate answering: %v", err)
	}
	plain, err := NewHTTPReadinessProbe(server.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	answering = ""
	if err := plain(context.Background()); err != nil {
		t.Fatalf("plain liveness must not need the header: %v", err)
	}
	if _, err := NewHTTPVersionReadinessProbe(server.URL+"/healthz", ""); !errors.Is(err, ErrLifecycleInvalid) {
		t.Fatalf("empty version accepted: %v", err)
	}
}

func TestHealthVersionHeaderName(t *testing.T) {
	if HealthVersionHeader != "X-Paperboat-Version" { // runtime.hostLivenessHandler writes this literal
		t.Fatal(HealthVersionHeader)
	}
}
