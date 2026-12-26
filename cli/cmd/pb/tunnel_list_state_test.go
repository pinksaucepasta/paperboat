package main

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

func TestTunnelTableSaysWhyThePlanPausedOne(t *testing.T) {
	var out strings.Builder
	paused := api.Tunnel{Name: "web", DesiredState: "paused", PausedByPlan: true, UpgradeURL: "https://console.example.test/billing"}
	if err := writeTunnelTable(&out, []api.Tunnel{{Name: "mine", DesiredState: "paused"}, paused, paused}, false); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Count(got, "paused: over the Free plan's limit") != 2 || strings.Count(got, "when you upgrade: https://console.example.test/billing") != 1 {
		t.Fatal(got)
	}
}
