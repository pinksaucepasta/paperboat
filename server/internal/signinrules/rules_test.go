package signinrules

import (
	"errors"
	"testing"
)

func rules(t *testing.T, r Rules) Rules {
	t.Helper()
	out, err := r.Clean()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWhoMayRegister(t *testing.T) {
	list := Default()
	list.Registrations, list.RegistrationList = RegistrationsList, []string{"Lisa@Example.com", "*@company.com", "203.0.113.9/24"}
	list = rules(t, list)
	for _, c := range []struct {
		name, email string
		proven      bool
		address     string
		want        bool
	}{
		{"a listed address", "lisa@example.com", true, "198.51.100.1", true},
		{"another one there", "bob@example.com", true, "198.51.100.1", false},
		{"a listed domain", "Bob@Company.com", true, "198.51.100.1", true},
		{"a part of the domain is another domain", "bob@mail.company.com", true, "198.51.100.1", false},
		{"a domain that ends the same", "bob@evilcompany.com", true, "198.51.100.1", false},
		{"an address nobody proved", "lisa@example.com", false, "198.51.100.1", false},
		{"a listed range needs no proof", "anyone@example.net", false, "203.0.113.77", true},
		{"the same range written as IPv6", "anyone@example.net", false, "::ffff:203.0.113.77", true},
		{"no readable address", "anyone@example.net", false, "", false},
	} {
		if got := list.MayRegister(c.email, c.proven, c.address); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if Default().MayRegister("lisa@example.com", true, "203.0.113.77") {
		t.Error("a fresh server takes only invited people")
	}
}

func TestRulesThatAreRefused(t *testing.T) {
	for name, change := range map[string]func(*Rules){
		"everyone":            func(r *Rules) { r.RegistrationList = []string{"0.0.0.0/0"} },
		"everyone in halves":  func(r *Rules) { r.AdminRanges = []string{"0.0.0.0/1", "128.0.0.0/1"} },
		"everyone on IPv6":    func(r *Rules) { r.SignInRanges = []string{"::/0"} },
		"halves with overlap": func(r *Rules) { r.SignInRanges = []string{"0.0.0.0/1", "10.0.0.0/8", "128.0.0.0/2", "192.0.0.0/2"} },
	} {
		r := Default()
		change(&r)
		if _, err := r.Clean(); !errors.Is(err, ErrEveryone) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, change := range map[string]func(*Rules){
		"a word":          func(r *Rules) { r.RegistrationList = []string{"company"} },
		"half an address": func(r *Rules) { r.RegistrationList = []string{"*lisa@example.com"} },
		"no domain":       func(r *Rules) { r.RegistrationList = []string{"*@"} },
		"a name in it":    func(r *Rules) { r.RegistrationList = []string{"Lisa <lisa@example.com>"} },
		"a range":         func(r *Rules) { r.AdminRanges = []string{"203.0.113.0/40"} },
		"days":            func(r *Rules) { r.SessionDays = 90 },
	} {
		r := Default()
		change(&r)
		if _, err := r.Clean(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
