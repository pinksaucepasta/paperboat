package machineloopback

import (
	"net/netip"
	"testing"
)

func TestNormalizeCIDR(t *testing.T) {
	for _, value := range []string{"127.1.0.0/16", "127.100.0.0/16", "127.254.0.0/16"} {
		if got, err := NormalizeCIDR(value); err != nil || got != value {
			t.Errorf("NormalizeCIDR(%q) = %q, %v", value, got, err)
		}
	}
	for _, value := range []string{"127.0.0.0/16", "127.255.0.0/16", "127.101.1.0/16", "127.101.0.0/24", "10.1.0.0/16"} {
		if _, err := NormalizeCIDR(value); err == nil {
			t.Errorf("NormalizeCIDR(%q) succeeded", value)
		}
	}
}

func TestMapCanonicalPreservesHostBits(t *testing.T) {
	got, err := MapCanonical(netip.MustParseAddr("127.100.23.45"), "127.212.0.0/16")
	if err != nil || got.String() != "127.212.23.45" {
		t.Fatalf("MapCanonical = %v, %v", got, err)
	}
	if _, err = MapCanonical(netip.MustParseAddr("127.101.23.45"), DefaultCIDR); err == nil {
		t.Fatal("noncanonical assignment accepted")
	}
}

// 127.100.0.0/24 is for Paperboat's local services and 127.100.128.0/17 for agentless devices; machines are
// 127.100.1.1 .. 127.100.127.254 only, and an assignment outside that block is refused.
func TestMachineHostIsTheMachineBlock(t *testing.T) {
	for _, value := range []string{"127.100.1.1", "127.100.1.254", "127.100.64.7", "127.100.127.254"} {
		if !MachineHost(netip.MustParseAddr(value)) {
			t.Errorf("%s refused", value)
		}
		if _, err := MapCanonical(netip.MustParseAddr(value), DefaultCIDR); err != nil {
			t.Errorf("MapCanonical(%s): %v", value, err)
		}
	}
	for _, value := range []string{"127.100.0.1", "127.100.0.2", "127.100.0.254", "127.100.1.0", "127.100.1.255", "127.100.127.255",
		"127.100.128.0", "127.100.128.1", "127.100.200.9", "127.100.255.254", "::ffff:127.100.1.1", "::1"} {
		if MachineHost(netip.MustParseAddr(value)) {
			t.Errorf("%s accepted", value)
		}
		if _, err := MapCanonical(netip.MustParseAddr(value), DefaultCIDR); err == nil && value != "::ffff:127.100.1.1" && value != "::1" {
			t.Errorf("MapCanonical(%s) accepted", value)
		}
	}
}

// A published LAN service's address is in the /17 only; machine and local-service addresses are refused.
func TestServiceHostIsTheServiceBlock(t *testing.T) {
	for _, value := range []string{"127.100.128.1", "127.100.200.9", "127.100.255.254"} {
		if !ServiceHost(netip.MustParseAddr(value)) {
			t.Errorf("%s refused", value)
		}
	}
	for _, value := range []string{"127.100.0.53", "127.100.1.1", "127.100.127.254", "127.100.128.0", "127.100.128.255", "127.100.255.255", "::1"} {
		if ServiceHost(netip.MustParseAddr(value)) {
			t.Errorf("%s accepted", value)
		}
	}
	if MachineHost(LocalDNS.Addr()) || ServiceHost(LocalDNS.Addr()) {
		t.Fatal("the local DNS address is inside a machine or service block")
	}
}
