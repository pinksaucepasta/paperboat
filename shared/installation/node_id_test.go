package installation

import (
	"strings"
	"testing"
)

func TestNodeIDAndRegionValidation(t *testing.T) {
	for _, name := range []string{RegionName, RegionID, NodeID} {
		if !PbhReads(name) {
			t.Fatalf("PbhReads(%q) = false", name)
		}
	}
	if got, err := ValidRegionName("  Mumbai  "); err != nil || got != "Mumbai" {
		t.Fatalf("ValidRegionName = %q, %v", got, err)
	}
	for _, bad := range []string{"", "   ", "bad\nname", strings.Repeat("a", RegionNameMax+1)} {
		if _, err := ValidRegionName(bad); err == nil {
			t.Errorf("ValidRegionName(%q) succeeded", bad)
		}
	}
	for _, ok := range []string{"mumbai-1", "mumbai", "a", "eu-west-2"} {
		if !ValidNodeID(ok) {
			t.Errorf("ValidNodeID(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", "Mumbai-1", "-mumbai", "mumbai-", "1mumbai", "mumbai_1", "../x", strings.Repeat("a", NodeIDMax+1)} {
		if ValidNodeID(bad) {
			t.Errorf("ValidNodeID(%q) = true", bad)
		}
	}
	if got, err := FullNodeID("mumbai", "1"); err != nil || got != "mumbai-1" {
		t.Fatalf("FullNodeID = %q, %v", got, err)
	}
	for _, bad := range []string{"", "-1", "1-", "Anvit", "mumbai", "mumbai-1", strings.Repeat("a", 34)} {
		if _, err := FullNodeID("mumbai", bad); err == nil {
			t.Errorf("FullNodeID(mumbai, %q) succeeded", bad)
		}
	}
	if err := ValidateFullNodeID("mumbai", "mumbai-1"); err != nil {
		t.Errorf("ValidateFullNodeID(mumbai, mumbai-1): %v", err)
	}
	for _, bad := range []string{"1", "eu-1", "mumbai-", "mumbai-mumbai-1", "mumbai-A", "mumbai-" + strings.Repeat("a", 34)} {
		if err := ValidateFullNodeID("mumbai", bad); err == nil {
			t.Errorf("ValidateFullNodeID(mumbai, %q) succeeded", bad)
		}
	}
	for name, want := range map[string]string{
		"Mumbai":                "mumbai",
		"US East":               "us-east",
		"Zürich":                "zurich",
		"123":                   "r-123",
		strings.Repeat("x", 60): strings.Repeat("x", RegionPrefixMax),
	} {
		if got := SlugBase(name, RegionPrefixMax); got != want {
			t.Errorf("SlugBase(%q) = %q, want %q", name, got, want)
		}
	}
}
