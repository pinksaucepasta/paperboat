package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdns"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// Service names resolve only through the guard's local DNS: the probe name answers its address there, and the
// public wildcard (the gateway) or no answer is a warning that names the guard's reason and the address workaround.
func TestDoctorServiceNamesNeedsTheLocalDNS(t *testing.T) {
	status := machineguard.RuntimeStatus{BrowserDomain: "local.example.test"}
	var asked string
	local := func(_ context.Context, name string) ([]string, error) {
		asked = name
		return []string{"127.100.0.53"}, nil
	}
	if got := doctorServiceNamesCheck(t.Context(), status, local); got.Status != doctorpkg.StatusPass || asked != localdns.ProbeLabel+".local.example.test" {
		t.Fatalf("local DNS answering: %+v (asked %q)", got, asked)
	}
	wildcard := func(context.Context, string) ([]string, error) { return []string{splitdns.BrowserGatewayIP}, nil }
	offline := func(context.Context, string) ([]string, error) { return nil, errors.New("no such host") }
	status.LocalDNS = "send local.example.test to the local DNS server: no systemd-resolved"
	for name, lookup := range map[string]func(context.Context, string) ([]string, error){"public wildcard": wildcard, "no answer": offline} {
		got := doctorServiceNamesCheck(t.Context(), status, lookup)
		if got.Status != doctorpkg.StatusWarning || !strings.Contains(got.Summary, "no systemd-resolved") || got.Fix != "pb service ls" {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	if got := doctorServiceNamesCheck(t.Context(), machineguard.RuntimeStatus{}, local); got.Status != doctorpkg.StatusUnavailable {
		t.Fatalf("no domain: %+v", got)
	}
}
