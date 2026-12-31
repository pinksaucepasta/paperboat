package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit/audittest"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// The operator's audit log under every filter and an account's addresses say the same
// before and after the events are packed.
func TestOperatorAuditReadsReachPackedEvents(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := t.Context()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	exec := func(query string) {
		t.Helper()
		if _, err := store.SQL().ExecContext(context.Background(), query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`TRUNCATE audit_events,audit_chunks`)
	defer exec(`TRUNCATE audit_events,audit_chunks`)
	exec(`INSERT INTO users(id,workos_subject,primary_email,display_name,status) VALUES('po_1','po_1','po_1@example.test','Maya','active'),('po_2','po_2','po_2@example.test','','active') ON CONFLICT DO NOTHING`)
	audittest.Log{Workspaces: []string{"team:a", "team:b", "personal:po_1", ""}, Accounts: []string{"po_1", "po_2"}, Events: 1500, Days: 100}.Seed(t, store)
	// The request that wrote an event is in its metadata, or in its own column.
	exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,client_ip,created_at,request_id,metadata)
 SELECT 'login_'||g,'po_1','user',(ARRAY['user.signed_in','cli.approved'])[1+g%2],'user','po_1','198.51.100.'||g%30,now()-g*interval '1 day',
 CASE WHEN g%2=1 THEN 'request_'||g END,CASE WHEN g%2=0 THEN jsonb_build_object('request_id','request_'||g) ELSE '{}'::jsonb END FROM generate_series(1,90) g`)
	day := func(n int) string {
		return time.Now().Add(-time.Duration(n) * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	since, until := day(60), day(12)
	read := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			clear(out)
			for _, filter := range []url.Values{{}, {"by": {"staff"}}, {"by": {"staff"}, "about": {audittest.Machine(2)}}, {"actor": {"po_1"}}, {"actor": {"PO_2@example.test"}}, {"actor": {audittest.Token(1)}},
				{"action": {"tunnel.started"}}, {"action": {"machine,tunnel.paused"}}, {"about": {audittest.Machine(2)}}, {"about": {"po_1"}, "result": {"denied"}},
				{"about": {"request_7"}}, {"about": {"request_60"}}, {"about": {"tunnel.started"}},
				{"since": {since}, "until": {until}}, {"until": {until}, "actor": {"po_2"}}, {"actor": {"none"}}} {
				for after, page := "", 0; page == 0 || after != "" && page < 40; page++ {
					got, err := readAudit(ctx, tx, filter.Encode(), after, 90)
					if err != nil {
						return err
					}
					if page == 0 && filter.Get("actor") != "none" && len(got.Items) == 0 {
						t.Fatalf("%s finds nothing", filter.Encode())
					}
					raw, _ := json.Marshal(got)
					out[filter.Encode()+" after "+after] = string(raw)
					after = got.NextCursor
				}
			}
			named, err := readAudit(ctx, tx, "action=user.signed_in&about=maya", "", 1)
			if err != nil {
				return err
			}
			if len(named.Items) != 1 || named.Items[0].Actor.DisplayName != "Maya" || named.Items[0].Target.DisplayName != "Maya" || named.Items[0].Target.Name != "po_1@example.test" {
				t.Fatalf("a person is not found and shown by name: %+v", named.Items)
			}
			got, err := readAccountIPs(ctx, tx, "po_1")
			raw, _ := json.Marshal(got)
			out["addresses"] = string(raw)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := read()
	audittest.PackAll(t, store)
	var rows, chunks int
	if err := store.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM audit_events),(SELECT count(*) FROM audit_chunks)`).Scan(&rows, &chunks); err != nil || rows > 1500 || chunks < 5 {
		t.Fatalf("%d rows and %d chunks (%v): the events were not packed", rows, chunks, err)
	}
	got := read()
	if len(got) != len(want) {
		t.Fatalf("%d pages, want %d", len(got), len(want))
	}
	for name := range want {
		if got[name] != want[name] {
			t.Errorf("%s differs once packed:\n%.400s\nwant\n%.400s", name, got[name], want[name])
		}
	}
}

func TestOperatorAuditResolvesTargetNamesOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := t.Context()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	x := fmt.Sprint(time.Now().UnixNano())
	uid, goneUID, teamID, machineID, regionID, opID, cliID, webID := "usr_an_"+x, "usr_gone_"+x, "team_an_"+x, "host_an_"+x, "reg_an_"+x, "op_an_"+x, "session_cli_"+x, "session_web_"+x
	tunnelID, nodeID, mainID, tokenID := "tun_an_"+x, "node_an_"+x, "main_an_"+x, "apitok_an_"+x
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(context.Background(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		for _, q := range []string{
			`DELETE FROM audit_events WHERE id LIKE 'aud_an_'||$1||'_%'`,
			`DELETE FROM cli_client_sessions WHERE id=$1`,
			`DELETE FROM sessions WHERE id=$1`,
			`DELETE FROM tunnels WHERE id=$1`,
			`DELETE FROM control_tunnel_nodes WHERE id=$1`,
			`DELETE FROM installation_machines WHERE machine_id=$1`,
			`DELETE FROM api_tokens WHERE id=$1`,
			`DELETE FROM user_machines WHERE id=$1`,
			`DELETE FROM teams WHERE team_id=$1`,
			`DELETE FROM operator_regions WHERE id=$1`,
			`DELETE FROM operator_accounts WHERE id=$1`,
			`DELETE FROM users WHERE id=ANY($1::text[])`,
		} {
			var arg any = x
			switch {
			case q == `DELETE FROM cli_client_sessions WHERE id=$1`:
				arg = cliID
			case q == `DELETE FROM sessions WHERE id=$1`:
				arg = webID
			case q == `DELETE FROM tunnels WHERE id=$1`:
				arg = tunnelID
			case q == `DELETE FROM control_tunnel_nodes WHERE id=$1`:
				arg = nodeID
			case q == `DELETE FROM installation_machines WHERE machine_id=$1`:
				arg = mainID
			case q == `DELETE FROM api_tokens WHERE id=$1`:
				arg = tokenID
			case q == `DELETE FROM user_machines WHERE id=$1`:
				arg = machineID
			case q == `DELETE FROM teams WHERE team_id=$1`:
				arg = teamID
			case q == `DELETE FROM operator_regions WHERE id=$1`:
				arg = regionID
			case q == `DELETE FROM operator_accounts WHERE id=$1`:
				arg = opID
			case q == `DELETE FROM users WHERE id=ANY($1::text[])`:
				arg = []string{uid, goneUID}
			}
			_, _ = store.SQL().ExecContext(context.Background(), q, arg)
		}
	}()
	exec(`INSERT INTO users(id,workos_subject,primary_email,display_name,status) VALUES($1,$1,$1||'@example.test','Selfhost Admin','active'),($2,'deleted:'||$2,'deleted:'||$2,'','deleted')`, uid, goneUID)
	exec(`INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Northwind Ops')`, teamID, uid)
	exec(`INSERT INTO user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,alias,online,last_seen_at,reporter_version) VALUES($1,$2,$1,'linux','amd64','/w','online','occupied','prod-box-01',true,now(),'2026.12.26.1')`, machineID, uid)
	exec(`INSERT INTO operator_regions(id,display_name) VALUES($1,'Frankfurt')`, regionID)
	exec(`INSERT INTO operator_accounts(id,email,password_hash,status,role,display_name) VALUES($1,$1||'@example.test','unused','active','admin','Ops Lead')`, opID)
	exec(`INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'pb','laptop','cli','linux','{}','active',now(),now())`, cliID, uid)
	exec(`INSERT INTO sessions(id,user_id,session_hash,csrf_hash,expires_at) VALUES($1,$2,'h_'||$1,'c',now()+interval '1 day')`, webID, uid)
	exec(`INSERT INTO tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,'Shop demo','endpoint_'||gen_random_uuid(),'https://shop-demo.example.test',$3,$2)`, tunnelID, uid, machineID)
	exec(`INSERT INTO control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host) VALUES($1,'default','1','e1','fra-1.example.test')`, nodeID)
	exec(`INSERT INTO installation_machines(machine_id,name,parts,public_key) VALUES($1,'control-1',ARRAY['server'],decode(repeat('01',32),'hex'))`, mainID)
	exec(`INSERT INTO api_tokens(id,account_id,name,secret_hash,expires_at) VALUES($1,$2,'CI deploy',decode(repeat('02',32),'hex'),now()+interval '1 day')`, tokenID, uid)
	rows := []struct{ id, actor, actorType, event, resType, resID, targets string }{
		{"cli", uid, "user", "cli.approved", "client_session", cliID, `[]`},
		{"web", uid, "user", "cli.signed_out", "client_session", webID, `[]`},
		{"deleted", opID, "admin", "account.banned", "user", goneUID, `[]`},
		{"inbox", uid, "user", "inbox.changed", "personal_inbox", uid, `[]`},
		{"mfa", opID, "admin", "operator.authenticator_added", "operator_mfa", opID, `[]`},
		{"ssh", uid, "user", "ssh.port_changed", "machine_ssh_target", machineID, `[]`},
		{"tunnel", uid, "user", "tunnel.paused", "tunnel", tunnelID, `[{"type":"edge_node","id":"` + nodeID + `"},{"type":"main_server","id":"` + mainID + `"},{"type":"api_token","id":"` + tokenID + `"}]`},
		{"team", opID, "admin", "team.banned", "team", teamID, `[{"type":"user_machine","id":"` + machineID + `"},{"type":"region","id":"` + regionID + `"},{"type":"operator","id":"` + opID + `"}]`},
		{"ws", opID, "admin", "plan.changed", "billing_workspace", "team:" + teamID, `[]`},
		{"missing", uid, "user", "cli.signed_out", "client_session", "session_gone_" + x, `[]`},
	}
	for i, r := range rows {
		exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,targets,client_ip,created_at) VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,'203.0.113.1',now()-$8*interval '1 second')`,
			"aud_an_"+x+"_"+r.id, r.actor, r.actorType, r.event, r.resType, r.resID, r.targets, i)
	}
	since := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		page, err := readAudit(ctx, tx, "since="+since, "", 50)
		if err != nil {
			return err
		}
		seen := 0
		for _, e := range page.Items {
			switch e.ID {
			case "aud_an_" + x + "_cli":
				t.Errorf("unfiltered read included automatic event %s", e.ID)
			case "aud_an_" + x + "_web":
				seen++
				if e.Target.Kind != "user" || e.Target.ID != uid || e.Target.DisplayName != "Selfhost Admin" || e.Target.Name != uid+"@example.test" {
					t.Errorf("%s session target = %+v", e.ID, e.Target)
				}
			case "aud_an_" + x + "_deleted":
				seen++
				if e.Target.DisplayName != "Deleted user" || e.Target.Name != "" {
					t.Errorf("deleted user target = %+v", e.Target)
				}
			case "aud_an_" + x + "_inbox":
				seen++
				if e.Target.DisplayName != "Selfhost Admin" || e.Target.Name != uid+"@example.test" {
					t.Errorf("personal_inbox target = %+v", e.Target)
				}
			case "aud_an_" + x + "_mfa":
				seen++
				if e.Target.DisplayName != "Ops Lead" || e.Target.Name != opID+"@example.test" {
					t.Errorf("operator_mfa target = %+v", e.Target)
				}
			case "aud_an_" + x + "_ssh":
				seen++
				if e.Target.Kind != "machine" || e.Target.Name != "prod-box-01" {
					t.Errorf("machine_ssh_target = %+v", e.Target)
				}
			case "aud_an_" + x + "_tunnel":
				seen++
				if e.Target.Name != "Shop demo" || len(e.Targets) != 4 ||
					e.Targets[0].Name != "fra-1.example.test" || e.Targets[1].Name != "control-1" || e.Targets[2].Name != "CI deploy" ||
					e.Targets[3].Kind != "machine" || e.Targets[3].ID != machineID || e.Targets[3].Name != "prod-box-01" {
					t.Errorf("tunnel event = %+v / %+v", e.Target, e.Targets)
				}
			case "aud_an_" + x + "_team":
				seen++
				if e.Actor.DisplayName != "Ops Lead" || e.Actor.Email != opID+"@example.test" {
					t.Errorf("operator actor = %+v", e.Actor)
				}
				if e.Target.Name != "Northwind Ops" {
					t.Errorf("team target = %+v", e.Target)
				}
				if len(e.Targets) != 3 || e.Targets[0].Kind != "machine" || e.Targets[0].Name != "prod-box-01" ||
					e.Targets[1].Name != "Frankfurt" || e.Targets[2].DisplayName != "Ops Lead" || e.Targets[2].Name != opID+"@example.test" {
					t.Errorf("extra targets = %+v", e.Targets)
				}
			case "aud_an_" + x + "_ws":
				seen++
				if e.Target.Name != "Northwind Ops" {
					t.Errorf("billing_workspace team target = %+v", e.Target)
				}
			case "aud_an_" + x + "_missing":
				seen++
				if e.Target.ID != "session_gone_"+x || e.Target.Name != "" || e.Target.DisplayName != "" {
					t.Errorf("unresolved session target = %+v", e.Target)
				}
			}
		}
		if seen != len(rows)-1 {
			t.Errorf("saw %d of %d non-automatic audit rows", seen, len(rows)-1)
		}
		cliPage, err := readAudit(ctx, tx, "action=cli.approved&since="+since, "", 50)
		if err != nil {
			return err
		}
		cliSeen := 0
		for _, e := range cliPage.Items {
			if e.ID == "aud_an_"+x+"_cli" {
				cliSeen++
				if e.Target.Kind != "user" || e.Target.ID != uid || e.Target.DisplayName != "Selfhost Admin" || e.Target.Name != uid+"@example.test" {
					t.Errorf("%s session target = %+v", e.ID, e.Target)
				}
			}
		}
		if cliSeen != 1 {
			t.Errorf("action=cli.approved saw %d rows for %s, want 1", cliSeen, "aud_an_"+x+"_cli")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
