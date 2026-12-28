package peersessions

import (
	"fmt"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

// 12 regions of 8 relays are more than one signed list names: every region is in it, both ends get the same relays whatever their load, and
// the order inside a region stays the load's.
func TestEveryRelayRegionIsInTheList(t *testing.T) {
	var rows []relayNodeRow
	for i := range 96 {
		rows = append(rows, relayNodeRow{id: fmt.Sprintf("node_%02d", i), region: fmt.Sprintf("region_%02d", i/8)})
	}
	ids := func(rows []relayNodeRow) (out []string, regions map[string]int) {
		regions = map[string]int{}
		for _, n := range rows {
			out = append(out, n.id)
			regions[n.region]++
		}
		return out, regions
	}
	other := slices.Clone(rows)
	for r := range 12 {
		slices.Reverse(other[r*8 : r*8+8])
	}
	first, regions := ids(everyRegion(rows, peernetwork.MaxRegionalCandidates))
	second, _ := ids(everyRegion(other, peernetwork.MaxRegionalCandidates))
	if len(first) != peernetwork.MaxRegionalCandidates || len(regions) != 12 {
		t.Fatalf("%d relays of %d regions", len(first), len(regions))
	}
	if second[0] <= second[1] {
		t.Fatalf("the order inside a region changed: %v", second)
	}
	slices.Sort(first)
	slices.Sort(second)
	if !slices.Equal(first, second) {
		t.Fatalf("another load gives other relays: %v, %v", first, second)
	}
}
