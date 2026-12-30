package usermachines

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func TestTerminalNamesAndDefaultPerWorkspace(t *testing.T) {
	f := newWorkspaceMachineFixture(t)
	teamstest.SetMachineAccess(t, f.store, f.teamTwo, f.machine, "", "terminal", "files")
	personal := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	teamOne := workspace.WithContext(f.ctx, workspace.Scope{ID: f.teamOne, TeamID: f.teamOne})
	teamTwo := workspace.WithContext(f.ctx, workspace.Scope{ID: f.teamTwo, TeamID: f.teamTwo})

	// Same explicit name is allowed in Personal and each team sharing the machine, and rejected twice in the same team.
	for name, ctx := range map[string]context.Context{"personal": personal, "teamOne": teamOne, "teamTwo": teamTwo} {
		session, err := f.service.CreateTerminalSession(ctx, f.account, f.machine, "dev", "dev-"+name)
		if err != nil || session.Name != "dev" {
			t.Fatalf("%s create dev: %+v %v", name, session, err)
		}
	}
	if _, err := f.service.CreateTerminalSession(teamOne, f.account, f.machine, "dev", "dev-teamone-dup"); !errors.Is(err, ErrTerminalSessionConflict) {
		t.Fatalf("duplicate dev in teamOne: %v, want ErrTerminalSessionConflict", err)
	}

	// Default terminal is unique per (machine, owner, workspace).
	for name, teamID := range map[string]sql.NullString{
		"personal": {},
		"teamOne":  {String: f.teamOne, Valid: true},
		"teamTwo":  {String: f.teamTwo, Valid: true},
	} {
		if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,is_default) VALUES($1,$2,$3,$4,'default',true)`, "def-"+name+"-"+f.machine, f.machine, f.account, teamID); err != nil {
			t.Fatalf("insert default in %s: %v", name, err)
		}
	}
	if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,is_default) VALUES($1,$2,$3,$4,'default',true)`, "def-dup-"+f.machine, f.machine, f.account, f.teamOne); !userMachineTerminalSessionUniqueViolation(err) {
		t.Fatalf("duplicate default in teamOne: %v, want unique violation", err)
	}

	// Auto-generated names skip names taken in the same workspace, not names taken only in another workspace.
	seed := []byte{0, 0, 0, 0, 0, 0, 1, 1, 1, 2, 2, 2, 3, 3, 3}
	f.service.nameRandom = bytes.NewReader(seed)
	autoPersonal, err := f.service.CreateTerminalSession(personal, f.account, f.machine, "", "auto-p1")
	if err != nil {
		t.Fatalf("auto personal 1: %v", err)
	}
	f.service.nameRandom = bytes.NewReader(seed)
	autoTeam, err := f.service.CreateTerminalSession(teamOne, f.account, f.machine, "", "auto-t1")
	if err != nil {
		t.Fatalf("auto teamOne: %v", err)
	}
	if autoTeam.Name != autoPersonal.Name {
		t.Fatalf("auto name in teamOne %q skipped Personal's %q", autoTeam.Name, autoPersonal.Name)
	}
	f.service.nameRandom = bytes.NewReader(seed)
	autoPersonal2, err := f.service.CreateTerminalSession(personal, f.account, f.machine, "", "auto-p2")
	if err != nil {
		t.Fatalf("auto personal 2: %v", err)
	}
	if autoPersonal2.Name == autoPersonal.Name {
		t.Fatalf("auto name in Personal reused %q", autoPersonal.Name)
	}
}
