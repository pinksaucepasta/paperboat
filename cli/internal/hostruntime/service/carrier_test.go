package service

import (
	"errors"
	"strings"
	"testing"
)

func testGeneration(kind string) string {
	if kind == HostdKind || kind == CarrierKind {
		return strings.Repeat("a", 32)
	}
	return ""
}

// a test VM 2026-11-04: replacing the one carrier unit refused new SSH for ~40 s.
// Each generation now has its own unit, so the new one serves before the old
// one retires, and a retired generation that exits 0 stays down.
func TestCarrierGenerationNativeDefinition(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		t.Run(platform, func(t *testing.T) {
			generation := testGeneration(CarrierKind)
			cfg := Config{Platform: platform, Kind: CarrierKind, Generation: generation, ConfigRoot: t.TempDir(), Executable: executable(t), User: "alice", Group: "staff", Arguments: []string{"daemon", "__runtime-carrier", "--generation", generation}, UpgradeMode: UpgradeReload, Controller: &controller{}}
			first, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if platform == "linux" && !strings.HasSuffix(first.DefinitionPath(), "/etc/systemd/system/paperboat-carrier-"+generation+".service") {
				t.Fatalf("carrier definition path=%q want %q", first.DefinitionPath(), "paperboat-carrier-"+generation+".service")
			}
			if platform == "darwin" && !strings.HasSuffix(first.DefinitionPath(), "/Library/LaunchDaemons/"+CarrierLabel+"."+generation+".plist") {
				t.Fatalf("carrier definition path=%q", first.DefinitionPath())
			}
			next := cfg
			next.Generation = strings.Repeat("b", 32)
			next.Arguments = []string{"daemon", "__runtime-carrier", "--generation", next.Generation}
			second, err := New(next)
			if err != nil {
				t.Fatal(err)
			}
			if second.DefinitionPath() == first.DefinitionPath() || !strings.Contains(second.DefinitionPath(), next.Generation) {
				t.Fatal("two carrier generations share one native unit")
			}
			for _, bad := range []Config{
				func() Config { c := cfg; c.Arguments = []string{"daemon", "__runtime-hostd"}; return c }(),
				func() Config { c := cfg; c.Arguments = next.Arguments; return c }(),
				func() Config {
					c := cfg
					c.Generation = ""
					c.Arguments = []string{"daemon", "__runtime-carrier"}
					return c
				}(),
			} {
				if _, err := New(bad); !errors.Is(err, ErrInvalidDefinition) {
					t.Fatalf("invalid carrier definition admitted: %v", bad.Arguments)
				}
			}
		})
	}
}
