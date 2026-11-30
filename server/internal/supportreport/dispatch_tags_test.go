package supportreport

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/getsentry/sentry-go"
)

type taggedDispatchError map[string]string

func (taggedDispatchError) Error() string                     { return "dispatch failed" }
func (e taggedDispatchError) DispatchTags() map[string]string { return e }

func TestFaultEventCarriesOnlyBoundedDispatchTags(t *testing.T) {
	cause := WithDiagnosticStatus(503, errors.Join(fmt.Errorf("create: %w", taggedDispatchError{
		"dispatch_stage": "tls", "dispatch_edge_ip": "2001:db8::1", "dispatch_tls_ms": "9000",
		"dispatch_edge_node_id": "not allowed value", "account_email": "someone@example.test",
	}), context.DeadlineExceeded))
	ctx := WithFailureIdentity(context.Background(), "", "", NewReference())
	event := NewFaultEvent(ProjectFault(ctx, "paperboat-server", "http_other", "http_handler", "control_unavailable", cause), &sentry.Stacktrace{})
	if event == nil {
		t.Fatal("event was rejected")
	}
	if event.Tags["dispatch_stage"] != "tls" || event.Tags["dispatch_edge_ip"] != "2001:db8::1" || event.Tags["dispatch_tls_ms"] != "9000" {
		t.Fatalf("tags = %v", event.Tags)
	}
	for _, key := range []string{"dispatch_edge_node_id", "account_email"} {
		if value, ok := event.Tags[key]; ok {
			t.Fatalf("unsafe tag %s=%q", key, value)
		}
	}
	again := SanitizeFaultEvent(event)
	if again == nil || again.Tags["dispatch_stage"] != "tls" {
		t.Fatal("dispatch tags did not survive the send filter")
	}
}
