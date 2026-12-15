package nativeprivate

import (
	"errors"
	"net/netip"
	"testing"
	"time"
)

func lanBinding(now time.Time, kind, target string) Binding {
	return Binding{Schema: SchemaV1, ResourceKind: kind, ResourceID: "machine", ResourceGeneration: 1, RouteID: "tcp:22", RouteGeneration: 2, TargetGeneration: 3, OwnerEndpointID: "machine", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: target, ExpiresAt: now.Add(time.Minute), InstallationGeneration: 1, BootID: "boot", PolicyGeneration: 2, AnnouncementGeneration: 3, UserID: "user", CLIClientSessionID: "cli", AccessSessionID: "access"}
}

// refusedLiterals is every literal a LAN binding must refuse at shape time (the dialer refuses them again).
var refusedLiterals = []string{
	"127.0.0.1:22", "127.1.2.3:22", "[::1]:22", "0.0.0.0:22", "0.1.2.3:22", "[::]:22",
	"169.254.169.254:22", "169.254.1.1:22", "[fe80::1]:22", "[fe80::1%25eth0]:22", "[fd00:ec2::254]:22", "100.100.100.200:22",
	"224.0.0.251:22", "239.1.1.1:22", "[ff02::1]:22", "255.255.255.255:22", "240.0.0.1:22",
	"[::ffff:127.0.0.1]:22", "[::ffff:169.254.169.254]:22", "[64:ff9b::a9fe:a9fe]:22", "[::127.0.0.1]:22",
	"168.63.129.16:22", "[2002:a9fe:a9fe::1]:22", "[2002:7f00:1::1]:22", "[64:ff9b:1::a9fe:a9fe]:22",
}

func TestLANBindingAcceptsLANTargets(t *testing.T) {
	now := time.Now()
	for _, kind := range []string{KindLANService, KindExit} {
		for _, target := range []string{"192.168.1.20:22", "10.0.0.5:22", "[fd12::5]:22", "nas.example.test:22", "203.0.113.9:22"} {
			if err := lanBinding(now, kind, target).Validate(now); err != nil {
				t.Errorf("%s %s refused: %v", kind, target, err)
			}
		}
	}
}

func TestLANBindingRefusesBlockedAndMalformedTargets(t *testing.T) {
	now := time.Now()
	malformed := []string{"192.168.1.20", "192.168.1.20:0", "192.168.1.20:022", "192.168.1.20:65536", "nas:22", "nas.local:22", "router.lan:22", "NAS.LOCAL:22",
		"1.2.3.4.5:22", "2130706433:22", "-bad.example.test:22", "a..b:22", "nas.example.test.:22", "[FD12::5]:22", "010.0.0.1:22", "nas_1.example.test:22"}
	for _, kind := range []string{KindLANService, KindExit} {
		for _, target := range append(append([]string{}, refusedLiterals...), malformed...) {
			if err := lanBinding(now, kind, target).Validate(now); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s %q accepted (err %v)", kind, target, err)
			}
		}
	}
}

func TestLANBindingRequiresFencesAndTCP(t *testing.T) {
	now := time.Now()
	for _, change := range []func(*Binding){func(b *Binding) { b.UserID = "" }, func(b *Binding) { b.CLIClientSessionID = "" }, func(b *Binding) { b.AccessSessionID = "" }, func(b *Binding) { b.InstallationGeneration = 0 }, func(b *Binding) { b.BootID = "" },
		func(b *Binding) { b.PolicyGeneration = 0 }, func(b *Binding) { b.AnnouncementGeneration = 0 }, func(b *Binding) { b.RouteID = "tcp:23" }, func(b *Binding) { b.OwnerEndpointID = "other" },
		func(b *Binding) { b.Protocol, b.TargetScheme = "http", "http" }, func(b *Binding) { b.ResourceKind = "machine_lan" }} {
		mutated := lanBinding(now, KindLANService, "192.168.1.20:22")
		change(&mutated)
		if mutated.Validate(now) == nil {
			t.Fatalf("incomplete LAN binding accepted: %#v", mutated)
		}
	}
}

// The existing kinds stay loopback-only: a LAN target in them is refused.
func TestLoopbackKindsRefuseLANTargets(t *testing.T) {
	now := time.Now()
	service := lanBinding(now, "machine_service", "192.168.1.20:22")
	tunnel := validBinding(now)
	tunnel.TargetAddress = "192.168.1.20:22"
	for _, b := range []Binding{service, tunnel} {
		if !errors.Is(b.Validate(now), ErrInvalid) {
			t.Fatalf("%s accepted a LAN target", b.ResourceKind)
		}
	}
}

func TestPrivateAddress(t *testing.T) {
	for addr, want := range map[string]bool{"10.1.2.3": true, "172.16.0.1": true, "192.168.0.1": true, "100.64.0.1": true, "100.127.255.255": true, "fd00::1": true, "fc00::1": true,
		"::ffff:10.0.0.1": true, "64:ff9b::c0a8:1": true, "2002:c0a8:101::1": true, "8.8.8.8": false, "100.128.0.1": false, "2001:db8::1": false, "172.32.0.1": false} {
		if got := PrivateAddress(netip.MustParseAddr(addr)); got != want {
			t.Errorf("PrivateAddress(%s) = %v, want %v", addr, got, want)
		}
	}
}
