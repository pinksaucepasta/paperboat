package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/textinput"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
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
	// What cannot run on Free is not offered: resuming a tunnel with a TCP or UDP port is refused there.
	const choose = "pause one and resume another"
	if !strings.Contains(out.String(), choose) {
		t.Fatal(out.String())
	}
	out.Reset()
	paused.Protocols = []string{"http", "udp"}
	if err := writeTunnelTable(&out, []api.Tunnel{paused}, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), choose) || !strings.Contains(out.String(), "when you upgrade") {
		t.Fatal(out.String())
	}
}

// A tunnel past its end, lasting or temporary, is over: no link to click, and only its details to look at.
func TestEndedTunnelOffersOnlyItsDetails(t *testing.T) {
	past := time.Now().Add(-time.Minute)
	cases := []api.Tunnel{
		{ID: "tun_1", Name: "web", StableEndpoint: "https://web.example.test", DesiredState: "active", SummaryCode: "ready", ExpiresAt: &past},
		{ID: "tun_2", Name: "gone", StableEndpoint: "https://gone.example.test", DesiredState: "deleted", SummaryCode: "ready"},
		{ID: "tun_3", Name: "exp", StableEndpoint: "https://exp.example.test", DesiredState: "active", SummaryCode: "expired"},
		{ID: "tun_4", Name: "lost", StableEndpoint: "https://lost.example.test", DesiredState: "active", Lease: &tunnelv1.Lease{State: "owner_disconnected"}},
	}
	for _, ended := range cases {
		var out strings.Builder
		if err := writeTunnelTable(&out, []api.Tunnel{ended}, false); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); !strings.Contains(got, "ended") || strings.Contains(got, "active") || strings.Contains(got, "https://") {
			t.Errorf("%s: %s", ended.ID, got)
		}
		if items := linkItems(shareLinkOf(ended, "")); len(items) != 1 || items[0].ID != "status" {
			t.Errorf("%s: %+v", ended.ID, items)
		}
	}
	for _, state := range []string{"expired", "stopped", "owner_disconnected"} {
		if items := linkItems(shareLink{temporary: true, state: state, url: "https://p.example.test"}); len(items) != 1 || items[0].ID != "status" {
			t.Errorf("temporary %s: %+v", state, items)
		}
	}
}

// Every screen of a temporary tunnel, and the share menu once it is permanent, says why it is paused.
func TestPlanPauseIsNamedInTheTemporaryConsoleAndAfterMakingItPermanent(t *testing.T) {
	model := temporaryConsoleModel{ctx: context.Background(), lease: tunnellease.Lease{Endpoint: "https://web.example.test", State: "paused"}, width: 100, height: 30, input: textinput.New()}
	header, _ := model.frame()
	if !strings.Contains(strings.Join(header, "\n"), pausedByPlan) || !strings.Contains(model.content(), pausedByPlan) {
		t.Fatalf("%q\n%s", header, model.content())
	}
	if got := tunnelShareLink(api.Tunnel{DesiredState: "paused", PausedByPlan: true}).stateLabel(); got != pausedByPlan {
		t.Fatal(got)
	}
}
