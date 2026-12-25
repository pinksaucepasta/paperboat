package teams

import "testing"

// A repeated change answers with the team as it is now, so it asks for the team's SSO sign-in like the first one did.
// Leaving and joining do not ask, and then say nothing of what the team holds.
func TestPostgresARepeatedChangeAsksForTheSSOSignIn(t *testing.T) {
	f := newPolicyFixture(t)
	f.exec(`UPDATE paperboat.billing_workspaces SET quantity=20 WHERE team_id=$1`, f.team)
	generation := func() uint64 {
		t.Helper()
		var out uint64
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, f.team).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	due := func(on bool) {
		t.Helper()
		f.exec(`UPDATE paperboat.teams SET sso_required=$2,sso_session_seconds=3600 WHERE team_id=$1`, f.team, on)
	}
	empty := func(what string, team Team, err error) {
		t.Helper()
		if err != nil || team.TeamID != f.team || len(team.Machines)+len(team.MachineRequests)+len(team.Members)+len(team.MachineGrants)+len(team.Grants) != 0 {
			t.Errorf("%s: %d machines, %d members, %v", what, len(team.Machines), len(team.Members), err)
		}
	}
	rename := MutationRequest{OperationID: "op-rename", ExpectedGeneration: generation(), Action: "rename", Name: "New name"}
	if _, err := f.service.Mutate(f.ctx, f.admin, f.team, rename); err != nil {
		t.Fatal(err)
	}
	invite := InviteRequest{OperationID: "op-invite", ExpectedGeneration: generation(), Email: "new@example.test"}
	if _, err := f.service.Invite(f.ctx, f.admin, f.team, invite); err != nil {
		t.Fatal(err)
	}
	due(true)
	if team, err := f.service.Mutate(f.ctx, f.admin, f.team, rename); err != ErrSSORequired {
		t.Errorf("the repeated change with the SSO sign-in due: %d machines, %v", len(team.Machines), err)
	}
	if _, err := f.service.Invite(f.ctx, f.admin, f.team, invite); err != ErrSSORequired {
		t.Errorf("the repeated invitation with the SSO sign-in due: %v", err)
	}
	f.exec(`UPDATE paperboat.team_members SET sso_verified_at=now() WHERE team_id=$1 AND account_id=$2`, f.team, f.admin)
	if team, err := f.service.Mutate(f.ctx, f.admin, f.team, rename); err != nil || len(team.Machines) == 0 {
		t.Errorf("the repeated change after the SSO sign-in: %d machines, %v", len(team.Machines), err)
	}
	if _, err := f.service.Invite(f.ctx, f.admin, f.team, invite); err != nil {
		t.Errorf("the repeated invitation after the SSO sign-in: %v", err)
	}

	leave := MutationRequest{OperationID: "op-leave", ExpectedGeneration: generation(), Action: "leave"}
	for _, what := range []string{"leaving with the SSO sign-in due", "leaving, repeated"} {
		team, err := f.service.Mutate(f.ctx, f.other, f.team, leave)
		empty(what, team, err)
	}
	due(false)
	back, err := f.service.Invite(f.ctx, f.owner, f.team, InviteRequest{OperationID: "op-back", ExpectedGeneration: generation(), AccountID: f.other})
	if err != nil {
		t.Fatal(err)
	}
	due(true)
	for _, what := range []string{"joining with the SSO sign-in due", "joining, repeated"} {
		team, err := f.service.Accept(f.ctx, f.other, back.InvitationID, AcceptRequest{OperationID: "op-accept"})
		empty(what, team, err)
	}
}
