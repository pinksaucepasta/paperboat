package planlimits

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

func TestAdvertisedFollowsThePlans(t *testing.T) {
	limits.SetForTest(t, limits.Pro, func(l *limits.Limits) { l.Machines, l.RawTunnels = 77, 8 })
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.RawTunnels = 9 })
	now := limits.ForPlan(limits.Pro)

	pro := Advertised(Scope{Account: "a"}, "pro-month")
	if pro[Machines] == nil || *pro[Machines] != 77 || *pro[Publications] != now.Publications || *pro[BrowserTerminals] != now.BrowserTerminals || *pro[RawTunnels] != 8 {
		t.Fatalf("pro: %v", pro)
	}
	team := Advertised(Scope{Account: "a", Team: "acme"}, "team-month")
	if len(team) != 4 || team[Machines] != nil || team[Publications] != nil || team[BrowserTerminals] != nil || *team[RawTunnels] != 9 {
		t.Fatalf("a team is unlimited but for TCP and UDP tunnels per seat: %v", team)
	}
}
