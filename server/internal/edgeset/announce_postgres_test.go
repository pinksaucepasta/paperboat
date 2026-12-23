package edgeset

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
)

// An edge that starts, leaves or comes back moves the one number every machine's wait reads; nothing else does, so machines
// need not ask for their edges on a timer. A workspace's own server wakes that workspace's machines.
func TestServingEdgesAreAnnouncedWhenTheyChangeOnPostgres(t *testing.T) {
	f := newNearestFixture(t)
	node := f.node("announced")
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET public_ingress_ipv4='192.0.2.7',public_ingress_verified_at=now() WHERE id=$1`, node)
	f.exec(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,'Announced',true)`, region(node))
	f.exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$1,decode(md5($1)||md5($1),'hex'),decode(md5($1)||md5($1),'hex'),'fixture','managed','tunnel','global','global',$1,true)`, node)
	own := f.node("own")
	f.exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$1,decode(md5($1||'k')||md5($1||'kk'),'hex'),decode(md5($1||'h')||md5($1||'hh'),'hex'),'fixture','own','tunnel','account',$2,$1,true)`, own, f.account)
	f.exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'tunnel','self-hosted-only',ARRAY[$2]::text[])`, f.account, own)
	t.Cleanup(func() {
		for _, query := range []string{
			`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`,
			`DELETE FROM paperboat.selfhost_installations WHERE scope_id=$1`,
			`DELETE FROM paperboat.serving_edges WHERE scope_id=$1`,
			`DELETE FROM paperboat.workspace_edge_wakes WHERE scope_id=$1`,
		} {
			_, _ = f.db.SQL().ExecContext(f.ctx, query, f.account)
		}
		_, _ = f.db.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.selfhost_installations WHERE node_id=$1`, node)
		_, _ = f.db.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.operator_regions WHERE id=$1`, region(node))
	})
	hub := machineevents.NewHub(f.db.Pool(), nil)
	f.machine("m", map[string]int{}, "1 hour")
	machine := "edgenear_machine_m_" + f.stamp
	known, woken := int64(0), 0
	announce := func(what string, wantManaged, wantOwn bool) {
		t.Helper()
		if err := announceServing(f.ctx, f.db); err != nil {
			t.Fatal(err)
		}
		if _, err := DrainWakes(f.ctx, f.db); err != nil {
			t.Fatal(err)
		}
		changed, err := hub.Wait(f.ctx, machine, map[string]int64{machineevents.TopicEdges: known}, 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, moved := changed[machineevents.TopicEdges]; moved != wantManaged {
			t.Fatalf("%s: Paperboat's edges announced %v, want %v", what, moved, wantManaged)
		} else if moved {
			known = changed[machineevents.TopicEdges]
		}
		if n := f.wakes(machine); (n > woken) != wantOwn {
			t.Fatalf("%s: the workspace's machine woken %v, want %v", what, n > woken, wantOwn)
		} else {
			woken = n
		}
	}
	silent := func(id string) {
		f.exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()-interval '1 minute' WHERE id=$1`, id)
	}
	back := func(id string) {
		f.exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now() WHERE id=$1`, id)
	}
	announce("first look", true, true)
	announce("nothing changed", false, false)
	silent(node)
	silent(own)
	announce("both went silent", true, false)
	back(node)
	announce("Paperboat's edge came back", true, false)
	back(own)
	announce("the workspace's server came back", false, true)
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET process_epoch='epoch2' WHERE id=$1`, node)
	announce("a new process", true, false)
	announce("nothing changed again", false, false)
}
