package usermachines

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// phoneID is the machine id of the phone addCLISession signs in with an app session.
func phoneID(session string) string { return "machine_" + session }

// addCLISession inserts a signed-in cli session of deviceType for account, an app's with its phone (phoneID), and removes
// it after the test.
func addCLISession(t *testing.T, f workspaceMachineFixture, id, account, deviceType string) {
	t.Helper()
	if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at)
VALUES($1,$2,'paperboat','Pixel',$3,'android','{machines:connect}','active',now(),now())`, id, account, deviceType); err != nil {
		t.Fatal(err)
	}
	if deviceType == "app" {
		if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.phones(id,user_id,installation_hash,session_id,name,os,created_at) VALUES($1,$2,$3,$3,'Pixel','android',now())`, phoneID(id), account, id); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for query, arg := range map[string]string{`DELETE FROM paperboat.phones WHERE id=$1`: phoneID(id), `DELETE FROM paperboat.cli_client_sessions WHERE id=$1`: id} {
			if _, err := f.store.SQL().ExecContext(context.Background(), query, arg); err != nil {
				t.Error(err)
			}
		}
	})
}

// addTeammate makes a second account that is an active member of the fixture's team one (which may use f.machine).
func addTeammate(t *testing.T, f workspaceMachineFixture) string {
	t.Helper()
	mate := "ws_mate_" + f.suffix
	if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active')`, mate); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.teamOne, mate); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, q := range []string{
			`DELETE FROM paperboat.user_machine_access_sessions WHERE user_id=$1`,
			`DELETE FROM paperboat.user_machine_terminal_session_operations WHERE terminal_session_id IN (SELECT id FROM paperboat.user_machine_terminal_sessions WHERE owner_account=$1)`,
			`DELETE FROM paperboat.user_machine_terminal_sessions WHERE owner_account=$1`,
			`DELETE FROM paperboat.team_members WHERE account_id=$1`,
			`DELETE FROM paperboat.users WHERE id=$1`,
		} {
			if _, err := f.store.SQL().ExecContext(ctx, q, mate); err != nil {
				t.Errorf("teammate cleanup: %v", err)
			}
		}
	})
	return mate
}

func TestAppTerminalDescriptorNeedsNoSourceMachinePostgres(t *testing.T) {
	f, source, signer := newWorkspaceDescriptorFixture(t)
	personal := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	team := workspace.WithContext(f.ctx, workspace.Scope{ID: f.teamOne, TeamID: f.teamOne})
	mate := addTeammate(t, f)
	ownerApp, mateApp, desktop := "app_owner_"+f.suffix, "app_mate_"+f.suffix, "desktop_"+f.suffix
	addCLISession(t, f, ownerApp, f.account, "app")
	addCLISession(t, f, mateApp, mate, "app")
	addCLISession(t, f, desktop, f.account, "desktop")

	session := func(ctx context.Context, account, name string) string {
		t.Helper()
		created, err := f.service.CreateTerminalSession(ctx, account, f.machine, name, "app_"+name+f.suffix)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		// No runtime executor runs here: drop the queued create to authorize a completed session directly.
		if _, err := f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.user_machine_terminal_session_operations WHERE terminal_session_id=$1`, created.ID); err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	own, shared := session(personal, f.account, "own"), session(team, mate, "team")

	for _, test := range []struct{ name, account, app, terminal string }{
		{"own machine", f.account, ownerApp, own},
		{"team machine", mate, mateApp, shared},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := personal
			if test.account == mate {
				ctx = team
			}
			descriptor, err := f.service.ConnectTerminalSession(ctx, test.account, "", f.machine, test.app, test.terminal)
			if err != nil {
				t.Fatalf("app descriptor: %v", err)
			}
			claims, err := signer.VerifyCredential(descriptor.Terminal.Auth.Token, "https://api.paperboat.test", "terminal_operation", time.Now().UTC())
			if err != nil || claims.SourceMachineID != phoneID(test.app) || claims.CLIClientSessionID != test.app || claims.MachineID != f.machine || claims.UserID != test.account {
				t.Fatalf("app terminal credential lost its exact binding: %v", err)
			}
			if files := descriptor.FileTransfer; files != nil && (files.SourceMachineID != phoneID(test.app) || files.DestinationMachineID != f.machine) {
				t.Fatal("in-terminal upload is not bound to the app as its source")
			}
		})
	}

	for _, test := range []struct {
		name, account, source, cli, terminal string
		ctx                                  context.Context
	}{
		{"desktop without source", f.account, "", desktop, own, personal},
		{"app of another account", mate, "", ownerApp, shared, team},
		{"app naming another account's machine", mate, source, mateApp, shared, team},
		{"app naming its own session as a machine", f.account, ownerApp, ownerApp, own, personal},
		{"app naming itself as a machine", f.account, phoneID(ownerApp), ownerApp, own, personal},
		{"desktop naming the account's phone", f.account, phoneID(ownerApp), desktop, own, personal},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := f.service.ConnectTerminalSession(test.ctx, test.account, test.source, f.machine, test.cli, test.terminal); !errors.Is(err, ErrNotFound) {
				t.Fatalf("got %v, want not found", err)
			}
		})
	}

	// Create-and-connect: an app gets a plain session; a desktop without source and an app with a directory do not.
	if _, err := f.service.CreateConfiguredTerminalSessionInDirectory(personal, f.account, "", ownerApp, f.machine, "made", "app_made_"+f.suffix, ""); err != nil {
		t.Fatalf("app create-and-connect: %v", err)
	}
	for _, test := range []struct{ cli, cwd string }{{desktop, ""}, {ownerApp, "/tmp"}} {
		if _, err := f.service.CreateConfiguredTerminalSessionInDirectory(personal, f.account, "", test.cli, f.machine, "refused", "app_refused_"+test.cli+test.cwd, test.cwd); !errors.Is(err, ErrNotFound) {
			t.Fatalf("create without source for %s cwd %q: %v", test.cli, test.cwd, err)
		}
	}

	// A signed-out app is no source either.
	if _, err := f.store.SQL().ExecContext(f.ctx, `UPDATE paperboat.cli_client_sessions SET state='revoked',revoked_at=now() WHERE id=$1`, ownerApp); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ConnectTerminalSession(personal, f.account, "", f.machine, ownerApp, own); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked app: %v", err)
	}
}

// An app sends files as itself: the descriptor binds its machine id as the source, so the sender client
// and the host's file-transfer.v1 service (both need distinct non-empty ids) accept it.
func TestAppFileTransferDescriptorBindsTheAppAsSourcePostgres(t *testing.T) {
	f, source, signer := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	app, desktop, otherApp := "app_files_"+f.suffix, "desktop_files_"+f.suffix, "app_other_"+f.suffix
	addCLISession(t, f, app, f.account, "app")
	addCLISession(t, f, desktop, f.account, "desktop")
	mate := addTeammate(t, f)
	addCLISession(t, f, otherApp, mate, "app")
	for _, query := range []string{
		`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now() WHERE id IN(SELECT edge_node_id FROM paperboat.control_connector_generations WHERE machine_id=$1)`,
		`UPDATE paperboat.control_tunnel_nodes SET carriers_reported_at=now() WHERE id IN (SELECT edge_node_id FROM paperboat.runtime_carrier_attachments WHERE machine_id=$1)`,
	} {
		if _, err := f.store.SQL().ExecContext(ctx, query, f.machine); err != nil {
			t.Fatal(err)
		}
	}
	descriptor, err := f.service.FileTransferDescriptor(ctx, f.account, phoneID(app), f.machine, app, "", TransferIntent{Mode: "automatic", DeclaredBytes: 1})
	if err != nil {
		t.Fatalf("app file descriptor: %v", err)
	}
	claims, err := signer.VerifyCredential(descriptor.Auth.Token, "https://api.paperboat.test", "file_transfer", time.Now().UTC())
	if err != nil || claims.SourceMachineID != phoneID(app) || claims.CLIClientSessionID != app || claims.MachineID != f.machine || descriptor.SourceMachineID != phoneID(app) || descriptor.DestinationMachineID != f.machine || claims.MaxBytes != 1 {
		t.Fatalf("app file credential lost its exact binding: %v", err)
	}
	for _, test := range []struct{ name, account, source, cli string }{
		{"desktop naming its session", f.account, desktop, desktop},
		{"app without source", f.account, "", app},
		{"app naming another session", f.account, desktop, app},
		{"app naming its session", f.account, app, app},
		{"desktop naming the account's phone", f.account, phoneID(app), desktop},
		{"another account's app", mate, phoneID(app), app},
		{"another account's phone id", mate, phoneID(app), otherApp},
		{"app naming a foreign machine", mate, source, otherApp},
	} {
		t.Run(test.name, func(t *testing.T) {
			if d, err := f.service.FileTransferDescriptor(ctx, test.account, test.source, f.machine, test.cli, "", TransferIntent{Mode: "automatic", DeclaredBytes: 1}); !errors.Is(err, ErrNotFound) || d.Auth.Token != "" {
				t.Fatalf("got %v, want not found", err)
			}
		})
	}
}
