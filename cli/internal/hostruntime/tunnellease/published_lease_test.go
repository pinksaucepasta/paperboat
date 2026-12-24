package tunnellease

import (
	"testing"
	"time"
)

func TestPublishedLeaseNeedsEveryDimensionButTheOrigin(t *testing.T) {
	now := time.Now().UTC()
	down := Lease{Endpoint: "https://ready-otter.example.test", EndpointState: "ready", State: "origin_unavailable", LeaseDeadline: now.Add(time.Hour)}
	if !isPublishedLease(down) {
		t.Fatal("origin_unavailable with a ready endpoint must be published")
	}
	for name, mutate := range map[string]func(*Lease){
		"no endpoint": func(l *Lease) { l.Endpoint, l.EndpointState = "", "custom_domain_not_ready" },
		"connecting":  func(l *Lease) { l.State = "connecting" },
	} {
		lease := down
		mutate(&lease)
		if isPublishedLease(lease) {
			t.Fatalf("%s: lease must not be published", name)
		}
	}
}
