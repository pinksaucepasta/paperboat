package containers

import (
	"testing"
	"time"
)

// pbh waits for a replaced edge's whole shutdown (edge default -shutdown-timeout 2 m, drain 60 s);
// a shorter wait would remove the next container while the serving one still drains.
func TestHandoverOutlastsTheEdgeShutdown(t *testing.T) {
	const edgeShutdown = 2 * time.Minute
	if DrainTimeout <= edgeShutdown {
		t.Fatalf("DrainTimeout %v must exceed the edge shutdown %v", DrainTimeout, edgeShutdown)
	}
	if HandoverTimeout != StartupTimeout+DrainTimeout {
		t.Fatalf("HandoverTimeout %v", HandoverTimeout)
	}
}
