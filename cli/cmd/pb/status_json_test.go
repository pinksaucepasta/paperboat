package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

func TestStatusJSONShowsTheHomeRelayRegionOnly(t *testing.T) {
	snapshot := localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, DaemonState: "ready",
		HomeRelay: &localapi.HomeRelay{NodeID: "relay_fra_2", Region: "eu-central"}}
	var out bytes.Buffer
	if err := writeStatusJSON(&out, snapshot, nil); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if string(decoded["home_relay"]) != `{"region":"eu-central"}` {
		t.Fatalf("home_relay = %s", decoded["home_relay"])
	}
	if strings.Contains(out.String(), "node_id") || strings.Contains(out.String(), "relay_fra_2") {
		t.Fatalf("pb status --json shows a relay node id: %s", out.String())
	}
	if snapshot.HomeRelay.NodeID != "relay_fra_2" {
		t.Fatal("the daemon's snapshot lost the node id")
	}
	out.Reset()
	snapshot.HomeRelay = nil
	if err := writeStatusJSON(&out, snapshot, nil); err != nil || strings.Contains(out.String(), "home_relay") {
		t.Fatalf("no home relay: err=%v %s", err, out.String())
	}
}

// A quiet error tracker and dropped reports must be told apart from pb status --json.
func TestStatusJSONShowsDroppedReportCounts(t *testing.T) {
	var out bytes.Buffer
	report := &procdiag.Report{Daemon: &procdiag.Drops{ReportingEnabled: true, ErrorsFloodLimited: 7}, Worker: &procdiag.Drops{DiagnosticLogQueue: 3}}
	if err := writeStatusJSON(&out, localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, DaemonState: "ready"}, report); err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Drops map[string]map[string]any `json:"reporting_drops"`
	}
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Drops["daemon"]["errors_flood_limited"] != 7.0 || decoded.Drops["daemon"]["reporting_enabled"] != true || decoded.Drops["worker"]["diagnostic_log_queue"] != 3.0 {
		t.Fatalf("reporting_drops = %s", out.String())
	}
	if _, present := decoded.Drops["hostd"]; present {
		t.Fatalf("a hostd that did not answer is listed: %s", out.String())
	}
}
