//go:build linux

package appcore

import "testing"

// next returns the next "transfers" event, skipping the per-transfer ones.
func nextTransfers(t *testing.T, p *eventPlatform) map[string]any {
	t.Helper()
	for {
		select {
		case e := <-p.events:
			if e["type"] == "transfers" {
				return e
			}
		default:
			t.Fatal("no transfers event")
		}
	}
}

func noMoreTransfers(t *testing.T, p *eventPlatform) {
	t.Helper()
	for {
		select {
		case e := <-p.events:
			if e["type"] == "transfers" {
				t.Fatalf("unexpected transfers event %v", e)
			}
		default:
			return
		}
	}
}

func transferFields(id, state string, sent, size int64, incoming bool) map[string]any {
	return map[string]any{"transferId": id, "name": id + ".bin", "sent": sent, "size": size, "state": state, "incoming": incoming}
}

// The Android service starts while "active" is above 0 and stops at 0: every way a transfer ends must bring it down.
func TestTransfersEventFollowsWhatIsMoving(t *testing.T) {
	c, p := sendCore(t)
	c.emitTransfer(transferFields("a", "preparing", 0, 0, false))
	if e := nextTransfers(t, p); e["active"] != float64(1) || e["outgoing"] != float64(1) || e["name"] != "a.bin" {
		t.Fatalf("one send: %v", e)
	}
	c.emitTransfer(transferFields("b", "sending", 5, 100, true))
	if e := nextTransfers(t, p); e["active"] != float64(2) || e["incoming"] != float64(1) || e["sent"] != float64(5) || e["size"] != float64(100) || e["name"] != nil {
		t.Fatalf("a send and a receive: %v", e)
	}
	c.emitTransfer(transferFields("b", "sending", 50, 100, true))
	noMoreTransfers(t, p) // byte totals are rate limited
	c.emitTransfer(transferFields("a", "done", 0, 0, false))
	if e := nextTransfers(t, p); e["active"] != float64(1) || e["sent"] != float64(50) || e["name"] != "b.bin" {
		t.Fatalf("one done: %v", e)
	}
	c.emitTransfer(transferFields("b", "failed", 50, 100, true))
	if e := nextTransfers(t, p); e["active"] != float64(0) {
		t.Fatalf("a failed transfer waits for Retry, it does not keep the service: %v", e)
	}
	c.emitTransfer(transferFields("c", "sending", 1, 9, true))
	nextTransfers(t, p)
	c.forgetLive("c") // a background receive cut short has no final event
	if e := nextTransfers(t, p); e["active"] != float64(0) {
		t.Fatalf("forgotten: %v", e)
	}
	c.forgetLive("c")
	noMoreTransfers(t, p)
}
