package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestPublicIngressServesNoMachineOnInfrastructureHost(t *testing.T) {
	handler := publicIngressHandler("infra.example.test", "127.0.0.1:1", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}), nil)
	for _, tc := range []struct {
		path string
		want int
	}{
		{path: "/v1/runtime/machine.runtime.example.test", want: http.StatusNotFound},
		{path: "/v1/browser-terminal/machine.runtime.example.test", want: http.StatusNotFound},
		{path: "/v1/browser-terminal", want: http.StatusNotFound},
		{path: "/v1/other", want: http.StatusNotFound},
	} {
		req := httptest.NewRequest(http.MethodGet, "https://infra.example.test"+tc.path, nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.path, response.Code, tc.want)
		}
	}
}

func TestPublicIngressFailureIsSafeAndRecovers(t *testing.T) {
	if os.Getenv("PB_TUNNEL_PROXY_HELPER") != "1" {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(t.Context(), executable, "-test.run=^TestPublicIngressFailureIsSafeAndRecovers$")
		command.Env = append(os.Environ(), "PB_TUNNEL_PROXY_HELPER=1")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("isolated production proxy fixture: %v\n%s", err, output)
		}
		return
	}
	t.Setenv("PAPERBOAT_SENTRY_ENABLED", "false")
	var failing atomic.Bool
	failing.Store(true)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failing.Load() {
			panic("PRIVATE_ORIGIN_DATA")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	upstream.Config.ErrorLog = log.New(io.Discard, "", 0)
	upstream.Start()
	defer upstream.Close()
	reporter, err := reporting.New("paperboat-edge")
	if err != nil {
		t.Fatal(err)
	}
	defer reporter.Close()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = writer
	defer func() { os.Stderr = previous }()
	ctx := reporting.WithSupportReference(t.Context(), "support_5b8a43c1-574f-4c56-94e1-a1adf6fc2c83")
	handler := publicIngressHandler("infra.example.test", strings.TrimPrefix(upstream.URL, "http://"), http.NotFoundHandler(), reporter)
	request := func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "https://infra.example.test/healthz", nil).WithContext(ctx))
		return response
	}
	failed := request()
	if failed.Code != http.StatusBadGateway || !strings.Contains(failed.Body.String(), "try again") ||
		strings.Contains(failed.Body.String(), "PRIVATE") || strings.Contains(failed.Body.String(), upstream.URL) {
		t.Fatalf("upstream failure did not give safe recovery advice (status %d)", failed.Code)
	}
	failing.Store(false)
	if status := request().Code; status != http.StatusNoContent {
		t.Fatalf("recovery status=%d", status)
	}
	writer.Close()
	output, err := io.ReadAll(reader)
	reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	var fault reporting.Fault
	// The failure's fault comes first; the recovery that ended its streak follows it.
	if json.NewDecoder(strings.NewReader(string(output))).Decode(&fault) != nil || !strings.Contains(string(output), "_recovered") || fault.Code != "upstream_request_failed" || fault.Stage != "forward" || fault.SupportReference != reporting.SupportReference(ctx) || fault.SourceFile != "public_routes.go" {
		t.Fatalf("safe fault metadata missing: %s", output)
	}
	if strings.Contains(string(output), "PRIVATE") || strings.Contains(string(output), upstream.URL) {
		t.Fatal("proxy failure exported private request/origin data")
	}
}

func TestPublicIngressReportsOnlyTheBuildCommitOnTheInfrastructureHost(t *testing.T) {
	saved := buildinfo.Commit
	buildinfo.Commit = strings.Repeat("b", 40)
	t.Cleanup(func() { buildinfo.Commit = saved })
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusAccepted) })
	handler := publicIngressHandler("infra.example.test", "127.0.0.1:1", next, nil)
	for _, tc := range []struct {
		method, host string
		code         int
		body         string
	}{
		{http.MethodGet, "infra.example.test", http.StatusOK, `{"commit":"` + strings.Repeat("b", 40) + `"}`},
		{http.MethodHead, "infra.example.test", http.StatusOK, ""},
		{http.MethodPost, "infra.example.test", http.StatusNotFound, "404 page not found\n"},
		{http.MethodGet, "other.example.test", http.StatusAccepted, ""},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(tc.method, "https://"+tc.host+"/version", nil))
		if response.Code != tc.code || response.Body.String() != tc.body {
			t.Errorf("%s %s: got %d %q, want %d %q", tc.method, tc.host, response.Code, response.Body.String(), tc.code, tc.body)
		}
		if tc.code == http.StatusOK && (response.Header().Get("Content-Type") != "application/json" || response.Header().Get("Cache-Control") != "no-store") {
			t.Errorf("%s %s headers: %v", tc.method, tc.host, response.Header())
		}
	}
}
