package usermachines

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func TestTransferDestinationDefaultPerWorkspace(t *testing.T) {
	f := newWorkspaceMachineFixture(t)
	second := f.machine + "_2"
	third := f.machine + "_3"
	if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.user_machines
(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
VALUES($1,$3,$1,'linux','amd64','/workspace','online','occupied',true,ARRAY['file_receive'],ARRAY['file_receive']),
      ($2,$3,$2,'linux','amd64','/workspace','online','occupied',true,ARRAY['file_receive'],ARRAY['file_receive'])`, second, third, f.account); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation)
VALUES($1,'machine',$3,$4,true,1),($2,'machine',$5,$4,true,1)`, f.teamOne, f.teamTwo, second, f.account, third); err != nil {
		t.Fatal(err)
	}
	personal := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	teamOne := workspace.WithContext(f.ctx, workspace.Scope{ID: f.teamOne, TeamID: f.teamOne})
	teamTwo := workspace.WithContext(f.ctx, workspace.Scope{ID: f.teamTwo, TeamID: f.teamTwo})

	if _, err := f.service.SetTransferDestinationDefault(personal, f.account, f.machine); err != nil {
		t.Fatalf("set personal default: %v", err)
	}
	if _, err := f.service.SetTransferDestinationDefault(teamOne, f.account, second); err != nil {
		t.Fatalf("set teamOne default: %v", err)
	}
	if _, err := f.service.SetTransferDestinationDefault(teamTwo, f.account, third); err != nil {
		t.Fatalf("set teamTwo default: %v", err)
	}
	// A machine not in teamOne cannot be set as teamOne's default.
	if _, err := f.service.SetTransferDestinationDefault(teamOne, f.account, third); !errors.Is(err, ErrTransferDestinationInvalid) {
		t.Fatalf("set foreign workspace machine in teamOne: %v, want ErrTransferDestinationInvalid", err)
	}
	for name, tc := range map[string]struct {
		ctx  workspace.Scope
		want string
	}{
		"personal": {workspace.Scope{ID: "personal"}, f.machine},
		"teamOne":  {workspace.Scope{ID: f.teamOne, TeamID: f.teamOne}, second},
		"teamTwo":  {workspace.Scope{ID: f.teamTwo, TeamID: f.teamTwo}, third},
	} {
		got, err := f.service.TransferDestinationDefault(workspace.WithContext(f.ctx, tc.ctx), f.account)
		if err != nil || got.ID != tc.want {
			t.Fatalf("%s default = %q %v, want %q", name, got.ID, err, tc.want)
		}
	}
	// Clearing one workspace's default leaves the others intact.
	if err := f.service.ClearTransferDestinationDefault(teamOne, f.account); err != nil {
		t.Fatalf("clear teamOne default: %v", err)
	}
	if _, err := f.service.TransferDestinationDefault(teamOne, f.account); !errors.Is(err, ErrNotFound) {
		t.Fatalf("teamOne default after clear: %v, want ErrNotFound", err)
	}
	if got, err := f.service.TransferDestinationDefault(personal, f.account); err != nil || got.ID != f.machine {
		t.Fatalf("personal default after clearing teamOne = %q %v, want %q", got.ID, err, f.machine)
	}
	if got, err := f.service.TransferDestinationDefault(teamTwo, f.account); err != nil || got.ID != third {
		t.Fatalf("teamTwo default after clearing teamOne = %q %v, want %q", got.ID, err, third)
	}
}
