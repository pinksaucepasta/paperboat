package edgeset

import (
	"reflect"
	"strings"
	"testing"
)

func retainedOf(regions ...string) map[string]bool {
	out := map[string]bool{}
	for _, region := range regions {
		out[region] = true
	}
	return out
}

func TestChooseGivesTwoDistinctRegions(t *testing.T) {
	got := choose("scope", nil, nil, nil, []string{"frankfurt", "mumbai", "oregon"}, Size)
	if len(got) != 2 || got[0] == got[1] {
		t.Fatalf("pair = %v, want two different regions", got)
	}
}

func TestChooseIsStableAndKeepsRetainedRegions(t *testing.T) {
	usable := []string{"a", "b", "c"}
	first := choose("scope", nil, nil, nil, usable, Size)
	if again := choose("scope", nil, nil, nil, usable, Size); !reflect.DeepEqual(first, again) {
		t.Fatalf("same inputs gave %v then %v", first, again)
	}
	if kept := choose("scope", first, retainedOf(first...), nil, usable, Size); !reflect.DeepEqual(kept, first) {
		t.Fatalf("a healthy pair changed: %v -> %v", first, kept)
	}
	// One region is gone: the other keeps its place, one replacement joins.
	survivor := first[1]
	var remaining []string
	for _, region := range usable {
		if region != first[0] {
			remaining = append(remaining, region)
		}
	}
	replaced := choose("scope", first, retainedOf(survivor), nil, remaining, Size)
	if len(replaced) != 2 || replaced[0] != survivor || replaced[1] == first[0] {
		t.Fatalf("replacement %v after losing %s from %v", replaced, first[0], first)
	}
}

func TestChooseFallsBackToOneRegion(t *testing.T) {
	if got := choose("scope", nil, nil, nil, []string{"only"}, Size); !reflect.DeepEqual(got, []string{"only"}) {
		t.Fatalf("single region pair = %v", got)
	}
	if got := choose("scope", nil, nil, nil, nil, Size); len(got) != 0 {
		t.Fatalf("no regions gave %v", got)
	}
}

func TestChooseSpreadsWorkspacesAcrossRegions(t *testing.T) {
	usable := []string{"a", "b", "c", "d"}
	first := map[string]int{}
	for i := 0; i < 200; i++ {
		got := choose("workspace-"+string(rune('A'+i%26))+string(rune('a'+i/26)), nil, nil, nil, usable, 1)
		first[got[0]]++
	}
	for _, region := range usable {
		if first[region] < 20 {
			t.Fatalf("region %s received only %d of 200 workspaces: %v", region, first[region], first)
		}
	}
}

func TestChoosePicksNearestRegions(t *testing.T) {
	usable := []string{"near", "mid", "far", "unmeasured"}
	rtt := map[string]int{"near": 10, "mid": 40, "far": 200}
	if got := choose("scope", nil, nil, rtt, usable, Size); !reflect.DeepEqual(got, []string{"near", "mid"}) {
		t.Fatalf("nearest pair = %v, want the two fastest", got)
	}
}

func TestChooseWithoutSamplesKeepsHashOrder(t *testing.T) {
	usable := []string{"a", "b", "c"}
	if got, want := choose("scope", nil, nil, map[string]int{}, usable, Size), choose("scope", nil, nil, nil, usable, Size); !reflect.DeepEqual(got, want) {
		t.Fatalf("empty samples gave %v, hash gave %v", got, want)
	}
}

func TestChooseKeepsRetainedPairOverNearer(t *testing.T) {
	usable := []string{"slow1", "slow2", "fast"}
	rtt := map[string]int{"slow1": 300, "slow2": 400, "fast": 1}
	manual := []string{"slow1", "slow2"}
	if got := choose("scope", manual, retainedOf(manual...), rtt, usable, Size); !reflect.DeepEqual(got, manual) {
		t.Fatalf("a retained pair changed to %v", got)
	}
}

// A pair assigned before anything was measured can hold a region that is clearly farther than an unused one: the
// production case was {india 38 ms, us 286 ms} while europe (175 ms, its relay) was nearer. Once every usable region has a
// sample, the farther region is dropped and choose refills the place with the nearer one.
func TestRebalanceReplacesAClearlyFartherRegion(t *testing.T) {
	usable := []string{"europe", "india", "us"}
	rtt := map[string]int{"india": 38, "europe": 175, "us": 286}
	kept := Rebalance([]string{"india", "us"}, rtt, usable, Size)
	if !reflect.DeepEqual(kept, []string{"india"}) {
		t.Fatalf("kept %v, want only india", kept)
	}
	pair := choose("scope", kept, retainedOf(kept...), rtt, usable, Size)
	if !reflect.DeepEqual(pair, []string{"india", "europe"}) {
		t.Fatalf("pair = %v, want india then europe", pair)
	}
}

func TestRebalanceKeepsAPairWithinTheMargin(t *testing.T) {
	usable := []string{"europe", "india", "us"}
	// us is 11 ms behind europe: inside the 15 % margin, so the pair does not move.
	rtt := map[string]int{"india": 38, "europe": 229, "us": 240}
	if kept := Rebalance([]string{"india", "us"}, rtt, usable, Size); !reflect.DeepEqual(kept, []string{"india", "us"}) {
		t.Fatalf("kept %v, want the pair unchanged", kept)
	}
}

func TestRebalanceWaitsForEveryUsableRegion(t *testing.T) {
	usable := []string{"europe", "india", "us"}
	// europe was not measured yet: nothing can be said about it, so the pair stays.
	if kept := Rebalance([]string{"india", "us"}, map[string]int{"india": 38, "us": 340}, usable, Size); !reflect.DeepEqual(kept, []string{"india", "us"}) {
		t.Fatalf("kept %v, want the pair unchanged", kept)
	}
}

// After a region was replaced the closer one of the new pair is first, unless the two are about as far.
func TestAReplacedRegionKeepsTheCloserOneFirst(t *testing.T) {
	for want, rtt := range map[string]map[string]int{"new,kept": {"kept": 80, "new": 10}, "kept,new": {"kept": 18, "new": 10}} {
		pair := choose("account/a", []string{"gone", "kept"}, map[string]bool{"kept": true}, rtt, []string{"kept", "new"}, Size)
		if got := strings.Join(nearestFirst(pair, rtt), ","); got != want {
			t.Errorf("times %v: pair %s, want %s", rtt, got, want)
		}
	}
}
