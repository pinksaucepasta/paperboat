package runtimeattachment

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
)

func TestReconcileFindsLiveLeasesByOwnerWithoutScanningRetainedLeasesPostgres(t *testing.T) {
	f := newAgentFixture(t, "reconcile_tunnel_index")
	// The other indexes on active leases cover every machine's; with other machines' active leases present, only the
	// per-owner index keeps this lookup independent of how many temporary tunnels the whole fleet has live.
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM user_machines WHERE id LIKE $1||'_o%'`, `DELETE FROM control_environments WHERE id LIKE $1||'_o%'`} {
			_, _ = f.database.SQL().ExecContext(f.ctx, q, f.prefix)
		}
	})
	for i := range 20 {
		machine, env := fmt.Sprintf("%s_o%02d", f.prefix, i), fmt.Sprintf("%s_o%02d", f.prefix, i)
		f.exec(t, `INSERT INTO control_environments(id,workspace_id,owner_user_id,desired_state) VALUES($1,$1,$2,'active')`, env, f.account)
		f.exec(t, `INSERT INTO user_machines (id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,public_identity_key,installation_generation,worker_generation,configured_capabilities) VALUES ($1,$2,$3,replace($1,'_','-'),'linux','amd64','/workspace','online','occupied',translate(rtrim(encode(sha256(convert_to($1,'UTF8')),'base64'),'='),'+/','-_'),1,1,ARRAY['terminal_host']::text[])`, machine, f.account, env)
		f.leases(t, machine, machine, 15)
	}
	// Ended leases stay for the history and outnumber the live ones of a busy machine.
	f.leases(t, f.machine, f.prefix+"_ended", 3000)
	f.exec(t, `UPDATE tunnel_leases SET end_reason='stopped' WHERE owner_machine_id=$1`, f.machine)
	f.leases(t, f.machine, f.prefix+"_live", 3)
	f.exec(t, `ANALYZE tunnel_leases`)
	tx, err := f.database.SQL().BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// A tiny fixture is legitimately cheaper to scan; discourage that so the plan shows which index exists.
	if _, err := tx.ExecContext(f.ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.QueryContext(f.ctx, "EXPLAIN (COSTS OFF) "+endpoints.LiveLeasesByOwner, f.machine)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.String(), "tunnel_leases_owner") {
		t.Fatalf("live lease lookup does not use the per-owner index:\n%s", plan.String())
	}
}
