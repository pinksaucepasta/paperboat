package usermachines

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// addCLISession inserts a signed-in cli session of deviceType for account and removes it after the test.
func addCLISession(t *testing.T, f workspaceMachineFixture, id, account, deviceType string) {
	t.Helper()
	if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at)
VALUES($1,$2,'paperboat','Pixel',$3,'android','{machines:connect}','active',now(),now())`, id, account, deviceType); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.cli_client_sessions WHERE id=$1`, id); err != nil {
			t.Error(err)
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

func TestPhoneTerminalDescriptorNeedsNoSourceMachinePostgres(t *testing.T) {
	f, source, signer := newWorkspaceDescriptorFixture(t)
	personal := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	team := workspace.WithContext(f.ctx, workspace.Scope{ID: f.teamOne, TeamID: f.teamOne})
	mate := addTeammate(t, f)
	ownerPhone, matePhone, desktop := "phone_owner_"+f.suffix, "phone_mate_"+f.suffix, "desktop_"+f.suffix
	addCLISession(t, f, ownerPhone, f.account, "phone")
	addCLISession(t, f, matePhone, mate, "phone")
	addCLISession(t, f, desktop, f.account, "desktop")

	session := func(ctx context.Context, account, name string) string {
		t.Helper()
		created, err := f.service.CreateTerminalSession(ctx, account, f.machine, name, "phone_"+name+f.suffix)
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

	for _, test := range []struct{ name, account, phone, terminal string }{
		{"own machine", f.account, ownerPhone, own},
		{"team machine", mate, matePhone, shared},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := personal
			if test.account == mate {
				ctx = team
			}
			descriptor, err := f.service.ConnectTerminalSession(ctx, test.account, "", f.machine, test.phone, test.terminal)
			if err != nil {
				t.Fatalf("phone descriptor: %v", err)
			}
			claims, err := signer.VerifyCredential(descriptor.Terminal.Auth.Token, "https://api.paperboat.test", "terminal_operation", time.Now().UTC())
			if err != nil || claims.SourceMachineID != test.phone || claims.CLIClientSessionID != test.phone || claims.MachineID != f.machine || claims.UserID != test.account {
				t.Fatalf("phone terminal credential lost its exact binding: %v", err)
			}
			if files := descriptor.FileTransfer; files != nil && (files.SourceMachineID != test.phone || files.DestinationMachineID != f.machine) {
				t.Fatal("in-terminal upload is not bound to the phone as its source")
			}
		})
	}

	for _, test := range []struct {
		name, account, source, cli, terminal string
		ctx                                  context.Context
	}{
		{"desktop without source", f.account, "", desktop, own, personal},
		{"phone of another account", mate, "", ownerPhone, shared, team},
		{"phone naming another account's machine", mate, source, matePhone, shared, team},
		{"phone naming its own session as a machine", f.account, ownerPhone, ownerPhone, own, personal},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := f.service.ConnectTerminalSession(test.ctx, test.account, test.source, f.machine, test.cli, test.terminal); !errors.Is(err, ErrNotFound) {
				t.Fatalf("got %v, want not found", err)
			}
		})
	}

	// Create-and-connect: a phone gets a plain session; a desktop without source and a phone with a directory do not.
	if _, err := f.service.CreateConfiguredTerminalSessionInDirectory(personal, f.account, "", ownerPhone, f.machine, "made", "phone_made_"+f.suffix, ""); err != nil {
		t.Fatalf("phone create-and-connect: %v", err)
	}
	for _, test := range []struct{ cli, cwd string }{{desktop, ""}, {ownerPhone, "/tmp"}} {
		if _, err := f.service.CreateConfiguredTerminalSessionInDirectory(personal, f.account, "", test.cli, f.machine, "refused", "phone_refused_"+test.cli+test.cwd, test.cwd); !errors.Is(err, ErrNotFound) {
			t.Fatalf("create without source for %s cwd %q: %v", test.cli, test.cwd, err)
		}
	}

	// A signed-out phone is no source either.
	if _, err := f.store.SQL().ExecContext(f.ctx, `UPDATE paperboat.cli_client_sessions SET state='revoked',revoked_at=now() WHERE id=$1`, ownerPhone); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ConnectTerminalSession(personal, f.account, "", f.machine, ownerPhone, own); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked phone: %v", err)
	}
}

// A phone sends files as itself: the descriptor binds its session id as the source endpoint, so the sender client
// and the host's file-transfer.v1 service (both need distinct non-empty ids) accept it.
func TestPhoneFileTransferDescriptorBindsThePhoneAsSourcePostgres(t *testing.T) {
	f, source, signer := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	phone, desktop, otherPhone := "phone_files_"+f.suffix, "desktop_files_"+f.suffix, "phone_other_"+f.suffix
	addCLISession(t, f, phone, f.account, "phone")
	addCLISession(t, f, desktop, f.account, "desktop")
	mate := addTeammate(t, f)
	addCLISession(t, f, otherPhone, mate, "phone")
	for _, query := range []string{
		`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now() WHERE id IN(SELECT edge_node_id FROM paperboat.control_connector_generations WHERE machine_id=$1)`,
		`UPDATE paperboat.runtime_carrier_attachments SET observed_at=now() WHERE machine_id=$1`,
	} {
		if _, err := f.store.SQL().ExecContext(ctx, query, f.machine); err != nil {
			t.Fatal(err)
		}
	}
	descriptor, err := f.service.FileTransferDescriptor(ctx, f.account, phone, f.machine, phone, "", TransferIntent{Mode: "automatic", DeclaredBytes: 1})
	if err != nil {
		t.Fatalf("phone file descriptor: %v", err)
	}
	claims, err := signer.VerifyCredential(descriptor.Auth.Token, "https://api.paperboat.test", "file_transfer", time.Now().UTC())
	if err != nil || claims.SourceMachineID != phone || claims.CLIClientSessionID != phone || claims.MachineID != f.machine || descriptor.SourceMachineID != phone || descriptor.DestinationMachineID != f.machine || claims.MaxBytes != 1 {
		t.Fatalf("phone file credential lost its exact binding: %v", err)
	}
	for _, test := range []struct{ name, account, source, cli string }{
		{"desktop naming its session", f.account, desktop, desktop},
		{"phone without source", f.account, "", phone},
		{"phone naming another session", f.account, desktop, phone},
		{"another account's phone", mate, phone, phone},
		{"phone naming a foreign machine", mate, source, otherPhone},
	} {
		t.Run(test.name, func(t *testing.T) {
			if d, err := f.service.FileTransferDescriptor(ctx, test.account, test.source, f.machine, test.cli, "", TransferIntent{Mode: "automatic", DeclaredBytes: 1}); !errors.Is(err, ErrNotFound) || d.Auth.Token != "" {
				t.Fatalf("got %v, want not found", err)
			}
		})
	}
}
