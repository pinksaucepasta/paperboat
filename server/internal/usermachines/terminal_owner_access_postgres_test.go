package usermachines

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
)

// A terminal is its owner's only while they may use `terminal` on its machine now. Someone removed from the team kept an
// operating shell on the team's machine through the browser ticket, could make join codes for it, and everyone they had
// shared it with stayed too. Each way to lose the machine ends all of it, and leaves the machine owner's own terminal.
func TestTerminalAccessEndsWithItsOwnersPostgres(t *testing.T) {
	inTx := func(t *testing.T, f workspaceMachineFixture, change func(context.Context, *db.Tx) error) {
		t.Helper()
		if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := teams.Lock(ctx, tx); err != nil {
				return err
			}
			return change(ctx, tx)
		}); err != nil {
			t.Fatal(err)
		}
	}
	for name, lose := range map[string]func(*testing.T, workspaceMachineFixture, string){
		"member removed": func(t *testing.T, f workspaceMachineFixture, mate string) {
			inTx(t, f, func(ctx context.Context, tx *db.Tx) error { return teams.RemoveMemberTx(ctx, tx, f.teamOne, mate) })
		},
		"terminal rule removed": func(t *testing.T, f workspaceMachineFixture, _ string) {
			teamstest.SetMachineAccess(t, f.store, f.teamOne, f.machine, "", "files")
		},
		"team deleted": func(t *testing.T, f workspaceMachineFixture, _ string) {
			inTx(t, f, func(ctx context.Context, tx *db.Tx) error { return teams.DeleteTeamTx(ctx, tx, f.teamOne) })
		},
		"team suspended": func(t *testing.T, f workspaceMachineFixture, _ string) {
			if _, err := f.store.SQL().ExecContext(f.ctx, `UPDATE teams SET suspended=true,suspended_at=now(),suspended_by=$2 WHERE team_id=$1`, f.teamOne, f.account); err != nil {
				t.Fatal(err)
			}
		},
		"machine taken out of the team": func(t *testing.T, f workspaceMachineFixture, _ string) {
			if _, err := f.store.SQL().ExecContext(f.ctx, `UPDATE team_resource_bindings SET active=false,generation=generation+1 WHERE team_id=$1 AND resource_kind='machine' AND resource_id=$2`, f.teamOne, f.machine); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkspaceMachineFixture(t)
			mate := addTeammate(t, f)
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
					t.Fatalf("%s: %v", query, err)
				}
			}
			own, theirs, viewerAccess := "oa_own_"+f.suffix, "oa_mate_"+f.suffix, "oa_view_"+f.suffix
			exec(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,desired_state,runtime_state) VALUES
($1,$3,$4,NULL,'own','open','running'),($2,$3,$5,$6,'theirs','open','running')`, own, theirs, f.machine, f.account, mate, f.teamOne)
			// The mate shared it with an invited email, with a code, and natively in a second team the machine's rules do not reach.
			exec(`UPDATE users SET email_verified=true WHERE id=$1`, f.account)
			if _, err := f.service.SetTerminalBrowserAccessPolicy(f.ctx, mate, theirs, TerminalBrowserAccessPolicyMutation{ExpectedGeneration: 1, Audience: "specific_emails", AllowedEmails: []string{f.account + "@invalid.test"}}); err != nil {
				t.Fatal(err)
			}
			code := TerminalCodeAccessMutation{Enabled: true, Role: TerminalBrowserRoleViewer, ExpiresInSeconds: 3600}
			shared, err := f.service.SetTerminalCodeAccess(f.ctx, mate, theirs, code)
			if err != nil {
				t.Fatal(err)
			}
			guest, err := f.service.JoinTerminalWithCode(f.ctx, theirs, shared.Code, "Guest", "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM team_resource_bindings WHERE resource_id=$1`, theirs)
			})
			exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.teamTwo, mate)
			exec(`INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,terminal_process_generation) VALUES($1,'terminal_session',$2,$3,1)`, f.teamTwo, theirs, mate)
			exec(`INSERT INTO team_terminal_session_grants(team_id,terminal_session_id,audience,role,active) VALUES($1,$2,'all_members','viewer',true)`, f.teamTwo, theirs)
			exec(`INSERT INTO user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,capabilities,operation_id,expires_at,team_id,terminal_session_id,terminal_role,terminal_grant_generation,terminal_binding_generation,terminal_membership_generation,terminal_team_generation)
VALUES('control_plane_signed',$1,$2,$3,$4,$1,'https://machine.invalid',$1,ARRAY[]::text[],$5,now()+interval '5 minutes',$6,$5,'viewer',1,1,1,1)`, viewerAccess, f.machine, f.account, "env_"+f.suffix, theirs, f.teamTwo)

			listed := func(account string) map[string]bool {
				t.Helper()
				items, err := f.service.TerminalSessionCatalog(f.ctx, account)
				if err != nil {
					t.Fatal(err)
				}
				out := map[string]bool{}
				for _, item := range items {
					out[item.ID] = true
				}
				return out
			}
			before, err := f.service.ResolveTerminalBrowserRole(f.ctx, f.account, own)
			if err != nil {
				t.Fatal(err)
			}
			if decision, err := f.service.ResolveTerminalBrowserRole(f.ctx, mate, theirs); err != nil || decision.Role != TerminalBrowserRoleOwner {
				t.Fatalf("the member's own terminal = %+v, %v", decision, err)
			}
			if decision, err := f.service.ResolveTerminalBrowserRole(f.ctx, f.account, theirs); err != nil || decision.Role != TerminalBrowserRoleViewer {
				t.Fatalf("the invited person = %+v, %v", decision, err)
			}
			if _, err := f.service.ResolveTerminalGuestRole(f.ctx, guest.ID, theirs); err != nil {
				t.Fatal(err)
			}
			if !listed(mate)[theirs] || !listed(f.account)[own] || !listed(f.account)[theirs] {
				t.Fatal("a terminal is missing from the list of someone with access")
			}

			lose(t, f, mate)

			code.ExpectedGeneration, code.Reset = 1, true
			for what, call := range map[string]func() error{
				"browser role":            func() error { _, err := f.service.ResolveTerminalBrowserRole(f.ctx, mate, theirs); return err },
				"invited person":          func() error { _, err := f.service.ResolveTerminalBrowserRole(f.ctx, f.account, theirs); return err },
				"guest":                   func() error { _, err := f.service.ResolveTerminalGuestRole(f.ctx, guest.ID, theirs); return err },
				"new join code":           func() error { _, err := f.service.SetTerminalCodeAccess(f.ctx, mate, theirs, code); return err },
				"read code access":        func() error { _, err := f.service.TerminalCodeAccess(f.ctx, mate, theirs); return err },
				"read the browser policy": func() error { _, err := f.service.TerminalBrowserAccessPolicy(f.ctx, mate, theirs); return err },
				"change the browser policy": func() error {
					_, err := f.service.SetTerminalBrowserAccessPolicy(f.ctx, mate, theirs, TerminalBrowserAccessPolicyMutation{ExpectedGeneration: 2, Audience: "owner"})
					return err
				},
				"sharing": func() error { _, err := f.service.TerminalSessionSharing(f.ctx, mate, theirs); return err },
				"rename": func() error {
					_, err := f.service.RenameTerminalSession(f.ctx, mate, f.machine, theirs, "renamed")
					return err
				},
				"close": func() error { _, err := f.service.CloseTerminalSession(f.ctx, mate, f.machine, theirs); return err },
			} {
				if err := call(); !errors.Is(err, ErrTerminalSessionNotFound) {
					t.Errorf("%s: %v, want not found", what, err)
				}
			}
			if _, err := f.service.JoinTerminalWithCode(f.ctx, theirs, shared.Code, "Late", ""); !errors.Is(err, ErrTerminalCodeInvalid) {
				t.Errorf("the old code still joins: %v", err)
			}
			broken, cancel := context.WithCancel(f.ctx)
			cancel()
			if err := f.service.terminalNotListed(broken, mate, theirs); !errors.Is(err, context.Canceled) {
				t.Errorf("a database that does not answer: %v, want its error", err)
			}
			if listed(mate)[theirs] || listed(f.account)[theirs] {
				t.Error("the terminal is still listed")
			}
			var state string
			if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT state FROM user_machine_access_sessions WHERE id=$1`, viewerAccess).Scan(&state); err != nil || state != "revoked" {
				t.Errorf("the native viewer's access is %q (%v), want revoked", state, err)
			}

			// The machine's owner did not lose anything.
			after, err := f.service.ResolveTerminalBrowserRole(f.ctx, f.account, own)
			if err != nil || !sameTerminalBrowserDecision(before, after) || !listed(f.account)[own] {
				t.Errorf("the owner's own terminal changed: %+v -> %+v, %v", before, after, err)
			}
		})
	}
}
