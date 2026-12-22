package planlimits

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func TestAdvertisedFollowsTheConfiguredLimits(t *testing.T) {
	was := current.Load()
	t.Cleanup(func() { current.Store(was) })
	l := config.Default().Billing.Limits
	l.Machines.Pro, l.PublicTCP.Pro, l.PublicTCP.TeamPerSeat, l.PublicUDP.Pro, l.PublicUDP.TeamPerSeat = 77, 8, 9, 6, 7
	Configure(l, "")

	pro := Advertised(Scope{Account: "a"}, "pro-month")
	if pro[Machines] == nil || *pro[Machines] != 77 || *pro[Publications] != l.Publications.Pro || *pro[BrowserTerminals] != l.BrowserTerminals.Pro || *pro[PublicTCP] != 8 || *pro[PublicUDP] != 6 {
		t.Fatalf("pro: %v", pro)
	}
	team := Advertised(Scope{Account: "a", Team: "acme"}, "team-month")
	if len(team) != 5 || team[Machines] != nil || team[Publications] != nil || team[BrowserTerminals] != nil || *team[PublicTCP] != 9 || *team[PublicUDP] != 7 {
		t.Fatalf("a team is unlimited but for public TCP and UDP per seat: %v", team)
	}
}
