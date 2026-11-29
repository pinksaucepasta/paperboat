package reporting

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/getsentry/sentry-go"
)

func TestIsReportTest(t *testing.T) {
	for arg, want := range map[string]bool{"-report-test": true, "--report-test": true, "report-test": false, "run": false} {
		if IsReportTest([]string{arg}) != want {
			t.Fatalf("%q want %v", arg, want)
		}
	}
	if IsReportTest(nil) {
		t.Fatal("no arguments is not a report test")
	}
}

func TestReportTestEventSurvivesSanitizingAndCarriesTheNode(t *testing.T) {
	const node = "node_01234567-89ab-4def-8123-456789abcdef"
	transport := &recordingTransport{}
	config := options("paperboat-edge", "2026.09.19.1", "https://public@example.invalid/1", transport)
	config.BeforeSend = func(event *sentry.Event, _ *sentry.EventHint) *sentry.Event {
		return sanitizeEnvironment(event, "paperboat-edge", "2026.09.19.1", "production", "", "", node)
	}
	client, err := sentry.NewClient(config)
	if err != nil {
		t.Fatal(err)
	}
	reporter := &Reporter{client: client, enabled: true, component: "paperboat-edge", localFault: func(Fault) {}}
	var out bytes.Buffer
	code := reporter.ReportTest(context.Background(), &out)
	if len(transport.events) != 1 {
		t.Fatalf("events=%d out=%s", len(transport.events), out.String())
	}
	tags := transport.events[0].Tags
	if tags["stage"] != "report_test" || tags["code"] != "report_test" || tags["outcome"] != "failed" || tags["node"] != node || !strings.HasSuffix(tags["name"], "report_test") {
		t.Fatalf("tags=%v", tags)
	}
	if !strings.Contains(out.String(), tags["support_reference"]) {
		t.Fatalf("reference not printed: %s", out.String())
	}
	if code == 0 && !strings.Contains(out.String(), "delivered") {
		t.Fatalf("code=%d out=%s", code, out.String())
	}
}

func TestReportTestDisabledExitsNonzero(t *testing.T) {
	var out bytes.Buffer
	reporter := &Reporter{component: "paperboat-relay", localFault: func(Fault) {}}
	if code := reporter.ReportTest(context.Background(), &out); code == 0 || !strings.Contains(out.String(), "disabled") {
		t.Fatalf("code=%d out=%s", code, out.String())
	}
	var none *Reporter
	if code := none.ReportTest(context.Background(), &out); code == 0 {
		t.Fatal("nil reporter reported success")
	}
}

func TestNodeTagValidationAndSanitizers(t *testing.T) {
	const node = "node_01234567-89ab-4def-8123-456789abcdef"
	t.Setenv("PAPERBOAT_SENTRY_NODE", node)
	if nodeFromEnvironment() != node {
		t.Fatal("valid node refused")
	}
	for _, bad := range []string{"node_x", "user@example.com", "NODE_01234567-89ab-4def-8123-456789abcdef", node + "x"} {
		t.Setenv("PAPERBOAT_SENTRY_NODE", bad)
		if nodeFromEnvironment() != "" {
			t.Fatalf("%q accepted", bad)
		}
	}
	tags := map[string]string{}
	addFleetTags(tags, []string{"", "", node})
	if tags["node"] != node || len(tags) != 1 {
		t.Fatalf("tags=%v", tags)
	}
	tags = map[string]string{}
	addFleetTags(tags, []string{"in-blr", "slot-01"})
	if _, ok := tags["node"]; ok || tags["region"] != "in-blr" {
		t.Fatalf("tags=%v", tags)
	}
	tx := sanitizeTransaction(&sentry.Event{Transaction: "service_lifecycle", Tags: map[string]string{"outcome": "success", "code": "ok"}}, "paperboat-edge", "r", "production", "", "", node)
	if tx == nil || tx.Tags["node"] != node {
		t.Fatalf("transaction=%+v", tx)
	}
}
