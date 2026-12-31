package tailnet

import (
	"testing"
	"time"

	"tailscale.com/tailcfg"
)

// G-32: the EU machine's own probes say eu 57 ms, us 169 ms. Its home is eu whatever relay a peer pair uses.
func TestHomeRelayIsThisMachinesLowestLatencyRelay(t *testing.T) {
	a := &Authority{}
	eu, us := RegionalNode{NodeID: "relay_eu", Region: "eu"}, RegionalNode{NodeID: "relay_us", Region: "us"}
	a.relay.nodes = map[tailcfg.DERPRegionID]RegionalNode{regionalID(eu.NodeID): eu, regionalID(us.NodeID): us}
	a.relay.node = us // the per-pair selection (a US peer) picked the US relay
	now := time.Now()
	a.SetRelayLatencies(now, []string{"relay_eu", "relay_us"}, map[string]time.Duration{"relay_eu": 57 * time.Millisecond, "relay_us": 169 * time.Millisecond})
	if home := a.HomeRelay(); home.NodeID != "relay_eu" || home.Region != "eu" {
		t.Fatalf("home relay %+v, want relay_eu (eu)", home)
	}
	nodes := []RegionalNode{eu, us}
	if got := a.homeFor(nodes, "relay_us"); got != "relay_eu" {
		t.Fatalf("published home %q, want relay_eu first", got)
	}
	// The EU probe fails: the home moves to the relay that answered.
	a.SetRelayLatencies(now.Add(time.Minute), []string{"relay_eu", "relay_us"}, map[string]time.Duration{"relay_us": 169 * time.Millisecond})
	if home := a.HomeRelay(); home.NodeID != "relay_us" {
		t.Fatalf("home relay %+v after the EU probe failed, want relay_us", home)
	}
	// Probes too old: the per-pair selection is the fallback.
	a.relay.probes.at = now.Add(-2 * HomeRelayMaxAge)
	if got := a.homeFor(nodes, "relay_eu"); got != "relay_eu" {
		t.Fatalf("stale probes still chose %q", got)
	}
}

func TestChoosePreferredRelayKeepsHomeUnlessAThirdFaster(t *testing.T) {
	listed := map[string]bool{"a": true, "b": true}
	ms := func(a, b int) map[string]time.Duration {
		out := map[string]time.Duration{}
		if a > 0 {
			out["a"] = time.Duration(a) * time.Millisecond
		}
		if b > 0 {
			out["b"] = time.Duration(b) * time.Millisecond
		}
		return out
	}
	for _, c := range []struct {
		old       string
		rtts      map[string]time.Duration
		want, why string
	}{
		{"", ms(57, 169), "a", "initial"},
		{"b", ms(57, 169), "a", "lower_latency"},
		{"b", ms(50, 60), "b", "home_kept"},
		{"a", ms(0, 60), "b", "home_not_answering"},
		{"a", ms(0, 0), "", "no_relay_answered"},
	} {
		if got, why := choosePreferredRelay(c.old, c.rtts, listed); got != c.want || why != c.why {
			t.Fatalf("old %q rtts %v: got %q %s, want %q %s", c.old, c.rtts, got, why, c.want, c.why)
		}
	}
	if got, _ := choosePreferredRelay("", map[string]time.Duration{"gone": time.Millisecond, "b": time.Second}, listed); got != "b" {
		t.Fatalf("an unlisted relay was chosen: %q", got)
	}
}

// The per-pair choice scores the round trip to the peer through each relay. Through a far peer the two scores differ
// by noise, and the first sweep's winner was kept: the far relay although the near one worked. With pair scores
// within the hysteresis, a new selection takes this machine's home region.
func TestPairSelectionPrefersHomeRegionOnNearTie(t *testing.T) {
	eu := regionalScore{node: RegionalNode{NodeID: "relay_eu", Region: "eu"}, rtt: 176 * time.Millisecond, order: 0}
	us := regionalScore{node: RegionalNode{NodeID: "relay_us", Region: "us"}, rtt: 172 * time.Millisecond, order: 1}
	var without regionalSelection
	if got, _ := without.choose(time.Now(), []regionalScore{eu, us}); got.node.NodeID != "relay_us" {
		t.Fatalf("without a home region the lower pair score wins, got %q", got.node.NodeID)
	}
	with := regionalSelection{homeRegion: "eu"}
	if got, _ := with.choose(time.Now(), []regionalScore{eu, us}); got.node.NodeID != "relay_eu" {
		t.Fatalf("near tie chose %q, want the home region's relay_eu", got.node.NodeID)
	}
	// A clearly better pair path still wins over the home region.
	far := regionalSelection{homeRegion: "eu"}
	us.rtt = 90 * time.Millisecond
	if got, _ := far.choose(time.Now(), []regionalScore{eu, us}); got.node.NodeID != "relay_us" {
		t.Fatalf("clearly better pair path lost: %q", got.node.NodeID)
	}
}

// The engine's netmon callback calls NetworkChanged; it wakes the relay probe at once.
func TestNetworkChangeWakesTheRelayProbe(t *testing.T) {
	a := &Authority{networkMoved: make(chan struct{}, 1), relayProbe: make(chan struct{}, 1)}
	a.NetworkChanged()
	select {
	case <-a.RelayProbeWake():
	default:
		t.Fatal("a network change did not wake the relay probe")
	}
}

// A relay that carries only the connections to a team's machines is never the home, however near it is: other peers cannot reach it.
func TestAPartialRelayIsNeverHome(t *testing.T) {
	a := &Authority{}
	a.relay.nodes = map[tailcfg.DERPRegionID]RegionalNode{1: {NodeID: "team", Partial: true}, 2: {NodeID: "all"}}
	a.SetRelayLatencies(time.Now(), []string{"team", "all"}, map[string]time.Duration{"team": time.Millisecond, "all": 90 * time.Millisecond})
	if got := a.relay.probes.preferred; got != "all" {
		t.Fatalf("home relay %q", got)
	}
	nodes := []RegionalNode{{NodeID: "team", Partial: true}, {NodeID: "all"}}
	listener := &Authority{}
	listener.relay.home = regionalID("team")
	if got := listener.homeFor(nodes, ""); got != "all" {
		t.Fatalf("home relay %q of a listener whose home became partial", got)
	}
	for _, fallback := range []string{"", "team", "all"} { // before the first probes
		if got := (&Authority{}).homeFor(nodes, fallback); got != "all" {
			t.Fatalf("home relay %q with the fallback %q", got, fallback)
		}
	}
}

// The two processes of an update lose their common home relay and each looks at its own copy of the list, whose order goes by
// load: both land on the same relay, in the region they were in.
func TestBothProcessesLandOnTheSameRelayWhenTheirHomeIsLost(t *testing.T) {
	relay := func(id, region string) RegionalNode { return RegionalNode{NodeID: id, Region: region} }
	listed := []RegionalNode{relay("home", "eu"), relay("one", "eu"), relay("two", "eu"), relay("three", "eu"), relay("far", "asia")}
	landed := map[string]bool{}
	for _, machine := range []string{"m1", "m2", "m3", "m4", "m5", "m6", "m7", "m8", "m9", "m10", "m11", "m12"} {
		process := func(left ...RegionalNode) string {
			a := &Authority{}
			a.options.Self.EndpointID = machine
			nodes := map[tailcfg.DERPRegionID]RegionalNode{}
			for _, n := range listed {
				nodes[regionalID(n.NodeID)] = n
			}
			a.setRelayNodesLocked(nodes)
			a.relay.home = regionalID("home")
			return a.homeFor(left, "")
		}
		old := process(listed[4], listed[1], listed[2], listed[3])
		if next := process(listed[3], listed[2], listed[4], listed[1]); next != old || old == "far" {
			t.Fatalf("%s: the old process went to %q, the new one to %q", machine, old, next)
		}
		landed[old] = true
		if got := process(listed[4]); got != "far" {
			t.Fatalf("with no relay left in the region: %q", got)
		}
	}
	if len(landed) < 2 {
		t.Fatalf("every machine of the lost relay went to %v", landed)
	}
}
