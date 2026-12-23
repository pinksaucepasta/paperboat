package tunnellease

import (
	"testing"
	"time"
)

func TestPublishedLeaseNeedsEveryDimensionButTheOrigin(t *testing.T) {
	now := time.Now().UTC()
	down := Lease{Endpoint: "https://ready-otter.example.test", EndpointState: "ready", State: "origin_unavailable", AllocationState: "ready", EdgeState: "ready", OriginState: "unavailable", LeaseDeadline: now.Add(time.Hour)}
	if !isPublishedLease(down) || isReadyLease(down) {
		t.Fatal("origin_unavailable with every other dimension ready must be published but not ready")
	}
	for name, mutate := range map[string]func(*Lease){
		"edge pending":       func(l *Lease) { l.EdgeState = "pending" },
		"allocation pending": func(l *Lease) { l.AllocationState = "pending" },
		"no endpoint":        func(l *Lease) { l.Endpoint, l.EndpointState = "", "custom_domain_not_ready" },
		"connecting":         func(l *Lease) { l.State = "connecting" },
		"origin unknown":     func(l *Lease) { l.OriginState = "unknown" },
	} {
		lease := down
		mutate(&lease)
		if isPublishedLease(lease) {
			t.Fatalf("%s: lease must not be published", name)
		}
	}
}
