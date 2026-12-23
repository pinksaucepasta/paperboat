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

// The workspace's own domain is an ending only for the machines given with it: every other name under it is the user's.
func TestTheOwnDomainNamesOnlyItsMachines(t *testing.T) {
	names, err := New("boats.example.test", []string{"box.test", "boats.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	names = names.WithOwn("home.example.org", []string{"homelab", "not.one", "bad name", "*"})
	if domain, machines := names.Own(); domain != "home.example.org" || !slices.Equal(machines, []string{"homelab"}) {
		t.Fatalf("own %q %q", domain, machines)
	}
	if slices.Contains(names.All(), "home.example.org") {
		t.Fatal("the own domain stands among the endings of every name")
	}
	for host, want := range map[string]string{
		"HomeLab.home.example.org": "homelab", "nas.homelab.home.example.org": "nas.homelab", "homelab.box.test": "homelab",
		"www.home.example.org": "", "home.example.org": "", "nas.www.home.example.org": "",
	} {
		if got, ok := names.Cut(host); got != want || ok != (want != "") {
			t.Errorf("Cut(%q) = %q %v, want %q", host, got, ok, want)
		}
	}
	for host, want := range map[string]string{"nas.homelab.boats.example.test": "nas.homelab.home.example.org", "other.boats.example.test": "other.box.test"} {
		if got := names.ShownHost(host); got != want {
			t.Errorf("ShownHost(%q) = %q, want %q", host, got, want)
		}
	}
	for host, want := range map[string]string{"3000.homelab.boats.example.test": "3000.homelab.home.example.org", "other.boats.example.test": "other.boats.example.test"} {
		if got := names.OwnHost(host); got != want {
			t.Errorf("OwnHost(%q) = %q, want %q", host, got, want)
		}
	}
	if got := names.Hosts("other"); !slices.Equal(got, []string{"other.box.test", "other.boats.example.test"}) {
		t.Errorf("Hosts of a machine without it: %q", got)
	}
	if domain, _ := names.Without(func(ending string) bool { return ending == "home.example.org" }).Own(); domain != "" {
		t.Error("Without kept the own domain")
	}
	for _, domain := range []string{"", "org", "co.uk", "sub.box.test", "example.test", "box.test", "Home.example.org", "x y"} {
		if own, _ := names.WithOwn(domain, []string{"homelab"}).Own(); own == domain && domain != "" {
			t.Errorf("own domain %q accepted", domain)
		}
	}
}
