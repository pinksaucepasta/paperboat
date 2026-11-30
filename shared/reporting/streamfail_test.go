package reporting

import (
	"fmt"
	"testing"
	"time"
)

func TestStreamFailureLogLimitsEachRouteAndCountsWhatItHeld(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	log := NewStreamFailureLog()
	log.guard.now = func() time.Time { return now }
	failure := StreamFailure{Stream: "visitor_http", Route: "route_a", Reason: "timeout", BytesIn: 3, BytesOut: 5, Duration: 1500 * time.Millisecond}
	for i := range streamBurst {
		if _, ok := log.Attrs(failure); !ok {
			t.Fatalf("line %d refused inside the burst", i)
		}
	}
	for range 7 {
		if _, ok := log.Attrs(failure); ok {
			t.Fatal("line admitted over the route's rate")
		}
	}
	other := failure
	other.Route = "route_b"
	attrs, ok := log.Attrs(other, "status", 502)
	if !ok {
		t.Fatal("another route shares the first route's allowance")
	}
	want := "[stream visitor_http route_id route_b reason timeout bytes_in 3 bytes_out 5 duration_ms 1500 status 502]"
	if got := fmt.Sprint(attrs); got != want {
		t.Fatalf("attrs = %s, want %s", got, want)
	}
	now = now.Add(10 * time.Second)
	attrs, ok = log.Attrs(failure)
	if !ok {
		t.Fatal("no line after the refill")
	}
	if got := fmt.Sprint(attrs); got != "[stream visitor_http route_id route_a reason timeout bytes_in 3 bytes_out 5 duration_ms 1500 suppressed 7]" {
		t.Fatalf("attrs = %s", got)
	}
	attrs, ok = log.Attrs(StreamFailure{Stream: "peer_quic", Reason: "idle_timeout"})
	if got := fmt.Sprint(attrs); !ok || got != "[stream peer_quic reason idle_timeout bytes_in 0 bytes_out 0 duration_ms 0]" {
		t.Fatalf("attrs without a route = %s", got)
	}
}

func TestStreamFailureLogBoundsAllRoutesAndRememberedKeys(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	log := NewStreamFailureLog()
	log.guard.now = func() time.Time { return now }
	admitted := 0
	for i := range streamKeys + 500 {
		if _, ok := log.Attrs(StreamFailure{Stream: "visitor_http", Route: fmt.Sprintf("route_%d", i), Reason: "timeout"}); ok {
			admitted++
		}
	}
	if admitted != streamBudget {
		t.Fatalf("admitted = %d, want the process budget %d", admitted, streamBudget)
	}
	if len(log.guard.state.Keys) > streamKeys {
		t.Fatalf("remembered %d routes, bound %d", len(log.guard.state.Keys), streamKeys)
	}
}
