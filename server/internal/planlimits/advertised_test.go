package planlimits

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func TestAdvertisedFollowsTheConfiguredLimits(t *testing.T) {
	was := current.Load()
	t.Cleanup(func() { current.Store(was) })
	l := config.Default().Billing.Limits
	l.Machines.Pro, l.RawTunnels.Pro, l.RawTunnels.TeamPerSeat = 77, 8, 9
	Configure(l, "")

	pro := Advertised(Scope{Account: "a"}, "pro-month")
	if pro[Machines] == nil || *pro[Machines] != 77 || *pro[Publications] != l.Publications.Pro || *pro[BrowserTerminals] != l.BrowserTerminals.Pro || *pro[RawTunnels] != 8 {
		t.Fatalf("pro: %v", pro)
	}
	team := Advertised(Scope{Account: "a", Team: "acme"}, "team-month")
	if len(team) != 4 || team[Machines] != nil || team[Publications] != nil || team[BrowserTerminals] != nil || *team[RawTunnels] != 9 {
		t.Fatalf("a team is unlimited but for TCP and UDP tunnels per seat: %v", team)
	}
}
