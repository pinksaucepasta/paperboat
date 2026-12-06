package containers

import (
	"reflect"
	"testing"
)

const ghEdge = "ghcr.io/pinksaucepasta/paperboat/edge"

func TestPruneSetKeepsCurrentAndPrevious(t *testing.T) {
	local := []LocalImage{
		{"paperboat-edge", "0.9.0", "e09"}, {"paperboat-edge", "0.10.0", "e10"}, {"paperboat-edge", "0.11.0", "e11"},
		{ghEdge, "0.12.0", "e12"},
		{"paperboat-relay", "0.10.0", "r10"}, {"paperboat-relay", "0.11.0", "r11"}, {"paperboat-relay", "0.12.0", "r12"},
		{"pb-browser-canary", "latest", "c1"}, {"paperboat-server", "0.1.0", "s1"}, {"registry.internal/edge", "1.0.0", "x1"},
	}
	roles := map[string]RoleImages{
		"edge":  {CurrentRef: ghEdge + ":0.12.0", CurrentID: "e12", PreviousRef: "paperboat-edge:0.10.0", PreviousID: "e10"},
		"relay": {CurrentRef: "paperboat-relay:0.12.0", CurrentID: "r12", PreviousRef: "paperboat-relay:0.11.0", PreviousID: "r11"},
	}
	got := PruneSet(local, roles, nil)
	if want := []string{"paperboat-edge:0.11.0", "paperboat-edge:0.9.0", "paperboat-relay:0.10.0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestPruneSetFallsBackToHighestOlderVersion(t *testing.T) {
	local := []LocalImage{
		{"paperboat-edge", "0.9.0", "e09"}, {"paperboat-edge", "0.10.0", "e10"}, {"paperboat-edge", "v0.11.0", "e11"},
		{"paperboat-edge", "0.13.0", "e13"}, {"paperboat-edge", "dev", "edev"},
	}
	roles := map[string]RoleImages{"edge": {CurrentRef: "paperboat-edge:v0.11.0", CurrentID: "e11", PreviousRef: "paperboat-edge:v0.11.0", PreviousID: "e11"}}
	got := PruneSet(local, roles, nil)
	if want := []string{"paperboat-edge:0.13.0", "paperboat-edge:0.9.0", "paperboat-edge:dev"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestPruneSetNeverRemovesInUseOrUninstalledRole(t *testing.T) {
	local := []LocalImage{{"paperboat-relay", "0.1.0", "r1"}, {"paperboat-relay", "0.2.0", "r2"}, {"paperboat-relay", "0.3.0", "r3"}, {"paperboat-edge", "0.1.0", "e1"}}
	roles := map[string]RoleImages{"relay": {CurrentRef: "paperboat-relay:0.3.0", CurrentID: "r3", PreviousID: "r2"}}
	if got := PruneSet(local, roles, map[string]bool{"r1": true}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}
