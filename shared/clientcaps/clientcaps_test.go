package clientcaps

import "testing"

func TestMergeFallsBackAndOnlyLowers(t *testing.T) {
	if Merge(Caps{}) != Default() {
		t.Fatal("empty server answer must keep the built-in caps")
	}
	got := Merge(Caps{MachineTerminals: 10, RecipeTags: 1 << 20, ListMax: 20, ListDefault: 100, ListAll: 5})
	if got.MachineTerminals != 10 || got.RecipeTags != 32 || got.ListMax != 20 || got.ListDefault != 20 || got.ListAll != 20 {
		t.Fatalf("merge = %+v", got)
	}
	if Decode([]byte("{bad")) != Default() || Decode(make([]byte, MaxResponseBytes+1)) != Default() {
		t.Fatal("bad body must yield defaults")
	}
}

func TestSetCurrentReset(t *testing.T) {
	t.Cleanup(func() { current.Store(nil) })
	Set(Caps{RecipeTunnels: 3})
	if Current().RecipeTunnels != 3 || Current().RecipeVaults != 16 {
		t.Fatalf("current = %+v", Current())
	}
	current.Store(nil)
	if Current() != Default() {
		t.Fatal("reset")
	}
}
