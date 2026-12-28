package runtimeattachment

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/edgeplacement"
	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
)

// The daemon's one time of a machine that is a relay and an edge counts for both, and its other relays are reported with it. When no
// daemon answers, the service measures itself.
func TestTheDaemonMeasuresTheEdges(t *testing.T) {
	service := newRuntimeAttachmentTestService(t, nil)
	service.probeDial = func(context.Context, string) error { return nil }
	candidates := []edgeplacement.Candidate{
		{NodeID: "edge-both", ProcessEpoch: "epoch-1", Region: "a", ProbeAddress: "192.0.2.1:443", RelayNodeID: "relay-both"},
		{NodeID: "edge-alone", ProcessEpoch: "epoch-2", Region: "b", ProbeAddress: "192.0.2.2:7272"},
	}
	var asked []netlatency.Target
	var failure error
	service.config.Measure = func(_ context.Context, nodes []netlatency.Target) ([]netlatency.Measurement, error) {
		asked = nodes
		return []netlatency.Measurement{{NodeID: "relay-both", RTTMillis: 12}, {NodeID: "edge-alone", RTTMillis: 30}, {NodeID: "relay-far", RTTMillis: 90}}, failure
	}
	measured, err := service.measure(t.Context(), candidates)
	if err != nil || len(measured) != 2 || measured[0].RTT.Milliseconds() != 12 || measured[1].RTT.Milliseconds() != 30 {
		t.Fatalf("measured %+v, %v", measured, err)
	}
	if len(asked) != 2 || asked[0] != (netlatency.Target{NodeID: "relay-both", Address: "192.0.2.1:443"}) || asked[1].NodeID != "edge-alone" {
		t.Fatalf("asked for %+v", asked)
	}
	if len(service.latency) != 2 || service.latency[0].NodeID != "edge-both" || len(service.relayLatency) != 2 || service.relayLatency[0].NodeID != "relay-both" || service.relayLatency[1].NodeID != "relay-far" {
		t.Fatalf("report: edges %+v, relays %+v", service.latency, service.relayLatency)
	}
	failure = errors.New("no daemon")
	if measured, err = service.measure(t.Context(), candidates); err != nil || len(measured) != 2 || len(service.relayLatency) != 1 || service.relayLatency[0].NodeID != "relay-both" {
		t.Fatalf("without a daemon: %+v, relays %+v, %v", measured, service.relayLatency, err)
	}
}
