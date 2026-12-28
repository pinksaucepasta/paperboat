package selfhost

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// A team's own servers are the team's: a member reads and changes them with the team's SSO sign-in, and a suspended team changes
// nothing but may take a server out. What runs goes on: the machine an install line is run on is not asked for its maker's sign-in.
func TestATeamsServersAskForItsSSOSignIn(t *testing.T) {
	f := newEnrollFixture(t)
	ctx := t.Context()
	admin, exempt, other, team := f.user("admin"), f.user("exempt"), f.user("other"), "team_"+f.stamp
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, team, f.owner)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active,sso_exempt) VALUES($1,$2,1,'admin',true,false),($1,$3,1,'admin',true,false),($1,$4,1,'admin',true,true)`, team, f.owner, admin, exempt)
	t.Cleanup(func() {
		for _, table := range []string{"selfhost_server_accounts", "selfhost_servers", "selfhost_regions", "selfhost_join_tokens", "selfhost_pool_policies", "workspace_edge_sets", "workspace_edge_wakes"} {
			f.exec(`DELETE FROM paperboat.`+table+` WHERE scope_id=$1`, team)
		}
		f.exec(`DELETE FROM paperboat.team_members WHERE team_id=$1`, team)
		f.exec(`DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	signedIn := func(yes bool) {
		f.exec(`UPDATE paperboat.team_members SET sso_verified_at=CASE WHEN $3 THEN now() END WHERE team_id=$1 AND account_id=$2`, team, admin, yes)
	}
	scope := Scope{Kind: "team", ID: team}
	line := func(node string) (Join, string) {
		t.Helper()
		join, token, err := f.service.CreateJoin(ctx, admin, scope, "eu", node, "Frankfurt "+node, false)
		if err != nil {
			t.Fatal(err)
		}
		return join, token
	}

	signedIn(true)
	if _, err := f.service.CreateRegion(ctx, admin, scope, "Europe", "eu"); err != nil {
		t.Fatal(err)
	}
	join, token := line("1")
	_, second := line("2")
	signedIn(false)
	if err := f.join(newServer(t, "eu"), token); err != nil {
		t.Fatalf("a machine joins with a line whose maker's sign-in ran out: %v", err)
	}
	var server, installation string
	if err := f.store.SQL().QueryRowContext(ctx, `SELECT server_id,id FROM paperboat.selfhost_installations WHERE scope_id=$1 LIMIT 1`, team).Scan(&server, &installation); err != nil {
		t.Fatal(err)
	}
	name := "New name"
	type action func(actor string) error
	reads := map[string]action{
		"regions":       func(a string) error { _, err := f.service.ListRegions(ctx, a, scope); return err },
		"servers":       func(a string) error { _, err := allServers(f.service, ctx, a, scope, false); return err },
		"server":        func(a string) error { _, err := f.service.GetServer(ctx, a, scope, server, false); return err },
		"installations": func(a string) error { _, err := f.service.ListScoped(ctx, a, scope, false); return err },
		"inventory": func(a string) error {
			_, err := f.service.ListScopedInventory(ctx, a, scope, false, InventoryOptions{Limit: 5})
			return err
		},
		"installation": func(a string) error { _, err := f.service.GetInstallation(ctx, a, installation, false); return err },
		"join":         func(a string) error { _, err := f.service.GetJoin(ctx, a, join.JoinID, false); return err },
		"pool":         func(a string) error { _, err := f.service.PoolScoped(ctx, a, "tunnel", scope); return err },
		"own regions":  func(a string) error { _, err := f.service.OwnTunnelRegions(ctx, a, scope, "example.test"); return err },
	}
	changes := map[string]action{
		"create a region": func(a string) error { _, err := f.service.CreateRegion(ctx, a, scope, "Asia", "asia"); return err },
		"rename a region": func(a string) error { _, err := f.service.RenameRegion(ctx, a, scope, "eu", "EU"); return err },
		"delete a region": func(a string) error { return f.service.DeleteRegion(ctx, a, scope, "eu") },
		"make a line": func(a string) error {
			_, _, err := f.service.CreateJoin(ctx, a, scope, "eu", "3", "Three", false)
			return err
		},
		"change a server": func(a string) error {
			_, err := f.service.ChangeServer(ctx, a, scope, server, ServerChange{Name: &name}, false)
			return err
		},
		"update a server": func(a string) error {
			_, err := f.service.UpdateServer(ctx, a, scope, server, "v1.0.0", false)
			return err
		},
		"update a node": func(a string) error {
			_, err := f.service.RequestUpdate(ctx, a, installation, false, "v1.0.0")
			return err
		},
		"check the ports": func(a string) error { _, err := f.service.CheckServerPorts(ctx, a, scope, server, false); return err },
		"share a server":  func(a string) error { _, err := f.service.CreateShareCode(ctx, a, scope, server); return err },
		"see a share code": func(a string) error {
			return f.service.InspectShareCode(ctx, a, scope, "0000-0000-0000-0000")
		},
		"use a share code": func(a string) error {
			_, err := f.service.AddSharedServer(ctx, a, scope, "0000-0000-0000-0000", "eu", "1", "Node")
			return err
		},
		"set the pool": func(a string) error {
			_, err := f.service.SetPoolScoped(ctx, a, "tunnel", Policy{Mode: "managed-only"}, scope)
			return err
		},
		"set the pair": func(a string) error {
			_, err := f.service.SetEdgePair(ctx, a, scope, "self_hosted", "eu", "")
			return err
		},
		"enroll a node": func(a string) error {
			_, err := f.service.Enroll(ctx, a, EnrollRequest{Address: joinAddress, Code: "x", Scope: scope}, false)
			return err
		},
	}
	removals := map[string]action{
		"remove a node":   func(a string) error { return f.service.RemoveScoped(ctx, a, installation, false) },
		"remove a server": func(a string) error { return f.service.RemoveServer(ctx, a, scope, server, false) },
	}
	for _, group := range []map[string]action{reads, changes, removals} {
		for what, ask := range group {
			if err := ask(admin); !errors.Is(err, teams.ErrSSORequired) {
				t.Errorf("%s without the sign-in: %v", what, err)
			}
		}
	}
	for what, ask := range reads {
		for _, actor := range []string{f.owner, exempt} {
			if err := ask(actor); err != nil {
				t.Errorf("%s as %s, who is not asked: %v", what, actor, err)
			}
		}
		if err := ask(other); err == nil || errors.Is(err, teams.ErrSSORequired) {
			t.Errorf("%s as a stranger, who may not hear of the team: %v", what, err)
		}
	}
	if mine, err := f.service.List(ctx, admin); err != nil || len(mine) != 0 {
		t.Errorf("the list of everything a person has holds the team's before the sign-in: %d, %v", len(mine), err)
	}
	var recorded int
	if err := f.store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND sso_bypass_recorded_at IS NOT NULL`, team, exempt).Scan(&recorded); err != nil || recorded != 1 {
		t.Errorf("an exempt member is recorded: %d, %v", recorded, err)
	}

	signedIn(true)
	if mine, err := f.service.List(ctx, admin); err != nil || len(mine) != 2 {
		t.Errorf("everything a person has, signed in: %d, %v", len(mine), err)
	}
	f.exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=$2 WHERE team_id=$1`, team, f.owner)
	for what, ask := range reads {
		if err := ask(admin); err != nil {
			t.Errorf("%s of a suspended team: %v", what, err)
		}
	}
	for what, ask := range changes {
		if err := ask(admin); !errors.Is(err, teams.ErrSuspended) {
			t.Errorf("%s in a suspended team: %v", what, err)
		}
	}
	node := newServer(t, "eu")
	wantJoinError(t, f.join(node, second), "join_not_allowed")
	if node.inspects.Load() != 0 {
		t.Error("a suspended team's line reached the machine")
	}
	if err := f.service.RemoveServer(ctx, admin, scope, server, false); err != nil {
		t.Errorf("a suspended team takes its server out: %v", err)
	}
}

// allServers is the scope's first page at the largest size, more than any test makes.
func allServers(s *Service, ctx context.Context, actor string, scope Scope, operator bool) ([]Server, error) {
	page, err := s.ListServers(ctx, actor, scope, operator, paging.MaximumLimit, 0)
	return page.Items, err
}
