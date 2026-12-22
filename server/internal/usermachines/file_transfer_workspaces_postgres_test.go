package usermachines

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// pb send typed inside a Paperboat terminal names the destination's workspace; the terminal's host may be in another
// one. The host's access session belongs to the terminal's workspace, the destination is checked in the named one.
func TestSendFromATerminalToAMachineOfAnotherWorkspacePostgres(t *testing.T) {
	f, own, _ := newWorkspaceDescriptorFixture(t)
	shared := f.machine
	team := workspace.Scope{ID: f.teamOne, TeamID: f.teamOne}
	personal := workspace.Scope{ID: "personal"}
	exec := func(ctx context.Context, query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	teamstest.SetMachineAccess(t, f.store, f.teamOne, shared, "", "terminal", "files")
	exec(f.ctx, `UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, shared, f.teamOne)
	exec(f.ctx, `UPDATE paperboat.user_machines SET configured_capabilities=ARRAY['terminal_host','file_receive'],
observed_capabilities=ARRAY['terminal_host','file_receive'] WHERE id=$1`, own)
	inTeam, inPersonal := "team_terminal_"+f.suffix, "own_terminal_"+f.suffix
	exec(f.ctx, `INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name)
VALUES($1,$2,$3,$4,'team'),($5,$6,$3,NULL,'own')`, inTeam, shared, f.account, f.teamOne, inPersonal, own)
	t.Cleanup(func() {
		ctx := context.WithoutCancel(f.ctx)
		exec(ctx, `DELETE FROM paperboat.user_machine_access_sessions WHERE user_machine_id=ANY($1::text[])`, []string{own, shared})
		exec(ctx, `DELETE FROM paperboat.user_machine_terminal_sessions WHERE id=ANY($1::text[])`, []string{inTeam, inPersonal})
		exec(ctx, `UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, shared)
	})
	send := func(ctx context.Context, host, destination, session string) (FileTransferDescriptor, error) {
		return f.service.FileTransferDescriptor(ctx, f.account, host, destination, "cli_"+f.suffix, session, TransferIntent{Mode: "automatic", DeclaredBytes: 1})
	}
	for _, test := range []struct {
		name                       string
		named, other               workspace.Scope
		host, destination, session string
		hostTeam                   string
	}{
		{"team host, personal destination", personal, team, shared, own, inTeam, f.teamOne},
		{"personal host, team destination", team, personal, own, shared, inPersonal, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			named := workspace.WithContext(f.ctx, test.named)
			descriptor, err := send(named, test.host, test.destination, test.session)
			if err != nil {
				t.Fatalf("send refused: %v", err)
			}
			var machine string
			var payer sql.NullString
			if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT user_machine_id,team_id FROM paperboat.user_machine_access_sessions WHERE id=$1`,
				descriptor.Auth.AccessSessionID).Scan(&machine, &payer); err != nil || machine != test.host || payer.String != test.hostTeam {
				t.Fatalf("access session is on %q for team %q (%v), want %q for %q", machine, payer.String, err, test.host, test.hostTeam)
			}
			// The destination is still looked up in the named workspace only.
			if _, err := send(workspace.WithContext(f.ctx, test.other), test.host, test.destination, test.session); !errors.Is(err, ErrNotFound) {
				t.Fatalf("destination outside the named workspace: %v", err)
			}
			// A credential held to the named workspace does not reach a terminal of another one.
			if _, err := send(workspace.WithPin(named, test.named), test.host, test.destination, test.session); !errors.Is(err, ErrTerminalSessionNotFound) {
				t.Fatalf("pinned credential left its workspace: %v", err)
			}
		})
	}
	// Someone the team no longer lets use files on the host is refused there, whatever workspace is named.
	teamstest.SetMachineAccess(t, f.store, f.teamOne, shared, "", "terminal")
	if _, err := send(workspace.WithContext(f.ctx, personal), shared, own, inTeam); !errors.Is(err, ErrNotFound) {
		t.Fatalf("host without file access: %v", err)
	}
}
