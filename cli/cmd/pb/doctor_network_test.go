package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func TestDoctorNamesTheSilentDNSServer(t *testing.T) {
	answers := func(context.Context) error { return nil }
	dead := func() []string { return []string{"192.0.2.53"} }
	got := doctorDNSServersCheck(t.Context(), "api.example.test", answers, dead)
	if got.Status != doctorpkg.StatusWarning || got.Summary != "DNS server 192.0.2.53 does not answer." || !strings.Contains(got.Recovery, "resolv.conf") {
		t.Fatalf("check=%+v", got)
	}
	none := func() []string { return nil }
	if got := doctorDNSServersCheck(t.Context(), "api.example.test", answers, none); got.Status != doctorpkg.StatusPass {
		t.Fatalf("check=%+v", got)
	}
	failed := func(context.Context) error { return errors.New("no such host") }
	if got := doctorDNSServersCheck(t.Context(), "api.example.test", failed, none); got.Status != doctorpkg.StatusWarning {
		t.Fatalf("check=%+v", got)
	}
}

func TestDoctorWarnsWithoutAHomeRelayWhileRelaysExist(t *testing.T) {
	inventory := func(candidates ...localapi.RelayCandidate) func(context.Context) (localapi.RelayInventory, error) {
		return func(context.Context) (localapi.RelayInventory, error) {
			return localapi.RelayInventory{Candidates: candidates}, nil
		}
	}
	silent := localapi.RelayCandidate{Roles: []string{"relay"}}
	for _, test := range []struct {
		home       *localapi.HomeRelay
		candidates []localapi.RelayCandidate
		status     string
	}{
		{&localapi.HomeRelay{NodeID: "a"}, []localapi.RelayCandidate{silent}, doctorpkg.StatusPass},
		{nil, nil, doctorpkg.StatusPass},
		{nil, []localapi.RelayCandidate{silent}, doctorpkg.StatusWarning},
		// Just after a restart a relay has answered and the home relay is not chosen yet: no fault.
		{nil, []localapi.RelayCandidate{{Roles: []string{"relay"}, ProbedAt: 1}}, doctorpkg.StatusPending},
	} {
		if got := doctorHomeRelayCheck(t.Context(), test.home, inventory(test.candidates...)); got.Status != test.status {
			t.Fatalf("home=%v candidates=%d: %+v", test.home, len(test.candidates), got)
		}
	}
}
