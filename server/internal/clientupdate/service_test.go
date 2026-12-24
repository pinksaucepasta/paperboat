package clientupdate

import (
	"os"
	"path/filepath"

	"testing"
	"time"
)

func TestSupportedVersion(t *testing.T) {
	for _, s := range []string{"2026.10.8.1", "2024.02.29.0", "2026.10.08.100"} {
		if _, ok := ParseVersion(s); !ok {
			t.Fatalf("valid %s", s)
		}
	}
	for _, s := range []string{"2026.2.29.1", "2026.13.1.1", "2026.10.8", "2026.10.8.-1", "2026.10.8.1-dev", "2026.10.8.4294967296", "0.1.1.1", "dev", ""} {
		if _, ok := ParseVersion(s); ok {
			t.Fatalf("invalid %s", s)
		}
	}
	at := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	p := Policy{MinimumVersion: "2026.10.8.10", EnforceAt: &at}
	if RequiresUpdate(p, "2026.10.8.9", at.Add(-time.Nanosecond)) {
		t.Fatal("enforced before date")
	}
	for _, s := range []string{"2026.10.8.9", "dev", ""} {
		if !RequiresUpdate(p, s, at) {
			t.Fatalf("below/malformed %s", s)
		}
	}
	for _, s := range []string{"2026.10.8.10", "2026.10.8.11", "2026.10.9.0"} {
		if RequiresUpdate(p, s, at) {
			t.Fatalf("compatible %s", s)
		}
	}
	if RequiresUpdate(Policy{}, "dev", at) {
		t.Fatal("disabled")
	}
}
func TestPolicyValidation(t *testing.T) {
	for _, in := range []Input{{ExpectedRevision: -1}, {MinimumVersion: "2026.10.8.1"}, {MinimumVersion: "2026.02.30.1", Reason: "x"}, {Reason: "disabled reason"}, {MinimumVersion: "2026.10.8.1", Reason: "x\n"}} {
		if validate(in) == nil {
			t.Fatalf("invalid %+v", in)
		}
	}
	if validate(Input{}) != nil || validate(Input{MinimumVersion: "2026.10.8.1", Reason: "Protocol support"}) != nil {
		t.Fatal("valid")
	}
}

// The server names its own release and never asks for more; a test build names nothing.
func TestServerNamesItsOwnVersion(t *testing.T) {
	own := New(nil, nil, "2026.12.30.1")
	if ceiling, err := own.Latest(); err != nil || ceiling != "2026.12.30.1" {
		t.Fatalf("ceiling %q, %v", ceiling, err)
	}
	at := time.Now()
	if p := own.named(Policy{Revision: 3, MinimumVersion: "2026.12.29.1", Reason: "r", EnforceAt: &at}); p.ServerVersion != "2026.12.30.1" || p.MinimumVersion != "2026.12.29.1" || p.EnforceAt == nil {
		t.Fatalf("policy = %+v", p)
	}
	// A newer server beside this one, or before it went back, raised the minimum: no pb of this server could reach it.
	if p := own.named(Policy{Revision: 3, MinimumVersion: "2026.12.31.1", Reason: "r", EnforceAt: &at}); p.MinimumVersion != "" || p.Reason != "" || p.EnforceAt != nil || p.Revision != 3 {
		t.Fatalf("policy above the server = %+v", p)
	}
	test := New(nil, nil, "development")
	if _, err := test.Latest(); err == nil || test.named(Policy{}).ServerVersion != "" || test.belowOldest("") {
		t.Fatal("a test build named a version or a minimum")
	}
	for minimum, below := range map[string]bool{"": true, "2026.10.8.1": true, OldestPB: false, "2026.12.30.1": false} {
		if own.belowOldest(minimum) != below {
			t.Errorf("belowOldest(%q) = %v", minimum, !below)
		}
	}
}

// The node floor's ceiling is the newest self-host version published for both Linux architectures.
func TestPublishedSelfhostCeilingNeedsEveryArchitecture(t *testing.T) {
	directory := t.TempDir()
	if _, err := publishedSelfhostCeiling(directory); err == nil {
		t.Fatal("ceiling without any publication")
	}
	publish := func(version string, arches ...string) {
		path := filepath.Join(directory, "selfhost", "versions", version)
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, arch := range arches {
			if err := os.WriteFile(filepath.Join(path, "paperboat-selfhost-linux-"+arch+".tar.gz"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	publish("2026.11.16.2", "amd64", "arm64")
	publish("2026.11.18.1", "amd64")
	publish("not-a-version", "amd64", "arm64")
	if got, err := publishedSelfhostCeiling(directory); err != nil || got != "2026.11.16.2" {
		t.Fatalf("ceiling = %q, %v", got, err)
	}
}
