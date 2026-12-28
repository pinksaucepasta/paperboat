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
	first, regions := ids(answerRelays(rows, "", nil))
	second, _ := ids(answerRelays(other, "", nil))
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

// A team with many relays pushes neither the relays of a login's own workspace out of its answer, nor the ones it meets machines at, and
// both sides find the same relay of the team although their lists are cut differently.
func TestATeamsRelaysPushNoneOut(t *testing.T) {
	var login, machine []relayNodeRow
	for i := range 90 {
		n := relayNodeRow{id: fmt.Sprintf("a_team_%02d", i), region: fmt.Sprintf("a_%02d", i/3), relay: true, selfHosted: true, onlyTeams: true, teams: []string{"team"}}
		login, machine = append(login, n), append(machine, n)
	}
	for i := range 3 {
		login = append(login, relayNodeRow{id: fmt.Sprintf("z_login_%d", i), region: "z", relay: true})
		machine = append(machine, relayNodeRow{id: fmt.Sprintf("z_machine_%d", i), region: "z", relay: true})
	}
	names := func(rows []relayNodeRow, id string) bool {
		return slices.ContainsFunc(rows, func(n relayNodeRow) bool { return n.id == id })
	}
	for i := range 20 {
		id := fmt.Sprintf("machine_%d", i)
		shared := networkPeer{teams: []string{"team"}, shared: true}
		shared.Identity.EndpointID, shared.Identity.HomeRelay = id, "z_machine_0"
		loginDoc := &policyDoc{peers: []networkPeer{shared}}
		loginDoc.self.Role = peernetwork.RoleCLI
		ofLogin, peers := meetOnTeamRelays(login, loginDoc)
		machineDoc := &policyDoc{peers: []networkPeer{{teams: []string{"team"}}}}
		machineDoc.self.Role, machineDoc.self.EndpointID, machineDoc.self.HomeRelay = peernetwork.RoleMachine, id, "z_machine_0"
		ofMachine, _ := meetOnTeamRelays(machine, machineDoc)
		meet := peers[0].Identity.HomeRelay
		at := slices.IndexFunc(ofMachine, func(n relayNodeRow) bool { return n.id == meet })
		if len(ofLogin) != peernetwork.MaxRegionalCandidates || len(ofMachine) != peernetwork.MaxRegionalCandidates || at < 0 || !ofMachine[at].keep || !names(ofLogin, meet) {
			t.Fatalf("%s: login of %d relays and machine of %d do not meet at %q", id, len(ofLogin), len(ofMachine), meet)
		}
		for i := range 3 {
			if !names(ofLogin, fmt.Sprintf("z_login_%d", i)) || !names(ofMachine, fmt.Sprintf("z_machine_%d", i)) {
				t.Fatalf("%s: a relay of the own workspace is missing", id)
			}
		}
	}
}
