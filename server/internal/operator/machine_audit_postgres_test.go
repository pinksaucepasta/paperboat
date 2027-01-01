package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func openMachineAuditTestDB(t *testing.T) *db.DB {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(t.Context(), store); err != nil {
		store.Close()
		t.Fatal(err)
	}
	return store
}

type machineAuditFixture struct {
	user, other, op, team, env, machine, otherMachine, alias, tunnel, opID, term, sshSet, approval, pairing, helper, repo string
}

func seedMachineAuditFixture(tag string, exec func(string, ...any) error) (machineAuditFixture, error) {
	n := time.Now().UnixNano()
	x := fmt.Sprintf("%s-%d", tag, n)
	f := machineAuditFixture{
		user: "usr_ma_" + x, other: "usr_mb_" + x, op: "op_ma_" + x,
		team: "team_ma_" + x, env: "env_ma_" + x,
		machine: "um_ma_" + x, otherMachine: "um_mb_" + x, alias: "bro-" + x,
		tunnel: "tnl_ma_" + x, opID: "op_tun_" + x, term: "ts_ma_" + x,
		sshSet:   fmt.Sprintf("keyset_00000000-0000-4000-8000-%012d", n%1_000_000_000_000),
		approval: "appr_ma_" + x, pairing: "pair_ma_" + x,
		helper: "hlp_ma_" + x, repo: "repo_ma_" + x,
	}
	stmts := []struct {
		q    string
		args []any
	}{
		{`INSERT INTO users(id,workos_subject,primary_email,display_name,status) VALUES($1,$1,$1||'@example.test','Owner','active'),($2,$2,$2||'@example.test','Other','active')`, []any{f.user, f.other}},
		{`INSERT INTO operator_accounts(id,email,password_hash,status,role,display_name) VALUES($1,$1||'@example.test','unused','active','admin','Ops')`, []any{f.op}},
		{`INSERT INTO teams(team_id,owner_account,display_name,generation) VALUES($1,$2,'Team A',1)`, []any{f.team, f.user}},
		{`INSERT INTO control_environments(id,workspace_id,owner_user_id,desired_state) VALUES($1,$1,$2,'active')`, []any{f.env, f.user}},
		{`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation)
 VALUES($1,$2,$3,$4,'linux','amd64','/workspace','online','occupied',true,1),
       ($5,$2,$5,'desk','linux','amd64','/workspace','online','occupied',true,1)`, []any{f.machine, f.user, f.env, f.alias, f.otherMachine}},
		{`INSERT INTO tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id)
 VALUES($1,$2,'bro','endpoint_'||gen_random_uuid(),'https://bro-'||$3||'.example.test',$4,$2)`, []any{f.tunnel, f.user, x, f.machine}},
		{`INSERT INTO operations(id,account_id,idempotency_key,request_hash,operation_type,resource_kind,resource_id,correlation_id)
 VALUES($1,$2,'k_'||$1,decode(repeat('01',32),'hex'),'tunnel_update','tunnel',$3,'corr_'||$1)`, []any{f.opID, f.user, f.tunnel}},
		{`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,owner_account,name,desired_state,runtime_state)
 VALUES($1,$2,$3,'work','open','running')`, []any{f.term, f.machine, f.user}},
		{`INSERT INTO machine_ssh_host_key_sets(id,user_machine_id,machine_generation,observation_generation,set_fingerprint,state,reconciliation_version,observed_at)
 VALUES($1,$2,1,1,decode(repeat('02',32),'hex'),'pending',1,now())`, []any{f.sshSet, f.machine}},
		{`INSERT INTO user_machine_maintenance_approvals(id,user_machine_id,user_id,schema,action,target_version,reason,status,idempotency_key,request_hash,expires_at)
 VALUES($1,$2,$3,'paperboat.maintenance-approval/v1','update','1.0.0','test','pending','k_'||$1,decode(repeat('03',32),'hex'),now()+interval '1 hour')`, []any{f.approval, f.machine, f.user}},
		{`INSERT INTO user_machine_pairings(id,verifier_hash,user_code,requested_alias,platform,architecture,workspace_root,expires_at,public_identity_key,state,installation_state,generation,user_machine_id)
 VALUES($1,decode(repeat('04',32),'hex'),'CODE-'||substr(md5($1),1,4),'bro','linux','amd64','/',now()+interval '1 hour','pk_'||rpad($1,40,'a'),'denied','denied',1,$2)`, []any{f.pairing, f.machine}},
		{`INSERT INTO control_helpers(id,environment_id,state,generation,public_key,key_thumbprint) VALUES($1,$2,'active',1,decode(repeat('05',32),'hex'),'thumb-'||$1)`, []any{f.helper, f.env}},
		{`INSERT INTO control_config_repositories(id,owner_user_id,provider,external_ref,display_name,state) VALUES($1,$2,'github',$1,'owner/cfg','active')`, []any{f.repo, f.user}},
	}
	for _, s := range stmts {
		if err := exec(s.q, s.args...); err != nil {
			return f, err
		}
	}
	return f, nil
}

func TestMachineBoundEventsNameTheirMachineOnPostgres(t *testing.T) {
	store := openMachineAuditTestDB(t)
	defer store.Close()
	rollback := errors.New("rollback fixture")
	err := store.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
		exec := func(q string, args ...any) error {
			if _, err := tx.Exec(ctx, q, args...); err != nil {
				return fmt.Errorf("%w\n%s", err, q)
			}
			return nil
		}
		f, err := seedMachineAuditFixture("tbl", exec)
		if err != nil {
			return err
		}
		writer := audit.NewWriter(nil)
		type tc struct {
			name   string
			direct bool // resource_id itself is the machine ID
			tunnel bool // written through WriteTunnelTx
			event  audit.Event
		}
		cases := []tc{
			{name: "tunnel.created via WriteTunnelTx", tunnel: true, event: audit.Event{EventType: "tunnel.created", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "tunnel.updated via WriteTunnelTx", tunnel: true, event: audit.Event{EventType: "tunnel.updated", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "tunnel.access_changed", event: audit.Event{EventType: "tunnel.access_changed", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "tunnel.paused", event: audit.Event{EventType: "tunnel.paused", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "tunnel.resumed", event: audit.Event{EventType: "tunnel.resumed", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "tunnel.deleted", event: audit.Event{EventType: "tunnel.deleted", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "tunnel.expired", event: audit.Event{EventType: "tunnel.expired", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "tunnel.started", event: audit.Event{EventType: "tunnel.started", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "tunnel.stopped", event: audit.Event{EventType: "tunnel.stopped", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "tunnel.address_changed", event: audit.Event{EventType: "tunnel.address_changed", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "tunnel.domain_created", event: audit.Event{EventType: "tunnel.domain_created", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "tunnel.route_created", event: audit.Event{EventType: "tunnel.route_created", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "inspector.opened", event: audit.Event{EventType: "inspector.opened", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "access_key.created", event: audit.Event{EventType: "access_key.created", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "access_key.deleted", event: audit.Event{EventType: "access_key.deleted", ResourceType: "tunnel", ResourceID: f.tunnel}},
			{name: "tunnel.operation_cancelled", event: audit.Event{EventType: "tunnel.operation_cancelled", ResourceType: "operation", ResourceID: f.opID}},
			{name: "terminal.started", event: audit.Event{EventType: "terminal.started", ResourceType: "terminal_session", ResourceID: f.term}},
			{name: "terminal.renamed", event: audit.Event{EventType: "terminal.renamed", ResourceType: "terminal_session", ResourceID: f.term}},
			{name: "terminal.shared", event: audit.Event{EventType: "terminal.shared", ResourceType: "team", ResourceID: f.team, Metadata: map[string]any{"terminal_session_id": f.term}}},
			{name: "terminal.joined", event: audit.Event{EventType: "terminal.joined", ResourceType: "team", ResourceID: f.team, Metadata: map[string]any{"terminal_session_id": f.term}}},
			{name: "service.published", event: audit.Event{EventType: "service.published", ResourceType: "machine_service", ResourceID: "svc_1", Metadata: map[string]any{"workspace": "personal:" + f.user, "machine_id": f.machine}}},
			{name: "config.assigned", event: audit.Event{EventType: "config.assigned", ResourceType: "environment", ResourceID: f.env}},
			{name: "config.conflict_answered", event: audit.Event{EventType: "config.conflict_answered", ResourceType: "config_environment", ResourceID: f.env}},
			{name: "config.lease_acquired", event: audit.Event{EventType: "config.lease_acquired", ResourceType: "config_repository", ResourceID: f.repo, Metadata: map[string]any{"machine_id": f.machine}}},
			{name: "ssh.host_keys_accepted", event: audit.Event{EventType: "ssh.host_keys_accepted", ResourceType: "machine_ssh_host_key_set", ResourceID: f.sshSet}},
			{name: "ssh.port_changed", direct: true, event: audit.Event{EventType: "ssh.port_changed", ResourceType: "machine_ssh_target", ResourceID: f.machine}},
			{name: "machine.update_requested", event: audit.Event{EventType: "machine.update_requested", ResourceType: "user_machine_maintenance_approval", ResourceID: f.approval}},
			{name: "machine.denied pairing", event: audit.Event{EventType: "machine.denied", ResourceType: "pairing", ResourceID: f.pairing}},
			{name: "helper", event: audit.Event{EventType: "machine.installation_prepared", ResourceType: "helper", ResourceID: f.helper}},
			{name: "network_identity.requested", event: audit.Event{EventType: "network_identity.requested", ResourceType: "peer_endpoint_enrollment", ResourceID: "enr_1", Metadata: map[string]any{"endpoint_id": f.machine}}},
			{name: "network_certificate.registered", event: audit.Event{EventType: "network_certificate.registered", ResourceType: "peer_endpoint_certificate", ResourceID: "cert_1", Metadata: map[string]any{"endpoint_id": f.machine}}},
			{name: "network_keys.rotated", direct: true, event: audit.Event{EventType: "network_keys.rotated", ResourceType: "peer_network_identity", ResourceID: f.machine}},
			{name: "machine.renamed", direct: true, event: audit.Event{EventType: "machine.renamed", ResourceType: "user_machine", ResourceID: f.machine}},
			{name: "machine.access_started", direct: true, event: audit.Event{EventType: "machine.access_started", ResourceType: "machine_access", ResourceID: f.machine, Metadata: map[string]any{"capability": "terminal"}}},
			{name: "machine.shared", event: audit.Event{EventType: "machine.shared", ResourceType: "team", ResourceID: f.team, Metadata: map[string]any{"machine_id": f.machine}}},
			{name: "recording.replayed", event: audit.Event{EventType: "recording.replayed", ResourceType: "team", ResourceID: f.team, Metadata: map[string]any{"machine_id": f.machine}}},
			{name: "recording.share_opened personal", event: audit.Event{EventType: "recording.share_opened", ResourceType: "personal_recording", ResourceID: f.user, Metadata: map[string]any{"machine_id": f.machine}}},
			{name: "file.requested source", event: audit.Event{EventType: "file.requested", ResourceType: "personal_inbox", ResourceID: f.user, Metadata: map[string]any{"source_machine_id": f.machine, "destination_machine_id": f.otherMachine}}},
			{name: "file.received destination", event: audit.Event{EventType: "file.received", ResourceType: "team", ResourceID: f.team, Metadata: map[string]any{"source_machine_id": f.otherMachine, "destination_machine_id": f.machine}}},
			{name: "inbox.folder_changed", event: audit.Event{EventType: "inbox.folder_changed", ResourceType: "user", ResourceID: f.user, Metadata: map[string]any{"machine_id": f.machine}}},
			{name: "private_access.used", event: audit.Event{EventType: "private_access.used", ResourceType: "private_access", ResourceID: "", Metadata: map[string]any{"machine_id": f.machine}}},
			{name: "no duplicate when caller passed machine target", event: audit.Event{EventType: "tunnel.paused", ResourceType: "tunnel", ResourceID: f.tunnel, Targets: []audit.Target{{Type: "machine", ID: f.machine}}}},
		}
		for i, tc := range cases {
			id := fmt.Sprintf("ev_ma_%d_%d", time.Now().UnixNano(), i)
			tc.event.ID, tc.event.ActorUserID, tc.event.ActorType = id, f.user, audit.ActorUser
			if tc.tunnel {
				if err := audit.WriteTunnelTx(ctx, tx.Queries(), dbsqlc.InsertTunnelAuditEventParams{
					ID: id, AccountID: sql.NullString{String: f.user, Valid: true}, ActorID: sql.NullString{String: f.user, Valid: true},
					ActorUserID: sql.NullString{String: f.user, Valid: true}, ActorType: string(audit.ActorUser),
					EventType: tc.event.EventType, ChangeType: "update", Outcome: "changed",
					ResourceType: tc.event.ResourceType, ResourceID: tc.event.ResourceID,
					CorrelationID: sql.NullString{String: "corr_" + id, Valid: true}, Metadata: []byte(`{}`), CreatedAt: time.Now().UTC(),
				}); err != nil {
					return fmt.Errorf("%s: %w", tc.name, err)
				}
			} else if err := writer.WriteTx(ctx, tx, tc.event); err != nil {
				return fmt.Errorf("%s: %w", tc.name, err)
			}
			var resourceID string
			var raw sql.NullString
			if err := tx.QueryRow(ctx, `SELECT resource_id, targets::text FROM audit_events WHERE id=$1`, id).Scan(&resourceID, &raw); err != nil {
				return fmt.Errorf("%s: %w", tc.name, err)
			}
			var targets []audit.Target
			if raw.Valid {
				if err := json.Unmarshal([]byte(raw.String), &targets); err != nil {
					return fmt.Errorf("%s: %w", tc.name, err)
				}
			}
			matches := 0
			for _, tgt := range targets {
				if tgt.ID == f.machine {
					matches++
					if tgt.Type != "machine" || tgt.Name != f.alias {
						t.Errorf("%s: machine target = %+v, want type=machine name=%q", tc.name, tgt, f.alias)
					}
				}
			}
			if tc.direct {
				if resourceID != f.machine || matches != 0 {
					t.Errorf("%s: direct resource_id=%q matches=%d targets=%+v", tc.name, resourceID, matches, targets)
				}
			} else if matches != 1 {
				t.Errorf("%s: matches=%d targets=%+v, want exactly 1 entry for %s", tc.name, matches, targets, f.machine)
			}
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
}

func TestAdminMachineHistoryIncludesBoundEventsOnPostgres(t *testing.T) {
	store := openMachineAuditTestDB(t)
	defer store.Close()
	rollback := errors.New("rollback fixture")
	err := store.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
		exec := func(q string, args ...any) error {
			if _, err := tx.Exec(ctx, q, args...); err != nil {
				return fmt.Errorf("%w\n%s", err, q)
			}
			return nil
		}
		f, err := seedMachineAuditFixture("adm", exec)
		if err != nil {
			return err
		}
		writer := audit.NewWriter(nil)
		// Tunnel events (including an operator pause), terminal share, service, config, SSH host keys, update approval.
		write := func(actor string, actorType audit.ActorType, eventType, resType, resID string, meta map[string]any) error {
			return writer.WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: actorType, EventType: eventType, ResourceType: resType, ResourceID: resID, Metadata: meta})
		}
		for _, ev := range []struct {
			actor, eventType, resType, resID string
			actorType                        audit.ActorType
			meta                             map[string]any
		}{
			{f.user, "tunnel.created", "tunnel", f.tunnel, audit.ActorUser, nil},
			{f.user, "tunnel.updated", "tunnel", f.tunnel, audit.ActorUser, nil},
			{f.op, "tunnel.paused", "tunnel", f.tunnel, audit.ActorAdmin, nil},
			{f.user, "tunnel.resumed", "tunnel", f.tunnel, audit.ActorUser, nil},
			{f.user, "terminal.shared", "team", f.team, audit.ActorUser, map[string]any{"terminal_session_id": f.term}},
			{f.user, "service.published", "machine_service", "svc_adm", audit.ActorUser, map[string]any{"workspace": "personal:" + f.user, "machine_id": f.machine}},
			{f.user, "config.assigned", "environment", f.env, audit.ActorUser, nil},
			{f.user, "ssh.host_keys_accepted", "machine_ssh_host_key_set", f.sshSet, audit.ActorUser, nil},
			{f.user, "machine.update_requested", "user_machine_maintenance_approval", f.approval, audit.ActorUser, nil},
			{f.user, "machine.renamed", "user_machine", f.otherMachine, audit.ActorUser, nil},
		} {
			if err := write(ev.actor, ev.actorType, ev.eventType, ev.resType, ev.resID, ev.meta); err != nil {
				return err
			}
		}

		want := []string{"tunnel.created", "tunnel.updated", "tunnel.paused", "tunnel.resumed", "terminal.shared", "service.published", "config.assigned", "ssh.host_keys_accepted", "machine.update_requested"}
		for _, about := range []string{f.machine, f.alias} {
			page, err := readAudit(ctx, tx, "about="+about, "", 50)
			if err != nil {
				return fmt.Errorf("about=%s: %w", about, err)
			}
			var got []string
			for _, e := range page.Items {
				got = append(got, e.Action)
				if e.Action == "tunnel.resumed" && (e.Phrase != "resumed the tunnel" || e.Target.Name != "bro") {
					t.Errorf("tunnel.resumed sentence parts = phrase=%q target=%+v, want %q / %q", e.Phrase, e.Target, "resumed the tunnel", "bro")
				}
			}
			for _, w := range want {
				if !slices.Contains(got, w) {
					t.Errorf("about=%s missing %s (got %v)", about, w, got)
				}
			}
			if slices.Contains(got, "machine.renamed") {
				t.Errorf("about=%s leaked unrelated machine event: %v", about, got)
			}
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
}

func TestMachineTargetsDoNotWidenVisibilityOnPostgres(t *testing.T) {
	store := openMachineAuditTestDB(t)
	defer store.Close()
	ctx := t.Context()
	x := fmt.Sprint(time.Now().UnixNano())
	owner, teamAdmin, outsider, op := "usr_vo_"+x, "usr_va_"+x, "usr_vx_"+x, "op_v_"+x
	teamA, teamB := "team-va-"+x, "team-vb-"+x
	machine, tunnel, term, repo := "um_v_"+x, "tnl_v_"+x, "ts_v_"+x, "repo_v_"+x
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`INSERT INTO users(id,workos_subject,primary_email,display_name,status) VALUES($1,$1,$1||'@example.test','Owner','active'),($2,$2,$2||'@example.test','Admin','active'),($3,$3,$3||'@example.test','Outsider','active')`, owner, teamAdmin, outsider)
	exec(`INSERT INTO operator_accounts(id,email,password_hash,status,role,display_name) VALUES($1,$1||'@example.test','unused','active','admin','Ops')`, op)
	exec(`INSERT INTO teams(team_id,owner_account,display_name,generation) VALUES($1,$3,'Team A',1),($2,$4,'Team B',1)`, teamA, teamB, teamAdmin, outsider)
	// owner is a regular member of teamA (no audit.read) who shared personal machine M with teamA.
	exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'admin',true),($4,$5,1,'admin',true)`, teamA, owner, teamAdmin, teamB, outsider)
	exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$1,'shared-box','linux','amd64','/workspace','online','occupied',true,1)`, machine, owner)
	exec(`INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true)`, teamA, machine, owner)
	exec(`INSERT INTO tunnels(id,account_id,owner_team_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id)
 VALUES($1,$2,$3,'team-app','endpoint_'||gen_random_uuid(),'https://team-'||$4||'.example.test',$5,$2)`, tunnel, teamAdmin, teamA, x, machine)
	exec(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,owner_team_id,owner_account,name,desired_state,runtime_state)
 VALUES($1,$2,$3,$4,'pair','open','running')`, term, machine, teamA, owner)
	exec(`INSERT INTO control_config_repositories(id,owner_user_id,provider,external_ref,display_name,state) VALUES($1,$2,'github',$1,'owner/cfg','active')`, repo, owner)

	writer := audit.NewWriter(store)
	write := func(c context.Context, ev audit.Event) {
		t.Helper()
		if err := writer.Write(c, ev); err != nil {
			t.Fatal(err)
		}
	}
	teamCtx := audit.WithWorkspace(ctx, "team:"+teamA)
	write(teamCtx, audit.Event{ActorUserID: teamAdmin, ActorType: audit.ActorUser, EventType: "machine.renamed", ResourceType: "user_machine", ResourceID: machine})
	write(ctx, audit.Event{ActorUserID: teamAdmin, ActorType: audit.ActorUser, EventType: "tunnel.resumed", ResourceType: "tunnel", ResourceID: tunnel})
	write(ctx, audit.Event{ActorUserID: teamAdmin, ActorType: audit.ActorUser, EventType: "terminal.shared", ResourceType: "team", ResourceID: teamA, Metadata: map[string]any{"terminal_session_id": term}})
	write(ctx, audit.Event{ActorUserID: teamAdmin, ActorType: audit.ActorUser, EventType: "machine.access_granted", ResourceType: "team", ResourceID: teamA, Metadata: map[string]any{"machine_id": machine}})
	write(ctx, audit.Event{ActorUserID: teamAdmin, ActorType: audit.ActorUser, EventType: "recording.replayed", ResourceType: "team", ResourceID: teamA, Metadata: map[string]any{"machine_id": machine}})
	write(ctx, audit.Event{ActorType: audit.ActorSystem, EventType: "config.lease_acquired", ResourceType: "config_repository", ResourceID: repo, Metadata: map[string]any{"machine_id": machine}})
	write(ctx, audit.Event{ActorUserID: op, ActorType: audit.ActorAdmin, EventType: "tunnel.paused", ResourceType: "tunnel", ResourceID: tunnel, Result: audit.ResultDenied, Targets: []audit.Target{{Type: "api_token", ID: "tok_secret"}}})

	svc := activity.New(store, config.Default().Business)
	actionsOf := func(account string, scope workspace.Scope, q activity.Query) []string {
		t.Helper()
		page, err := svc.List(ctx, account, scope, q)
		if err != nil {
			t.Fatalf("List(%s, %+v, %+v): %v", account, scope, q, err)
		}
		var out []string
		for _, e := range page.Items {
			out = append(out, e.Action)
		}
		return out
	}

	personal := workspace.Scope{ID: "personal"}
	scopeA := workspace.Scope{ID: teamA, TeamID: teamA}
	scopeB := workspace.Scope{ID: teamB, TeamID: teamB}

	// Personal workspace of owner sees none of Team A's events.
	if got := actionsOf(owner, personal, activity.Query{MachineID: machine}); len(got) != 0 {
		t.Fatalf("personal workspace saw team events: %v", got)
	}
	// Team B outsider sees none of Team A's events.
	if got := actionsOf(outsider, scopeB, activity.Query{MachineID: machine}); len(got) != 0 {
		t.Fatalf("team B saw team A events: %v", got)
	}
	// Team A regular member (machine owner without audit.read) must not gain team/recording/terminal-share events via OnlyOwn.
	memberSaw := actionsOf(owner, scopeA, activity.Query{MachineID: machine})
	for _, hidden := range []string{"terminal.shared", "machine.access_granted", "recording.replayed", "tunnel.paused"} {
		if slices.Contains(memberSaw, hidden) {
			t.Errorf("OnlyOwn member widened to see %s: %v", hidden, memberSaw)
		}
	}
	// Team A admin with audit.read filtered by machine_id gets all Team A machine events, and never the denied operator event.
	adminSaw := actionsOf(teamAdmin, scopeA, activity.Query{MachineID: machine})
	for _, want := range []string{"machine.renamed", "tunnel.resumed", "terminal.shared", "machine.access_granted", "recording.replayed"} {
		if !slices.Contains(adminSaw, want) {
			t.Errorf("team A admin filtered by machine missing %s (got %v)", want, adminSaw)
		}
	}
	if slices.Contains(adminSaw, "tunnel.paused") {
		t.Errorf("denied operator event leaked to team A admin: %v", adminSaw)
	}
	// Owner in personal workspace asking specifically for the background config event gets it by machine_id.
	if got := actionsOf(owner, personal, activity.Query{MachineID: machine, Action: "config.lease_acquired"}); !slices.Equal(got, []string{"config.lease_acquired"}) {
		t.Fatalf("config.lease_acquired by machine_id = %v", got)
	}
}
