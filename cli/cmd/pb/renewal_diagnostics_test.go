package main

import (
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
)

// G-32: the renewal lines with reason and error_class reached no log on a host (no stderr; diagnostics dropped the
// message and attrs; telemetry forwards only errors). Both lines keep their bounded fields in the diagnostics record.
func TestRenewalAttemptFieldsReachDiagnostics(t *testing.T) {
	recorder := diagnostics.NewMemoryRecorder()
	handler := processDiagnosticHandler{recorder: recorder, component: "paperboat-daemon"}
	pc := reflect.ValueOf((*enrollment.RenewingTokenSource).Renew).Pointer()
	attempt := slog.NewRecord(time.Now(), slog.LevelInfo, "identity renewal attempt", pc)
	attempt.Add("reason", "generation", "after_backoff", true, "first_in_process", true, "credential", "PRIVATE-credential")
	failed := slog.NewRecord(time.Now(), slog.LevelWarn, "identity renewal failed locally", pc)
	failed.Add("reason", "generation", "error_class", "connect", "caller_canceled", false, "url", "https://PRIVATE.example")
	for _, record := range []slog.Record{attempt, failed} {
		if err := handler.Handle(t.Context(), record); err != nil {
			t.Fatal(err)
		}
	}
	events := recorder.Recent()
	if len(events) != 2 {
		t.Fatalf("events=%d", len(events))
	}
	want := []map[string]string{
		{"reason": "generation", "after_backoff": "true", "first_in_process": "true"},
		{"reason": "generation", "error_class": "connect", "caller_canceled": "false"},
	}
	for i, event := range events {
		if event.Code != "reconnect_transport" {
			t.Fatalf("event %d code=%q fields=%v", i, event.Code, event.Fields)
		}
		for key, value := range want[i] {
			if event.Fields[key] != value {
				t.Errorf("event %d %s=%q, want %q (fields %v)", i, key, event.Fields[key], value, event.Fields)
			}
		}
		for key, value := range event.Fields {
			if strings.Contains(key+value, "PRIVATE") {
				t.Fatalf("event %d retained a private attribute: %v", i, event.Fields)
			}
		}
	}
}
