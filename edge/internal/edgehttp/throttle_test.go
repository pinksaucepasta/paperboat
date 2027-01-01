package edgehttp

import (
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// The server learns what a slowed workspace asks of this edge, and what was held back; an idle one is named too, a terminal's cap not.
func TestThrottlesReportWhatIsAskedOfThem(t *testing.T) {
	throttles := newThrottles()
	throttles.Set([]connectorprotocol.IngressThrottle{
		{Hostname: "busy.example.test", Workspace: "personal:busy", BytesPerSecond: 1024},
		{Hostname: "idle.example.test", Workspace: "personal:idle", BytesPerSecond: 1024},
		{Hostname: "shell.example.test", Workspace: "personal:busy", BytesPerSecond: 1024, Terminal: true},
	})
	start := time.Now()
	throttles.Demand(start)
	throttles.Reserve("busy.example.test", ingressPacingChunk) // the bucket is full: this passes
	throttles.Reserve("busy.example.test", ingressPacingChunk)
	throttles.Reserve("shell.example.test", 5)
	got := throttles.Demand(start.Add(2 * time.Second))
	if busy := got["personal:busy"]; busy.Offered != ingressPacingChunk || busy.Held != ingressPacingChunk/2 {
		t.Fatalf("busy workspace: %+v", busy)
	}
	if idle, listed := got["personal:idle"]; !listed || idle.Offered != 0 || len(got) != 2 {
		t.Fatalf("demand = %+v", got)
	}
	if again := throttles.Demand(start.Add(4 * time.Second)); again["personal:busy"].Offered != 0 {
		t.Fatalf("counted twice: %+v", again)
	}
}
