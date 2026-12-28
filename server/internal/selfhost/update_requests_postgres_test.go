package selfhost

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/nodemetrics"
)

// Pressing Update records one request per node; the node picks it up at its check-in with its own runtime
// credential, reports each step, and a finished request can be replaced by the next. Another account cannot
// press it, another node cannot report on it, and a finished request cannot be reopened by a late report.
func TestSelfhostUpdateRequestOnPostgres(t *testing.T) {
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
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	stamp := randomIdentity()
	owner, other, node, installation := "upd_owner_"+stamp, "upd_other_"+stamp, "upd_node_"+stamp, "upd_inst_"+stamp
	credential := strings.Repeat("c", 40) + stamp
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	for _, actor := range []string{owner, other} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$2,'active')`, actor, actor+"@example.test")
	}
	t.Cleanup(func() {
		cleanup := context.Background()
		for _, q := range []string{`DELETE FROM paperboat.announcements WHERE created_by='system' AND idempotency_key LIKE '%'||$1||'%'`, `DELETE FROM paperboat.node_capacity WHERE node_id=$1`, `DELETE FROM paperboat.selfhost_update_requests WHERE node_id=$1`, `DELETE FROM paperboat.selfhost_installations WHERE node_id=$1`, `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`} {
			if _, err := store.SQL().ExecContext(cleanup, q, node); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
		if _, err := store.SQL().ExecContext(cleanup, `DELETE FROM paperboat.users WHERE id IN ($1,$2)`, owner, other); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,endpoint_host)
VALUES($1,'default','1.0','epoch','ready',true,now(),'fsn1',$1,ARRAY['relay'],ARRAY['derp_quic'],0,now(),now()+interval '1 hour','relay.example.test')`, node)
	hash := sha256.Sum256([]byte(credential))
	exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$2,decode(md5($1||'k')||md5($1||'kk'),'hex'),$3,'fixture','Relay','relay','account',$4,$1,true)`, installation, node, hash[:], owner)
	service := New(store, "selfhost-update-test-encryption-key-32-by")

	if _, err := service.RequestUpdate(ctx, other, installation, false, "2026.11.18.1"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("another account pressed Update: %v", err)
	}
	first, err := service.RequestUpdate(ctx, owner, installation, false, "2026.11.18.1")
	if err != nil || first.State != "requested" || first.TargetVersion != "2026.11.18.1" {
		t.Fatalf("request = %+v, %v", first, err)
	}
	if _, err := service.RequestUpdate(ctx, owner, installation, false, "2026.11.18.1"); !errors.Is(err, ErrUpdateRunning) {
		t.Fatalf("second request while running = %v", err)
	}
	if _, err := service.UpdateCheck(ctx, strings.Repeat("x", 40), nil); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("check with another credential = %v", err)
	}
	// Usage is kept only for a machine Paperboat runs, and usage out of bounds never holds back an update.
	usage := func() (memory int) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(max((usage->>'memory')::int),-1) FROM paperboat.managed_host_usage WHERE node_id=$1`, node).Scan(&memory); err != nil {
			t.Fatal(err)
		}
		return memory
	}
	for _, step := range []struct {
		scope        string
		memory, want int
	}{{"account", 40, -1}, {"global", 41, 41}, {"global", 42, 42}, {"global", 101, 42}} {
		exec(`UPDATE paperboat.selfhost_installations SET scope_kind=$2 WHERE node_id=$1`, node, step.scope)
		if pending, err := service.UpdateCheck(ctx, credential, &nodemetrics.HostUsage{Memory: step.memory}); err != nil || pending.Update == nil {
			t.Fatalf("check with usage %+v = %+v, %v", step, pending, err)
		}
		if got := usage(); got != step.want {
			t.Fatalf("usage after %+v = %d", step, got)
		}
	}
	exec(`UPDATE paperboat.selfhost_installations SET scope_kind='account' WHERE node_id=$1`, node)
	pending, err := service.UpdateCheck(ctx, credential, nil)
	if err != nil || pending.Update == nil || pending.Update.ID != first.ID || pending.Run != nil {
		t.Fatalf("check = %+v, %v", pending, err)
	}
	if err := service.UpdateReport(ctx, credential, first.ID, "downloading", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := service.UpdateReport(ctx, credential, first.ID, "bogus", "", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown step = %v", err)
	}
	if err := service.UpdateReport(ctx, credential, first.ID, "rolled_back", "health check failed: relay not ready in 120s", "support_ref_1"); err != nil {
		t.Fatal(err)
	}
	if err := service.UpdateReport(ctx, credential, first.ID, "succeeded", "", ""); !errors.Is(err, ErrUpdateNotRunning) {
		t.Fatalf("late report reopened a finished update: %v", err)
	}
	if pending, err := service.UpdateCheck(ctx, credential, nil); err != nil || pending.Update != nil {
		t.Fatalf("finished update still pending: %+v, %v", pending, err)
	}
	list, err := service.ListScopedInventory(ctx, owner, Scope{Kind: "account", ID: owner}, false, InventoryOptions{})
	if err != nil || len(list.Installations) != 1 || list.Installations[0].Update == nil || list.Installations[0].Update.State != "rolled_back" ||
		list.Installations[0].Update.SupportReference != "support_ref_1" || !strings.Contains(list.Installations[0].Update.Detail, "health check failed") {
		t.Fatalf("inventory = %+v, %v", list.Installations, err)
	}
	if again, err := service.RequestUpdate(ctx, owner, installation, false, "2026.11.18.2"); err != nil || again.ID == first.ID || again.State != "requested" {
		t.Fatalf("request after a finished one = %+v, %v", again, err)
	}

	// The owner's bell: the rolled-back update (with why and the reference), then, once, that the node is outdated.
	notices := func() (out []string) {
		rows, err := store.SQL().QueryContext(ctx, `SELECT title||' | '||body FROM paperboat.announcements WHERE created_by='system' AND kind='notice' AND audience_kind='user' AND audience_value=$1 ORDER BY seq`, owner)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		return out
	}
	if got := notices(); len(got) != 1 || !strings.HasPrefix(got[0], "Update failed: Relay") || !strings.Contains(got[0], "support_ref_1") || !strings.Contains(got[0], "rolled back") {
		t.Fatalf("bell after the rollback = %q", got)
	}
	exec(`INSERT INTO paperboat.node_capacity(node_id,role,process_epoch,version,reported_at) VALUES($1,'relay','epoch','2026.11.16.2',now())`, node)
	state := func(_ context.Context, component, version string) (string, string) {
		if component != "relay" || version != "2026.11.16.2" {
			t.Errorf("state asked for %s %s", component, version)
		}
		return "2026.11.18.2", ""
	}
	for range 2 {
		if err := service.NotifyNodeUpdates(ctx, state); err != nil {
			t.Fatal(err)
		}
	}
	if got := notices(); len(got) != 2 || !strings.HasPrefix(got[1], "Update available: Relay") || !strings.Contains(got[1], "2026.11.18.2") {
		t.Fatalf("bell after the outdated check (twice) = %q", got)
	}
}

func TestTeamNodeUpdateNoticeReachesOwnersAndAdminsOnce(t *testing.T) {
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
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	stamp := randomIdentity()
	team, node, installation := "upd_team_"+stamp, "upd_node_"+stamp, "upd_inst_"+stamp
	ids := []string{"upd_owner_" + stamp, "upd_admin_" + stamp, "upd_billing_" + stamp, "upd_member_" + stamp, "upd_suspended_" + stamp, "upd_removed_" + stamp}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	for i, id := range ids {
		status := "active"
		if i == 4 {
			status = "suspended"
		}
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test',$2)`, id, status)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, ids[0])
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES
($1,$2,1,'member',true),($1,$3,1,'admin',true),($1,$4,1,'billing',true),($1,$5,1,'member',true),($1,$6,1,'admin',true),($1,$7,1,'admin',false)`,
		team, ids[0], ids[1], ids[2], ids[3], ids[4], ids[5])
	t.Cleanup(func() {
		bg := context.Background()
		for _, q := range []string{
			`DELETE FROM paperboat.announcements WHERE created_by='system' AND (
 starts_with(idempotency_key,'node-update-available:'||$1||':') OR starts_with(idempotency_key,'node-update-required:'||$1||':'))`,
			`DELETE FROM paperboat.node_capacity WHERE node_id=$1`,
			`DELETE FROM paperboat.selfhost_installations WHERE node_id=$1`,
			`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`,
		} {
			if _, err := store.SQL().ExecContext(bg, q, node); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.team_members WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=ANY($1::text[])`, ids)
	})
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,endpoint_host)
VALUES($1,'default','1.0','epoch','ready',true,now(),'fsn1',$1,ARRAY['relay'],ARRAY['derp_quic'],0,now(),now()+interval '1 hour','relay.example.test')`, node)
	exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
VALUES($1,$2,decode(md5($1||'k')||md5($1||'kk'),'hex'),decode(md5($1||'h')||md5($1||'hh'),'hex'),'fixture','Relay','relay','team',$3,$1,true)`, installation, node, team)
	exec(`INSERT INTO paperboat.node_capacity(node_id,role,process_epoch,version,reported_at) VALUES($1,'relay','epoch','2026.12.1',now())`, node)
	service := New(store, "selfhost-update-test-encryption-key-32-by")
	state := func(_ context.Context, component, version string) (string, string) {
		if component != "relay" || version != "2026.12.1" {
			t.Errorf("state asked for %s %s", component, version)
		}
		return "2026.12.2", ""
	}
	for range 2 {
		if err := service.NotifyNodeUpdates(ctx, state); err != nil {
			t.Fatal(err)
		}
	}
	required := func(_ context.Context, component, version string) (string, string) {
		if component != "relay" || version != "2026.12.1" {
			t.Errorf("required state asked for %s %s", component, version)
		}
		return "", "Upgrade this relay to 2026.12.2 before the next update."
	}
	for range 2 {
		if err := service.NotifyNodeUpdates(ctx, required); err != nil {
			t.Fatal(err)
		}
	}
	for account, want := range map[string]int{ids[0]: 2, ids[1]: 2, ids[2]: 0, ids[3]: 0, ids[4]: 0, ids[5]: 0} {
		var got int
		if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.announcements WHERE created_by='system' AND audience_kind='user' AND audience_value=$1 AND idempotency_key IN (
'node-update-available:'||$2||':relay:2026.12.2:'||$1,'node-update-required:'||$2||':relay:2026.12.1:'||$1)`, account, node).Scan(&got); err != nil || got != want {
			t.Errorf("node update notices for %s = %d, want %d (err %v)", account, got, want, err)
		}
	}
}
