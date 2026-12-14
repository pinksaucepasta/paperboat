package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	typedhealth "github.com/pinksaucepasta/paperboat/shared/health"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile/atomicfiletest"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	hosttelemetry "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

func TestCollectTunnelHostDiagnosticsUsesLoopbackNoProxyAndStrictBounds(t *testing.T) {
	tracker, err := health.NewHealthTracker(func() time.Time { return time.Unix(100, 0).UTC() })
	if err != nil {
		t.Fatal(err)
	}
	if err := tracker.Update(typedhealth.HealthUpdate{
		Dimension: typedhealth.DimensionService, Status: typedhealth.StatusReady, Code: "ready",
		Summary: "Runtime is ready.", RepairAction: "No action is required.",
		CorrelationID: "correlation_test", Retry: typedhealth.RetryNone,
	}); err != nil {
		t.Fatal(err)
	}
	metrics, err := hosttelemetry.NewRegistry(hosttelemetry.DefaultDescriptors())
	if err != nil {
		t.Fatal(err)
	}
	if err := metrics.Record("paperboat_runtime_connector_retries_total", 1, map[string]string{"transport": "quic", "result": "connected"}); err != nil {
		t.Fatal(err)
	}
	events, err := sharedtelemetry.NewEventLog(8)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	if _, err := events.Record(sharedtelemetry.EventInput{
		At: time.Unix(100, 0).UTC(), Severity: sharedtelemetry.SeverityInfo,
		Component: typedhealth.DimensionConfig, Name: "config_applied", Code: "ready",
		Outcome: sharedtelemetry.OutcomeStateChange, Message: "Configuration applied.",
		CorrelationID: "correlation_test", Generations: sharedtelemetry.Generations{Config: 7}, Retry: typedhealth.RetryNone,
	}); err != nil {
		t.Fatal(err)
	}

	responseBody, err := json.Marshal(tunnelHostDiagnostics{
		Schema: tunnelHostDiagnosticsSchemaV1, Health: tracker.Snapshot(), Metrics: metrics.Snapshot(), Events: events.Snapshot(), DroppedEvents: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	proxyCalls := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyCalls++
		http.Error(w, "proxy must not receive loopback diagnostics", http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != tunnelHostDiagnosticsPath {
			t.Fatalf("path=%q", request.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(responseBody)
	}))
	t.Cleanup(server.Close)
	// Root ignores PAPERBOAT_RUNTIME_STATE_ROOT (statedir.UserOverride in previewRuntimeStateRoot), so the test uses
	// statedir's own runtime directory under a test base: the same for root and a login user.
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", "")
	t.Setenv(localtestroot.EnvName, t.TempDir())
	stateRoot := statedir.RuntimeDir()
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDirectory := filepath.Join(stateRoot, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	descriptor := []byte(fmt.Sprintf(`{"schema":"paperboat.worker-local/v1","listen_address":%q}`, strings.TrimPrefix(server.URL, "http://")))
	atomicfiletest.WriteOwnerOnly(t, filepath.Join(runtimeDirectory, "worker-local.json"), descriptor)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	got, err := collectTunnelHostDiagnostics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.Schema != tunnelHostDiagnosticsSchemaV1 || got.Health.ETag != tracker.Snapshot().ETag || len(got.Metrics) == 0 || len(got.Events) != 1 || got.DroppedEvents != 2 {
		t.Fatalf("diagnostics=%#v", got)
	}
	if proxyCalls != 0 {
		t.Fatalf("proxy calls=%d", proxyCalls)
	}
}

func TestCollectTunnelHostDiagnosticsRejectsUnsafeResponse(t *testing.T) {
	tests := []struct {
		name string
		body string
		want error
	}{
		{name: "unknown field", body: `{"schema":"paperboat.host-diagnostics/v1","health":{},"metrics":[],"events":[],"dropped_events":0,"token":"secret"}`, want: errTunnelHostDiagnosticsUnavailable},
		{name: "duplicate field", body: `{"schema":"paperboat.host-diagnostics/v1","schema":"paperboat.host-diagnostics/v1","health":{},"metrics":[],"events":[],"dropped_events":0}`, want: errTunnelHostDiagnosticsUnavailable},
		{name: "trailing data", body: `{"schema":"paperboat.host-diagnostics/v1","health":{},"metrics":[],"events":[],"dropped_events":0}{}`, want: errTunnelHostDiagnosticsUnavailable},
		{name: "wrong schema", body: `{"schema":"other/v1","health":{},"metrics":[],"events":[],"dropped_events":0}`, want: errTunnelHostDiagnosticsUnavailable},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			stateRoot := t.TempDir()
			runtimeDirectory := filepath.Join(stateRoot, "runtime")
			if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
				t.Fatal(err)
			}
			descriptor := []byte(fmt.Sprintf(`{"schema":"paperboat.worker-local/v1","listen_address":%q}`, strings.TrimPrefix(server.URL, "http://")))
			atomicfiletest.WriteOwnerOnly(t, filepath.Join(runtimeDirectory, "worker-local.json"), descriptor)
			t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", stateRoot)
			_, err := collectTunnelHostDiagnostics(t.Context())
			if err != test.want {
				t.Fatalf("error=%v, want %v", err, test.want)
			}
		})
	}
}

func TestTunnelDoctorBundleIncludesTypedHostDiagnosticsAndEvidence(t *testing.T) {
	deps := defaultTunnelDependencies()
	deps.localReport = func(context.Context) (localDoctorReport, error) {
		return localDoctorReport{HostRuntime: "ready", IdentityState: "available", CredentialState: "available"}, nil
	}
	deps.dnsReady = func(context.Context) bool { return true }
	tracker, err := health.NewHealthTracker(func() time.Time { return time.Unix(100, 0).UTC() })
	if err != nil {
		t.Fatal(err)
	}
	if err := tracker.Update(typedhealth.HealthUpdate{
		Dimension: typedhealth.DimensionService, Status: typedhealth.StatusReady, Code: "ready",
		Summary: "Runtime is ready.", RepairAction: "No action is required.", CorrelationID: "correlation_test", Retry: typedhealth.RetryNone,
	}); err != nil {
		t.Fatal(err)
	}
	metrics, err := hosttelemetry.NewRegistry(hosttelemetry.DefaultDescriptors())
	if err != nil {
		t.Fatal(err)
	}
	if err := metrics.Record("paperboat_runtime_connector_retries_total", 1, map[string]string{"transport": "tcp_mux", "result": "connected"}); err != nil {
		t.Fatal(err)
	}
	events, err := sharedtelemetry.NewEventLog(8)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	if _, err := events.Record(sharedtelemetry.EventInput{
		At: time.Unix(100, 0).UTC(), Severity: sharedtelemetry.SeverityInfo, Component: typedhealth.DimensionConfig,
		Name: "config_applied", Code: "ready", Outcome: sharedtelemetry.OutcomeStateChange, Message: "Configuration applied.",
		CorrelationID: "correlation_test", Generations: sharedtelemetry.Generations{Config: 7}, Retry: typedhealth.RetryNone,
	}); err != nil {
		t.Fatal(err)
	}
	deps.hostDiagnostics = func(context.Context) (tunnelHostDiagnostics, error) {
		return tunnelHostDiagnostics{Schema: tunnelHostDiagnosticsSchemaV1, Health: tracker.Snapshot(), Metrics: metrics.Snapshot(), Events: events.Snapshot()}, nil
	}
	dimension := api.TunnelHealthDimension{Status: "healthy", Code: "ready"}
	tunnelHealth := api.TunnelHealth{Schema: api.TunnelV1Schema, Kind: "health", ResourceKind: "tunnel", ResourceID: "tun_1", OverallCode: "ready", Summary: "Tunnel is ready.", RepairAction: "none", Since: time.Unix(1, 0).UTC(), Dimensions: tunnelv1.HealthDimensions{Service: dimension, Edge: dimension, Config: dimension, Route: dimension, Origin: dimension, DNS: dimension, Certificate: dimension, Access: dimension, Update: dimension}}
	builder, preview, err := buildTunnelDoctorBundle(deps.context(t.Context()), tunnelHealth, tunnelDoctorBundleDefaultBytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Manifest.Items) != 3 {
		t.Fatalf("items=%#v", preview.Manifest.Items)
	}
	// Preview.Bytes is deleted; read the written bundle back through the live Builder.Write.
	bundlePath := filepath.Join(realCommandTempDir(t), "bundle.json")
	if _, err := builder.Write(deps.context(t.Context()), preview, bundlePath); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`"path":"diagnostics/host-runtime.json"`)) {
		t.Fatalf("host diagnostics item missing: %s", body)
	}
	if bytes.Contains(body, []byte(`"code":"configuration_generation","status":"unavailable"`)) || bytes.Contains(body, []byte(`"code":"transport_fallback","status":"unavailable"`)) {
		t.Fatalf("typed evidence remained unavailable: %s", body)
	}
}
