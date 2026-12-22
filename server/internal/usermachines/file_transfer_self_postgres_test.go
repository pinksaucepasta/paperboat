package usermachines

import (
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func TestSelfFileTransferDescriptorRequiresCurrentPersonalOwnershipAndReadiness(t *testing.T) {
	f, _, signer := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	exec := func(query string) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(ctx, query, f.machine); err != nil {
			t.Fatal("update descriptor fixture failed")
		}
	}
	refresh := func() {
		// Keep the synthetic control-plane heartbeat current during remote DB tests.
		exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()
WHERE id IN(SELECT edge_node_id FROM paperboat.control_connector_generations WHERE machine_id=$1)`)
		exec(`UPDATE paperboat.control_tunnel_nodes SET carriers_reported_at=now() WHERE id IN (SELECT edge_node_id FROM paperboat.runtime_carrier_attachments WHERE machine_id=$1)`)
	}
	session := "self_session_" + f.suffix
	if _, err := f.store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machine_terminal_sessions
(id,user_machine_id,owner_account,name,launch_cwd) VALUES($1,$2,$3,'self-files','/workspace')`, session, f.machine, f.account); err != nil {
		t.Fatal("create session fixture failed")
	}
	for _, selectedSession := range []string{"", session} {
		refresh()
		descriptor, err := f.service.FileTransferDescriptorForRequest(ctx, f.account, f.machine, f.machine, "self-cli", selectedSession, "", "", TransferIntent{Mode: "automatic", DeclaredBytes: 1})
		if err != nil {
			t.Fatalf("authorized self descriptor rejected: %v", err)
		}
		token := descriptor.Auth.Token
		claims, err := signer.VerifyCredential(token, "https://api.paperboat.test", "file_transfer", time.Now().UTC())
		if err != nil || claims.SourceMachineID != f.machine || claims.MachineID != f.machine || claims.UserID != f.account || claims.CLIClientSessionID != "self-cli" || claims.SessionID != selectedSession || claims.AssignmentID == "" || descriptor.Auth.AccessSessionID != claims.AssignmentID || descriptor.SourceMachineID != f.machine || descriptor.DestinationMachineID != f.machine || descriptor.InitiatingUserID != f.account {
			t.Fatal("self descriptor lost exact signed account, source, destination, client or session binding")
		}
	}
	for _, test := range []struct {
		name, change, restore string
		want                  error
	}{
		{"disabled receive", `UPDATE paperboat.user_machines SET configured_capabilities='{}' WHERE id=$1`, `UPDATE paperboat.user_machines SET configured_capabilities=ARRAY['terminal_host','file_receive','preview_launch'] WHERE id=$1`, ErrMachineCapabilityUnavailable},
		{"unobserved receive", `UPDATE paperboat.user_machines SET observed_capabilities=ARRAY['terminal_host'] WHERE id=$1`, `UPDATE paperboat.user_machines SET observed_capabilities=configured_capabilities WHERE id=$1`, ErrMachineOffline},
		{"offline", `UPDATE paperboat.user_machines SET online=false WHERE id=$1`, `UPDATE paperboat.user_machines SET online=true WHERE id=$1`, ErrMachineOffline},
		{"released seat", `UPDATE paperboat.user_machines SET seat_state='released' WHERE id=$1`, `UPDATE paperboat.user_machines SET seat_state='occupied' WHERE id=$1`, ErrMachineOffline},
		// Gone for good answers not found before offline: a running send waits through machine_offline but must stop at
		// once for these (F14-02). They run before "revoked", whose tombstone trigger cannot be undone by a restore.
		// The first two write what RevokeUserMachine (disconnect) and DeleteUserMachine write; the third leaves the
		// tombstone columns empty so only the state check's order decides.
		{"disconnected while offline", `UPDATE paperboat.user_machines SET state='disconnected',online=false,revoked_at=now(),deleted_at=now(),disconnected_at=now() WHERE id=$1`, `UPDATE paperboat.user_machines SET state='online',online=true,revoked_at=NULL,deleted_at=NULL,disconnected_at=NULL WHERE id=$1`, ErrNotFound},
		{"deleted while offline", `UPDATE paperboat.user_machines SET state='deleted',online=false,deleted_at=now() WHERE id=$1`, `UPDATE paperboat.user_machines SET state='online',online=true,deleted_at=NULL WHERE id=$1`, ErrNotFound},
		{"disconnected state while offline", `UPDATE paperboat.user_machines SET state='disconnected',online=false WHERE id=$1`, `UPDATE paperboat.user_machines SET state='online',online=true WHERE id=$1`, ErrNotFound},
		{"revoked", `UPDATE paperboat.user_machines SET revoked_at=now(),state='revoked' WHERE id=$1`, `UPDATE paperboat.user_machines SET revoked_at=NULL,state='online' WHERE id=$1`, ErrNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			exec(test.change)
			defer exec(test.restore)
			for _, selectedSession := range []string{"", session} {
				refresh()
				descriptor, err := f.service.FileTransferDescriptorForRequest(ctx, f.account, f.machine, f.machine, "self-cli", selectedSession, "", "", TransferIntent{Mode: "automatic", DeclaredBytes: 1})
				if !errors.Is(err, test.want) || descriptor.Auth.Token != "" {
					t.Fatal("self descriptor bypassed current machine authority/readiness")
				}
			}
		})
	}
	for _, actor := range []string{"foreign-account", ""} {
		if descriptor, err := f.service.FileTransferDescriptor(ctx, actor, f.machine, f.machine, "self-cli", "", TransferIntent{Mode: "automatic", DeclaredBytes: 1}); !errors.Is(err, ErrNotFound) || descriptor.Auth.Token != "" {
			t.Fatal("foreign actor received self descriptor")
		}
	}
	if _, err := f.store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.teamOne); err != nil {
		t.Fatal("transfer fixture ownership failed")
	}
	defer exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`)
	if descriptor, err := f.service.FileTransferDescriptor(ctx, f.account, f.machine, f.machine, "self-cli", "", TransferIntent{Mode: "automatic", DeclaredBytes: 1}); !errors.Is(err, ErrNotFound) || descriptor.Auth.Token != "" {
		t.Fatal("original issuer bypassed transferred team ownership")
	}
}

func TestFileTransferModesBoundAutomaticAndSignTheModePostgres(t *testing.T) {
	f, _, signer := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	refresh := func() {
		t.Helper()
		for _, query := range []string{
			`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now() WHERE id IN(SELECT edge_node_id FROM paperboat.control_connector_generations WHERE machine_id=$1)`,
			`UPDATE paperboat.control_tunnel_nodes SET carriers_reported_at=now() WHERE id IN (SELECT edge_node_id FROM paperboat.runtime_carrier_attachments WHERE machine_id=$1)`,
		} {
			if _, err := f.store.SQL().ExecContext(ctx, query, f.machine); err != nil {
				t.Fatal("refresh descriptor fixture failed")
			}
		}
	}
	descriptor := func(intent TransferIntent) (FileTransferDescriptor, error) {
		refresh()
		return f.service.FileTransferDescriptor(ctx, f.account, f.machine, f.machine, "self-cli", "", intent)
	}
	signed := func(d FileTransferDescriptor) (string, int64) {
		t.Helper()
		token := d.Auth.Token
		claims, err := signer.VerifyCredential(token, "https://api.paperboat.test", "file_transfer", time.Now().UTC())
		if err != nil {
			t.Fatalf("verify file transfer credential: %v", err)
		}
		return claims.TransferMode, claims.MaxBytes
	}

	// Every declared send gets the mode and, for Automatic, its declared total; an undeclared one is invalid.
	at, err := descriptor(TransferIntent{Mode: "automatic", DeclaredBytes: 2_000_000_000})
	if err != nil {
		t.Fatalf("automatic at the bound: %v", err)
	}
	if mode, max := signed(at); mode != "automatic" || max != 2_000_000_000 {
		t.Fatalf("automatic claims: mode=%q max_bytes=%d", mode, max)
	}
	_, err = descriptor(TransferIntent{Mode: "automatic", DeclaredBytes: 2_000_000_001})
	var tooLarge *TransferTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.TotalBytes != 2_000_000_001 || tooLarge.MaxBytes != 2_000_000_000 {
		t.Fatalf("automatic over the bound: %v", err)
	}
	big, err := descriptor(TransferIntent{Mode: "unlimited", DeclaredBytes: 50_000_000_000})
	if err != nil {
		t.Fatalf("unlimited: %v", err)
	}
	if mode, max := signed(big); mode != "unlimited" || max != 0 {
		t.Fatalf("unlimited claims: mode=%q max_bytes=%d", mode, max)
	}
	for _, bad := range []TransferIntent{{}, {Mode: "", DeclaredBytes: 1}, {Mode: "fast", DeclaredBytes: 1}, {Mode: "automatic", DeclaredBytes: 0}, {Mode: "unlimited", DeclaredBytes: -1}} {
		if _, err := descriptor(bad); !errors.Is(err, ErrInvalidTransferIntent) {
			t.Fatalf("intent %+v: %v", bad, err)
		}
	}
}

// A native send streams peer to peer, so it is issued with no edge route: the credential still names the destination
// machine and the endpoint authority is that machine, not an edge host.
func TestNativeFileTransferDescriptorNeedsNoEdgeRoutePostgres(t *testing.T) {
	f, _, signer := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	if _, err := f.store.SQL().ExecContext(ctx, `UPDATE paperboat.control_routes SET desired_state='detached' WHERE environment_id=(SELECT environment_id FROM paperboat.user_machines WHERE id=$1)`, f.machine); err != nil {
		t.Fatalf("detach edge route: %v", err)
	}
	d, err := f.service.FileTransferDescriptor(ctx, f.account, f.machine, f.machine, "self-cli", "", TransferIntent{Mode: "automatic", DeclaredBytes: 10})
	if err != nil {
		t.Fatalf("native send without an edge route: %v", err)
	}
	if want := "https://" + f.machine + "/v1/file-transfers"; d.Endpoint != want {
		t.Fatalf("endpoint = %q, want %q", d.Endpoint, want)
	}
	claims, err := signer.VerifyCredential(d.Auth.Token, "https://api.paperboat.test", "file_transfer", time.Now().UTC())
	if err != nil || claims.MachineID != f.machine {
		t.Fatalf("credential: machine=%q err=%v", claims.MachineID, err)
	}
	var base string
	if err := f.store.SQL().QueryRowContext(ctx, `SELECT http_base_url FROM paperboat.user_machine_access_sessions WHERE id=$1`, d.Auth.AccessSessionID).Scan(&base); err != nil || base != "" {
		t.Fatalf("access session http_base_url = %q, %v", base, err)
	}
}
