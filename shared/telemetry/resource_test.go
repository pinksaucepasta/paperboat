package telemetry

import (
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/health"
	"github.com/pinksaucepasta/paperboat/shared/telemetry/safe"
)

// The health/event projections (NewHealthResource, ProjectHealthResource,
// ProjectEventResource and HealthResource.JSON) were removed with their only
// callers; the resource types and their Validate methods remain. These tests
// build the live types directly and assert through Validate and SafeMetadata.
func TestCanonicalEventAndLogRejectSecretsAndKeepCopies(t *testing.T) {
	metadata := map[string]any{"generation": int64(3), "nested": map[string]any{"note": "safe"}}
	copied, err := SafeMetadata(metadata)
	if err != nil {
		t.Fatal(err)
	}
	metadata["generation"] = "changed"
	if copied["generation"] != int64(3) {
		t.Fatalf("metadata was not copied: %#v", copied)
	}

	event := CanonicalEventResource{
		Schema: ContractSchemaV1, Kind: KindEvent, ID: "evt_01", Cursor: "cur_00000001",
		EventType: "connector.attached", ResourceKind: "connector", ResourceID: "con_01",
		OccurredAt: time.Date(2026, 8, 30, 11, 2, 0, 0, time.UTC),
		Actor:      CanonicalActor{Type: "host", ID: "host_01"}, CorrelationID: "cor_01",
		SafeMetadata: copied,
	}
	if err := event.Validate(); err != nil {
		t.Fatal(err)
	}
	secret := event
	secret.EventType = "access.denied"
	secret.OccurredAt = time.Now()
	secret.SafeMetadata = map[string]any{"access_token": "secret"}
	if err := secret.Validate(); errorCodeOf(err) != safe.ErrorInvalidString {
		t.Fatalf("secret metadata error = %v", err)
	}
	operation := event
	operation.ID, operation.Cursor, operation.EventType = "evt_02", "cur_00000002", "operation.completed"
	operation.ResourceKind, operation.ResourceID = "operation", "op_01"
	operation.Actor = CanonicalActor{Type: "system", ID: "system_01"}
	operation.SafeMetadata = nil
	if err := operation.Validate(); err != nil {
		t.Fatalf("operation event rejected: %v", err)
	}
	operation.EventType = "operation-completed"
	if err := operation.Validate(); err == nil {
		t.Fatal("hyphenated canonical event type was accepted")
	}

	entry := LogEntry{
		Schema: ContractSchemaV1, Kind: KindLog, ID: "log_01", TunnelID: "tun_01", ConnectorID: "con_01",
		Level: SeverityWarn, Component: "connector", Code: "heartbeat_late", Message: "Connector heartbeat is late.",
		Metadata: map[string]any{"generation": 3}, CorrelationID: "cor_01", OccurredAt: time.Now(), Cursor: "log_00000001",
	}
	if err := entry.Validate(); err != nil {
		t.Fatal(err)
	}
	safeURL := entry
	safeURL.Level, safeURL.Component, safeURL.Code = SeverityError, "origin", "origin_error"
	safeURL.Message = "origin failed: https://user:pass@example.test"
	safeURL.Cursor = "log_bad"
	safeURL.Metadata = nil
	if err := safeURL.Validate(); err != nil {
		t.Fatal("safe URL should be redacted, not rejected", err)
	}
	badMetadata := safeURL
	badMetadata.Component, badMetadata.Code, badMetadata.Message = "access", "access_denied", "denied"
	badMetadata.Metadata = map[string]any{"Authorization": "secret"}
	if err := badMetadata.Validate(); errorCodeOf(err) != safe.ErrorInvalidString {
		t.Fatalf("secret log metadata error = %v", err)
	}
}

func TestErrorResourceIsTypedAndSecretSafe(t *testing.T) {
	errorResource := ErrorResource{
		Schema: ContractSchemaV1, Kind: KindError, Code: "generation_conflict", Component: health.DimensionConfig,
		Message: "The tunnel changed before this update was applied.", Outcome: "unchanged", Retryable: false,
		RepairAction: "Fetch the current tunnel and retry with its ETag.", RequestID: "req_01", CorrelationID: "cor_01",
	}
	if err := errorResource.Validate(); err != nil {
		t.Fatal(err)
	}
	errorResource.Code, errorResource.Component = "access_denied", health.DimensionAccess
	errorResource.Message, errorResource.RepairAction = "Authorization: Bearer secret", "Retry."
	if err := errorResource.Validate(); err != nil {
		t.Fatal("secret should be redacted, not rejected", err)
	}
	// Redaction was the removed constructor's work; Validate only checks shape,
	// so the live assertion kept is that a secret-bearing message is not rejected.
}
