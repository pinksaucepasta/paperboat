package machineservices

import (
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

func TestSnapshotBoundsAndExactPorts(t *testing.T) {
	now := time.Now().UTC()
	good := Snapshot{Schema: "paperboat.machine-services/v1", InstallationGeneration: 1, BootID: "boot-012345678901", StartedAt: now, Generation: 1, Services: []Port{{5432, "ipv4"}}}
	if e := ValidateSnapshot(good, now); e != nil {
		t.Fatal(e)
	}
	for name, change := range map[string]func(*Snapshot){"duplicate": func(s *Snapshot) { s.Services = append(s.Services, Port{5432, "ipv6"}) }, "overflow": func(s *Snapshot) { s.Services = make([]Port, 65) }, "wildcard family": func(s *Snapshot) { s.Services = []Port{{5432, "0.0.0.0"}} }, "zero port": func(s *Snapshot) { s.Services = []Port{{0, "ipv4"}} }, "duplicate udp": func(s *Snapshot) { s.UDPServices = []Port{{53, "ipv4"}, {53, "ipv6"}} }, "udp overflow": func(s *Snapshot) { s.UDPServices = make([]Port, 65) }, "udp port zero": func(s *Snapshot) { s.UDPServices = []Port{{0, "ipv4"}} }, "counter overflow": func(s *Snapshot) { s.Generation = 9007199254740992 }, "future boot": func(s *Snapshot) { s.StartedAt = now.Add(serverclock.Threshold + time.Second) }, "invalid boot": func(s *Snapshot) { s.BootID = strings.Repeat("x", 65) }} {
		t.Run(name, func(t *testing.T) {
			s := good
			change(&s)
			if ValidateSnapshot(s, now) == nil {
				t.Fatal("accepted invalid snapshot")
			}
		})
	}
	for _, route := range []string{"tcp:0", "tcp:65536", "tcp:05432", "tcp:+5432", "tcp: 5432", "http:5432", "udp", "udp:0", "udp:053", "UDP:53"} {
		if _, _, e := ParseRoute(route); e == nil {
			t.Fatalf("accepted %q", route)
		}
	}
	for _, want := range []string{TCP, UDP} {
		if protocol, n, e := ParseRoute(want + ":5432"); e != nil || n != 5432 || protocol != want {
			t.Fatalf("route %s %d %v", protocol, n, e)
		}
	}
	both := good
	both.UDPServices = []Port{{5432, "ipv4"}} // one number, both protocols
	if e := ValidateSnapshot(both, now); e != nil {
		t.Fatal(e)
	}
}

func TestPortNameAndFrontDeskRules(t *testing.T) {
	for name, want := range map[string]bool{"app": true, "jelly-fin": true, "a1": true, "1a": true, "8080": false, "": false, "-a": false, "a-": false, "App": false, "a.b": false, strings.Repeat("a", 64): false} {
		if ValidPortName(name) != want {
			t.Errorf("ValidPortName(%q) = %v, want %v", name, !want, want)
		}
	}
	for desk, want := range map[FrontDesk]bool{{80, "http"}: true, {443, "https"}: true, {0, "http"}: false, {65536, "http"}: false, {80, "ftp"}: false} {
		if ValidFrontDesk(desk) != want {
			t.Errorf("ValidFrontDesk(%v) = %v, want %v", desk, !want, want)
		}
	}
}

func TestAutomaticPort(t *testing.T) {
	for port, want := range map[int]bool{0: false, 22: false, 79: false, 80: true, 81: false, 442: false, 443: true, 444: false, 1023: false, 1024: true, 65535: true, 65536: false} {
		if got := AutomaticPort(port); got != want {
			t.Errorf("AutomaticPort(%d) = %v, want %v", port, got, want)
		}
	}
}

func TestClientUDPPort(t *testing.T) {
	for port, want := range map[int]bool{53: false, 123: false, 1900: true, 5353: true, 25565: false, 32767: false, 32768: true, 41642: true, 51820: false, 60000: true} {
		if got := ClientUDPPort(port, 32768); got != want {
			t.Errorf("ClientUDPPort(%d) = %v, want %v", port, got, want)
		}
	}
}
