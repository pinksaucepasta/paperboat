package telemetry

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/health"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/telemetry/safe"
)

func TestProducerRecordsTypedSignalsWithSafeIdentity(t *testing.T) {
	at := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	events, err := sharedtelemetry.NewEventLogWithQueue(128, 128)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	lifecycle := &LifecycleEventLog{capacity: 32, events: make([]LifecycleEvent, 0, 32)}
	defer lifecycle.Close()
	healthTracker, err := NewHealthTracker(func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	producer := &Producer{
		Metrics:         NewMetrics(),
		Events:          events,
		Health:          healthTracker,
		LifecycleEvents: lifecycle,
		Now:             func() time.Time { return at },
	}

	identity := ProducerIdentity{
		RequestID: "req_01", CorrelationID: "cor_01", ResourceKind: "route", ResourceID: "route_01",
		OperationKind: "verify", OperationID: "op_01", ActorType: "system", ActorID: "actor_01",
		IDs: sharedtelemetry.SafeIDs{DomainID: "domain_01", RouteID: "route_01"},
	}
	if err := producer.RecordCertificateLifecycle(CertificateLifecycleInput{
		Operation: CertificateRenew, Outcome: CertificateSucceeded, Identity: identity,
	}); err != nil {
		t.Fatal(err)
	}
	if err := producer.RecordPreviewCleanup(PreviewCleanupInput{
		Outcome: PreviewCleanupAlreadyClean, Identity: identity,
	}); err != nil {
		t.Fatal(err)
	}
	if err := events.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	if got := len(events.Snapshot()); got != 2 {
		t.Fatalf("event count = %d, want 2", got)
	}
	if got := len(lifecycle.Snapshot()); got != 2 {
		t.Fatalf("lifecycle count = %d, want 2", got)
	}
	for _, event := range events.Snapshot() {
		if event.RequestID != "req_01" || event.CorrelationID != "cor_01" {
			t.Fatalf("identity was not preserved: %#v", event)
		}
		if err := event.Validate(); err != nil {
			t.Fatalf("invalid event: %v", err)
		}
	}
	for _, event := range lifecycle.Snapshot() {
		if event.RequestID != "req_01" || event.CorrelationID != "cor_01" || event.Operation.ID != "op_01" {
			t.Fatalf("lifecycle identity was not preserved: %#v", event)
		}
		if err := event.Validate(); err != nil {
			t.Fatalf("invalid lifecycle event: %v", err)
		}
	}

	if got := healthTracker.Snapshot().Dimensions.Route.Status; got != health.StatusReady {
		t.Fatalf("route status after recovery = %s, want %s", got, health.StatusReady)
	}
	body, err := producer.Metrics.JSON()
	if err != nil || !json.Valid(body) {
		t.Fatalf("metrics JSON = %s, err=%v", body, err)
	}
	second, _ := producer.Metrics.JSON()
	if string(second) != string(body) {
		t.Fatalf("metrics JSON is not deterministic: %s vs %s", body, second)
	}
}

func TestProducerFailuresRecoverAndNeverRecordRawInput(t *testing.T) {
	at := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	events, err := sharedtelemetry.NewEventLogWithQueue(32, 32)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	healthTracker, err := NewHealthTracker(func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	producer := &Producer{Metrics: NewMetrics(), Events: events, Health: healthTracker, Now: func() time.Time { return at }}
	unsafe := ProducerIdentity{
		RequestID: "https://alice:password@example.test/path", CorrelationID: "customer.example.test",
		ResourceKind: "route", ResourceID: "customer.example.test", OperationID: "Bearer-secret",
		IDs: sharedtelemetry.SafeIDs{RouteID: "customer.example.test", RequestID: "token=never"},
	}
	if err := producer.RecordPreviewCleanup(PreviewCleanupInput{
		Outcome:  PreviewCleanupFailed,
		Identity: unsafe,
	}); err != nil {
		t.Fatal(err)
	}
	if err := events.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, event := range events.Snapshot() {
		body, err := event.JSON()
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"alice", "password", "example.test", "Bearer", "token=never", "customer.example"} {
			if strings.Contains(string(body), forbidden) {
				t.Fatalf("raw input %q leaked in %s", forbidden, body)
			}
		}
		if event.RequestID != "" || event.CorrelationID == "customer.example.test" {
			t.Fatalf("unsafe identity was retained: %#v", event)
		}
	}
	if got := healthTracker.Snapshot().Dimensions.Route.Status; got != health.StatusDegraded {
		t.Fatalf("route failure status = %s, want %s", got, health.StatusDegraded)
	}
}

func TestProducerUsesOnlyFiniteMetricLabels(t *testing.T) {
	metrics := NewMetricsWithLimit(1)
	producer := &Producer{Metrics: metrics, Now: func() time.Time { return time.Unix(1, 0).UTC() }}
	if err := producer.RecordCertificateLifecycle(CertificateLifecycleInput{
		Operation: CertificateIssue, Outcome: CertificateSucceeded,
	}); err != nil {
		t.Fatal(err)
	}
	// A second descriptor series is rejected by the core cardinality guard. No
	// caller value is ever used as a label, even when the safe enum is invalid.
	if err := producer.RecordCertificateLifecycle(CertificateLifecycleInput{
		Operation: CertificateRenew, Outcome: CertificateFailed,
	}); errorCodeOf(err) != safe.ErrorMetricCardinality {
		t.Fatalf("cardinality error = %v, want %s", err, safe.ErrorMetricCardinality)
	}
	for _, descriptor := range MetricDescriptors() {
		for _, label := range descriptor.Labels {
			for _, value := range label.AllowedValues {
				if strings.ContainsAny(value, "/:@") || strings.Contains(value, ".") {
					t.Fatalf("unsafe finite label %q on %s", value, descriptor.Name)
				}
			}
		}
	}
}
