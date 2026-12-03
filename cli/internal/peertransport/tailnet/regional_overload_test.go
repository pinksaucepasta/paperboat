package tailnet

import (
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/relay/derpquic"
)

// A relay that ends its carriers for a shutdown or drain answers the redial with ErrOverload. That counts as a
// refusal, so a bound pair leaves the selected node at once for the backup (selected_node_unreachable), instead
// of keeping it for regionalHeardWindow as a possibly lost probe (selected_node_missed, the 8 s freeze).
func TestOverloadedSelectedRelayIsLeftAtOnce(t *testing.T) {
	if !relayRefused(fmt.Errorf("prepare relay: %w", derpquic.ErrOverload)) {
		t.Fatal("ErrOverload is not treated as a refusal")
	}
	if relayRefused(fmt.Errorf("prepare relay: timeout")) {
		t.Fatal("a lost probe is treated as a refusal")
	}
	now := time.Now()
	var s regionalSelection
	a := regionalScore{node: RegionalNode{NodeID: "a", Region: "r", FailureDomain: "da"}, rtt: 10 * time.Millisecond}
	b := regionalScore{node: RegionalNode{NodeID: "b", Region: "r", FailureDomain: "db"}, rtt: 20 * time.Millisecond}
	if chosen, _ := s.choose(now, []regionalScore{a, b}, false); chosen.node.NodeID != "a" {
		t.Fatalf("initial choice %q, want a", chosen.node.NodeID)
	}
	s.commit("a", now)
	// a refused (mayMiss false): the next sweep, 1 s later, moves to b at once.
	chosen, reason := s.choose(now.Add(time.Second), []regionalScore{b}, !relayRefused(derpquic.ErrOverload))
	if chosen.node.NodeID != "b" || reason != "selected_node_unreachable" {
		t.Fatalf("after a refused: %q (%s), want b (selected_node_unreachable)", chosen.node.NodeID, reason)
	}
}
