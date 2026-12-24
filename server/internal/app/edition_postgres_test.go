package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// nobodySlowed is an edition's traffic gate with nobody past their included traffic.
type nobodySlowed struct{}

func (nobodySlowed) Denied(context.Context, string, time.Time) bool { return false }

func (nobodySlowed) DeniedAmong(context.Context, []string, time.Time, int) []string { return nil }

// A server without server/ee has no plans: every workspace has everything, whatever the settings say. The full server's plans
// apply again on the same database, and the core then refuses it.
func TestTheCoreServerIncludesEverythingAndRefusesTheFullServersDatabasePostgres(t *testing.T) {
	cfg := config.Default()
	cfg.Mail.ConsoleOrigin, cfg.Mail.SiteURL = "https://console.example.test", "https://example.test"
	configureAppTestDatabase(t, &cfg)
	t.Cleanup(func() { planlimits.Configure(config.Default().Billing.Limits, "") })
	start := func(edition Edition) (*App, error) {
		return New(Options{Edition: edition, Config: cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	}
	core, err := start(Edition{})
	if err != nil {
		t.Fatal(err)
	}
	store := core.db
	defer store.Close()
	// Every plan keeps connection logs, so the console's plan notice for them is never asked for.
	if b := cfg.WithoutPlans().Business; b.FlowRetentionFree == 0 || b.FlowRetentionPro == 0 {
		t.Error("a workspace without plans keeps no connection logs")
	}
	if !reflect.DeepEqual(core.serverNodes.Config, cfg) {
		t.Error("a new server node gets the configuration without plans, which it refuses to load")
	}
	ctx := t.Context()
	x := fmt.Sprint(time.Now().UnixNano())
	owner, member, team := "ed_o_"+x, "ed_m_"+x, "ed-t-"+x
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{owner, member} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner)
	answers := func() (entitled, gated bool) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT paperboat.team_paid_entitled($1),paperboat.workspace_navigation_gated('preview','p',$2,NULL)`, team, owner).Scan(&entitled, &gated); err != nil {
			t.Fatal(err)
		}
		return entitled, gated
	}

	if entitled, gated := answers(); !entitled || gated {
		t.Fatalf("on the core the team is entitled=%v and a personal link is gated=%v", entitled, gated)
	}
	for _, scope := range []planlimits.Scope{{Account: owner}, {Account: owner, Team: team}} {
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			overview, err := planlimits.OverviewTx(ctx, tx, scope)
			if err != nil {
				return err
			}
			for kind, usage := range overview.Usage {
				if usage.Limit != nil {
					t.Errorf("%+v: %s has the limit %d", scope, kind, *usage.Limit)
				}
				if err := planlimits.CheckTx(ctx, tx, scope, kind); err != nil {
					t.Errorf("%+v: %s: %v", scope, kind, err)
				}
			}
			if err := (planlimits.Everything{}).ReserveUserMachineSeat(ctx, tx, owner); err != nil {
				t.Errorf("a machine: %v", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	invite := func() error {
		_, err := teams.NewService(store).Invite(ctx, owner, team, teams.InviteRequest{OperationID: "invite_" + x, ExpectedGeneration: 1, AccountID: member})
		return err
	}
	if err := invite(); err != nil {
		t.Fatalf("an invitation without a seat: %v", err)
	}
	exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=$2 WHERE team_id=$1`, team, owner)
	if entitled, _ := answers(); entitled {
		t.Fatal("a suspended team is entitled")
	}
	exec(`UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, team)

	again, err := start(Edition{})
	if err != nil {
		t.Fatalf("the core does not start again: %v", err)
	}
	_ = again.db.Close()
	speeds := controlplane.PlanSpeeds{Workspace: nobodySlowed{}, RelayPool: nobodySlowed{}, Plans: func(context.Context, []string) (map[string][]limits.Plan, error) { return nil, nil }}
	edition := func(speeds controlplane.PlanSpeeds) Edition {
		return Edition{Parts: func(Core) (Parts, error) { return Parts{PlanSpeeds: speeds}, nil }}
	}
	for field, drop := range map[string]func(*controlplane.PlanSpeeds){
		"Workspace": func(s *controlplane.PlanSpeeds) { s.Workspace = nil },
		"RelayPool": func(s *controlplane.PlanSpeeds) { s.RelayPool = nil },
		"Plans":     func(s *controlplane.PlanSpeeds) { s.Plans = nil },
	} {
		incomplete := speeds
		drop(&incomplete)
		if _, err := start(edition(incomplete)); err == nil || !strings.Contains(err.Error(), "PlanSpeeds."+field+" is not set") {
			t.Fatalf("an edition without %s: %v", field, err)
		}
	}
	full, err := start(edition(speeds))
	if err != nil {
		t.Fatal(err)
	}
	_ = full.db.Close()
	if entitled, gated := answers(); entitled || !gated {
		t.Fatalf("on the full server a team that pays nothing is entitled=%v and a free link is gated=%v", entitled, gated)
	}
	if _, err := start(Edition{}); err == nil || !strings.Contains(err.Error(), "belongs to the full Paperboat server") {
		t.Fatalf("the core on the full server's database: %v", err)
	}
}
