package teaminbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// A signed-in app sends as itself: its source is its machine id. It sends without approval to its
// account's own machines and to a team's machine, and through the recipient's approval to a teammate's; an app of another
// account, a session id or a desktop session posing as a source and a signed-out app are refused.
func TestPostgresAppSendsAsItsOwnSource(t *testing.T) {
	store := inboxTestStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, member, stranger, team := "tp_owner_"+suffix, "tp_member_"+suffix, "tp_stranger_"+suffix, "tp-team-"+suffix
	destination := "tp_destination_" + suffix
	ownerApp, memberApp, strangerApp, desktop := "tp_app_o_"+suffix, "tp_app_m_"+suffix, "tp_app_s_"+suffix, "tp_desktop_"+suffix
	for _, account := range []string{owner, member, stranger} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active')`, account); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []struct{ id, account, kind string }{{ownerApp, owner, "app"}, {memberApp, member, "app"}, {strangerApp, stranger, "app"}, {desktop, member, "desktop"}} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'paperboat','Pixel 9',$3,'android','{machines:connect}','active',now(),now())`, s.id, s.account, s.kind); err != nil {
			t.Fatal(err)
		}
		if s.kind != "app" {
			continue
		}
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.phones(id,user_id,installation_hash,session_id,name,os,created_at) VALUES($1,$2,$3,$3,'Pixel 9','android',now())`, "machine_"+s.id, s.account, s.id); err != nil {
			t.Fatal(err)
		}
	}
	personal := destination + "_personal"
	for _, machine := range []string{destination, personal} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,ARRAY['file_receive'],ARRAY['file_receive'])`, machine, owner, "env_"+machine); err != nil {
			t.Fatal(err)
		}
	}
	authority := teams.NewService(store)
	current, err := authority.Create(ctx, owner, teams.CreateRequest{OperationID: "create_" + suffix, TeamID: team})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,period_start,period_end) VALUES($1,$2,'active',3,now()-interval '1 day',now()+interval '30 days') ON CONFLICT(id) DO UPDATE SET state='active',quantity=3,period_start=EXCLUDED.period_start,period_end=EXCLUDED.period_end`, "team:"+team, team); err != nil {
		t.Fatal(err)
	}
	if current, err = authority.Get(ctx, owner, team); err != nil {
		t.Fatal(err)
	}
	invite, err := authority.Invite(ctx, owner, team, teams.InviteRequest{OperationID: "invite_" + suffix, ExpectedGeneration: current.Generation, AccountID: member})
	if err != nil {
		t.Fatal(err)
	}
	if current, err = authority.Accept(ctx, member, invite.InvitationID, teams.AcceptRequest{OperationID: "accept_" + suffix}); err != nil {
		t.Fatal(err)
	}
	if current, err = authority.Machine(ctx, owner, team, teams.MachineRequest{OperationID: "transfer_" + suffix, ExpectedGeneration: current.Generation, MachineID: destination, Action: "transfer_to_team", Confirmation: destination}); err != nil {
		t.Fatal(err)
	}
	if _, err = authority.GrantMachine(ctx, owner, team, teams.MachineGrantRequest{OperationID: "grant_" + suffix, ExpectedGeneration: current.Generation, MachineID: destination, Audience: "all_members", Capabilities: []string{"files"}, Active: true}); err != nil {
		t.Fatal(err)
	}
	service, _ := New(store, config.Default().Access.FileTransfer)
	send := func(sender, source, id string) (Request, error) {
		return service.Create(ctx, RequestInput{RequestID: "tir_" + id + "_" + suffix, OperationID: "op_" + id + "_" + suffix, SenderAccount: sender, SourceMachineID: source, DestinationMachineID: destination, BatchID: "fb_" + id + "_" + suffix, FileCount: 1, TotalBytes: 5, ExpiresAt: time.Now().UTC().Add(time.Hour)})
	}
	if request, err := send(owner, "machine_"+ownerApp, "own"); err != nil || request.Status != "not_required" {
		t.Fatalf("app send to the account's own machine = %+v, %v; want not_required", request, err)
	}
	if request, err := send(member, "machine_"+memberApp, "team"); err != nil || request.Status != "not_required" || request.SourceMachineID != "machine_"+memberApp {
		t.Fatalf("app send to a team's machine = %+v, %v; want not_required from the app", request, err)
	}
	if current, err = authority.Get(ctx, owner, team); err != nil {
		t.Fatal(err)
	}
	if current, err = authority.Machine(ctx, owner, team, teams.MachineRequest{OperationID: "share_" + suffix, ExpectedGeneration: current.Generation, MachineID: personal, Action: "share"}); err != nil {
		t.Fatal(err)
	}
	if _, err = authority.GrantMachine(ctx, owner, team, teams.MachineGrantRequest{OperationID: "grant_shared_" + suffix, ExpectedGeneration: current.Generation, MachineID: personal, Audience: "all_members", Capabilities: []string{"files"}, Active: true}); err != nil {
		t.Fatal(err)
	}
	request, err := service.Create(ctx, RequestInput{RequestID: "tir_mate_" + suffix, OperationID: "op_mate_" + suffix, SenderAccount: member, SourceMachineID: "machine_" + memberApp, DestinationMachineID: personal, BatchID: "fb_mate_" + suffix, SealedManifest: sealedList(), FileCount: 1, TotalBytes: 5, ExpiresAt: time.Now().UTC().Add(time.Hour)})
	if err != nil || request.Status != "pending" || request.RecipientAccount != owner || request.SourceMachineID != "machine_"+memberApp || request.SourceMachineName != "Pixel 9" {
		t.Fatalf("app send to a teammate's machine = %+v, %v; want pending from the app", request, err)
	}
	decided, err := service.Decide(ctx, owner, request.RequestID, "approved", request.DecisionGeneration)
	if err != nil || decided.Status != "approved" {
		t.Fatalf("approve an app send = %+v, %v", decided, err)
	}
	for _, refused := range []struct{ name, sender, source string }{
		{"another account's app", member, "machine_" + ownerApp},
		{"a session id", member, memberApp},
		{"a desktop session as source", member, desktop},
		{"an app outside the team", stranger, "machine_" + strangerApp},
	} {
		if _, err := send(refused.sender, refused.source, strings.NewReplacer(" ", "_", "'", "").Replace(refused.name)); !errors.Is(err, ErrForbidden) {
			t.Fatalf("%s: %v, want forbidden", refused.name, err)
		}
	}
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.cli_client_sessions SET state='revoked',revoked_at=now() WHERE id=$1`, ownerApp); err != nil {
		t.Fatal(err)
	}
	if _, err := send(owner, "machine_"+ownerApp, "revoked"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("signed-out app: %v, want forbidden", err)
	}
}
