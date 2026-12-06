package containers

import (
	"reflect"
	"testing"
)

func TestPruneSetKeepsCurrentAndPrevious(t *testing.T) {
	local := []LocalImage{
		{"paperboat-edge", "0.9.0", "e09"}, {"paperboat-edge", "0.10.0", "e10"}, {"paperboat-edge", "0.11.0", "e11"},
		{"ghcr.io/pinksaucepasta/paperboat/edge", "0.12.0", "e12"},
		{"paperboat-relay", "0.10.0", "r10"}, {"paperboat-relay", "0.11.0", "r11"}, {"paperboat-relay", "0.12.0", "r12"},
		{"pb-browser-canary", "latest", "c1"}, {"paperboat-server", "0.1.0", "s1"},
	}
	cur := map[string]string{"edge": "e12", "relay": "r12"}
	prev := map[string]string{"edge": "e10", "relay": "r11"}
	got := PruneSet(local, cur, prev, nil)
	if want := []string{"e09", "e11", "r10"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestPruneSetFallsBackToHighestOtherVersion(t *testing.T) {
	local := []LocalImage{
		{"paperboat-edge", "0.9.0", "e09"}, {"paperboat-edge", "0.10.0", "e10"}, {"paperboat-edge", "v0.11.0", "e11"},
		{"paperboat-edge", "dev", "edev"},
	}
	got := PruneSet(local, map[string]string{"edge": "e11"}, map[string]string{"edge": "e11"}, nil)
	if want := []string{"e09", "edev"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestPruneSetNeverRemovesInUse(t *testing.T) {
	local := []LocalImage{{"paperboat-relay", "0.1.0", "r1"}, {"paperboat-relay", "0.2.0", "r2"}, {"paperboat-relay", "0.3.0", "r3"}}
	got := PruneSet(local, map[string]string{"relay": "r3"}, map[string]string{"relay": "r2"}, map[string]bool{"r1": true})
	if len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}
