package tailnet

import "testing"

// The engine advertises its first relay region as home, so the home must be the relay regional recovery selected,
// not the alphabetically first one as nodes arrive sorted by region name: peers would send their first packets to
// a relay this machine had not chosen.
func TestAdvertisedHomeIsTheSelectedRelay(t *testing.T) {
	nodes := []RegionalNode{{NodeID: "relay-a", Region: "ap-1"}, {NodeID: "relay-b", Region: "ap-2"}}
	regions := relayRegionsSelectedFirst(nodes, "relay-b")
	if len(regions) != 2 || regions[0].RegionID != regionalID("relay-b") || regions[1].RegionID != regionalID("relay-a") {
		t.Fatalf("regions = %v, want relay-b first then relay-a", []int{int(regions[0].RegionID), int(regions[1].RegionID)})
	}
	if regions = relayRegionsSelectedFirst(nodes, ""); regions[0].RegionID != regionalID("relay-a") || len(regions) != 2 {
		t.Fatal("without a selection the region order changed or a region was dropped")
	}
}
