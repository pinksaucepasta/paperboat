package sshnames

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestEndingsAreEquivalentNames(t *testing.T) {
	names, err := New("boats.example.test", []string{"box.test", "exampleboat", "boats.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if names.Shown() != "box.test" || names.Canonical() != "boats.example.test" {
		t.Fatalf("shown %q canonical %q", names.Shown(), names.Canonical())
	}
	for host, want := range map[string]string{
		"homelab.box.test": "homelab", "HomeLab.ExampleBoat": "homelab", "nas.homelab.boats.example.test": "nas.homelab",
		"192.168.1.50.homelab.exampleboat": "192.168.1.50.homelab",
		"homelab":                          "", "box.test": "", ".box.test": "", "homelab.box.test.evil.test": "", "homelabbox.test": "", "homelab.example.test": "",
	} {
		if got, ok := names.Cut(host); got != want || ok != (want != "") {
			t.Errorf("Cut(%q) = %q %v, want %q", host, got, ok, want)
		}
	}
	if got := names.Hosts("homelab"); !slices.Equal(got, []string{"homelab.box.test", "homelab.exampleboat", "homelab.boats.example.test"}) {
		t.Fatalf("Hosts = %q", got)
	}
	left := names.Without(func(ending string) bool { return true })
	if !slices.Equal(left.All(), []string{"boats.example.test"}) || len(names.All()) != 3 {
		t.Fatalf("the canonical ending must stay: %q, and the original be unchanged: %q", left.All(), names.All())
	}
	if _, ok := (Endings{}).Cut("homelab.box.test"); ok {
		t.Fatal("the zero value accepted a name")
	}
}

func TestUnsafeEndingsAreRefused(t *testing.T) {
	const canonical = "boats.example.test"
	for _, ending := range []string{
		"", ".", "Box.test", "box.test.", ".box.test", "-box.test", "box_x.test", "box..test", "*.test", "*", "!box", "box test", "box\nHost", "box,evil", "%h", `box"`,
		"com", "bt", "co.uk", "github.io", // public suffixes: other people's hosts
		"local", "lan", "internal", "localhost", "test", // private networks' own hosts
		"50", "1.50", "10.0.0.1", // ssh to an IP address would match
		"sub.boats.example.test", "example.test", "boats.example.test", // below, above and the same as the canonical one
		strings.Repeat("a", 64), strings.Repeat("a.", 127) + "aa",
	} {
		if _, err := New(canonical, []string{ending, canonical}); !errors.Is(err, ErrInvalid) {
			t.Errorf("ending %q: err=%v, want ErrInvalid", ending, err)
		}
	}
	for name, list := range map[string][]string{"empty": nil, "without the canonical one": {"box.test"}, "too many": append(slices.Repeat([]string{"x"}, MaxEndings), canonical)} {
		if _, err := New(canonical, list); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err=%v, want ErrInvalid", name, err)
		}
	}
	if _, err := New("exampleboat", []string{"exampleboat"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a canonical ending without a dot: err=%v", err)
	}
}
