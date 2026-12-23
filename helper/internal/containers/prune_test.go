package containers

import (
	"reflect"
	"strings"
	"testing"
)

const ghEdge = "ghcr.io/pinksaucepasta/paperboat/edge"

func TestPruneSetKeepsCurrentAndPrevious(t *testing.T) {
	local := []LocalImage{
		{Repo: "paperboat-edge", Tag: "0.9.0", ID: "e09"}, {Repo: "paperboat-edge", Tag: "0.10.0", ID: "e10"}, {Repo: "paperboat-edge", Tag: "0.11.0", ID: "e11"},
		{Repo: ghEdge, Tag: "0.12.0", ID: "e12"},
		{Repo: "paperboat-relay", Tag: "0.10.0", ID: "r10"}, {Repo: "paperboat-relay", Tag: "0.11.0", ID: "r11"}, {Repo: "paperboat-relay", Tag: "0.12.0", ID: "r12"},
		{Repo: "pb-browser-canary", Tag: "latest", ID: "c1"}, {Repo: "paperboat-server", Tag: "0.1.0", ID: "s1"}, {Repo: "registry.internal/edge", Tag: "1.0.0", ID: "x1"},
	}
	roles := map[string]RoleImages{
		"edge":  {CurrentRef: ghEdge + ":0.12.0", CurrentID: "e12", PreviousRef: "paperboat-edge:0.10.0", PreviousID: "e10"},
		"relay": {CurrentRef: "paperboat-relay:0.12.0", CurrentID: "r12", PreviousRef: "paperboat-relay:0.11.0", PreviousID: "r11"},
	}
	got := PruneSet(local, roles, nil)
	if want := []string{Repo: "paperboat-edge:0.11.0", Tag: "paperboat-edge:0.9.0", ID: "paperboat-relay:0.10.0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestPruneSetFallsBackToHighestOlderVersion(t *testing.T) {
	local := []LocalImage{
		{Repo: "paperboat-edge", Tag: "0.9.0", ID: "e09"}, {Repo: "paperboat-edge", Tag: "0.10.0", ID: "e10"}, {Repo: "paperboat-edge", Tag: "v0.11.0", ID: "e11"},
		{Repo: "paperboat-edge", Tag: "0.13.0", ID: "e13"}, {Repo: "paperboat-edge", Tag: "dev", ID: "edev"},
	}
	roles := map[string]RoleImages{"edge": {CurrentRef: "paperboat-edge:v0.11.0", CurrentID: "e11", PreviousRef: "paperboat-edge:v0.11.0", PreviousID: "e11"}}
	got := PruneSet(local, roles, nil)
	if want := []string{Repo: "paperboat-edge:0.13.0", Tag: "paperboat-edge:0.9.0", ID: "paperboat-edge:dev"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestPruneSetNeverRemovesInUseOrUninstalledRole(t *testing.T) {
	local := []LocalImage{{Repo: "paperboat-relay", Tag: "0.1.0", ID: "r1"}, {Repo: "paperboat-relay", Tag: "0.2.0", ID: "r2"}, {Repo: "paperboat-relay", Tag: "0.3.0", ID: "r3"}, {Repo: "paperboat-edge", Tag: "0.1.0", ID: "e1"}}
	roles := map[string]RoleImages{"relay": {CurrentRef: "paperboat-relay:0.3.0", CurrentID: "r3", PreviousID: "r2"}}
	if got := PruneSet(local, roles, map[string]bool{"r1": true}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

// Release images are pulled by digest, so Docker lists them without a tag: an upgrade still removes the ones before the previous.
func TestPruneSetRemovesImagesPulledByDigest(t *testing.T) {
	pinned := func(digit string) string { return "sha256:" + strings.Repeat(digit, 64) }
	local := []LocalImage{
		{Repo: ghEdge, Tag: "<none>", Digest: pinned("1"), ID: "e1"}, {Repo: ghEdge, Tag: "<none>", Digest: pinned("2"), ID: "e2"},
		{Repo: ghEdge, Tag: "<none>", Digest: pinned("3"), ID: "e3"}, {Repo: ghEdge, Tag: "<none>", Digest: "<none>", ID: "e0"},
	}
	edge := RoleImages{CurrentRef: ghEdge + ":3@" + pinned("3"), CurrentID: "e3", PreviousRef: ghEdge + ":2@" + pinned("2"), PreviousID: "e2"}
	if got, want := PruneSet(local, map[string]RoleImages{"edge": edge}, nil), []string{ghEdge + "@" + pinned("1")}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	edge.PreviousRef, edge.PreviousID = edge.CurrentRef, edge.CurrentID // reinstalled: which one came before is unknown
	if got := PruneSet(local, map[string]RoleImages{"edge": edge}, nil); len(got) != 0 {
		t.Fatalf("removed %v although the previous image is unknown", got)
	}
}
