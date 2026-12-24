package controlplane

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// The edge answers "machine offline" for a temporary tunnel whose machine sleeps, until its lease ends: the offline list
// names every live temporary tunnel (foreground or background, its custom domain too) of an offline, not removed, machine,
// or of an online one whose carriers all ended after being ready; a served tunnel, a machine's own name, an ended lease
// and a removed machine stay out.
func TestOfflineTunnelsListTemporaryTunnelsOfASleepingMachine(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	owner, node := "user_off_"+suffix, "edge_off_"+suffix
	now := time.Now().UTC().Truncate(time.Microsecond)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	machines := map[string]string{"asleep": "off_asleep_" + suffix, "online": "off_online_" + suffix, "revoked": "off_revoked_" + suffix, "dropped": "off_dropped_" + suffix}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = store.SQL().ExecContext(cleanup, `DELETE FROM paperboat.tunnels WHERE account_id=$1`, owner)
		_, _ = store.SQL().ExecContext(cleanup, `DELETE FROM paperboat.user_machines WHERE user_id=$1`, owner)
		_, _ = store.SQL().ExecContext(cleanup, `DELETE FROM paperboat.users WHERE id=$1`, owner)
		_, _ = store.SQL().ExecContext(cleanup, `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, node)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,'owner@test.invalid',false,'active')`, owner)
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,public_ingress_verified_at) VALUES($1,'default','1.0','epoch','ready',true,now(),'region','domain-'||$1,ARRAY['edge']::text[],ARRAY['http3','http2'],0,now(),now()+interval '1 hour',now())`, node)
	for name, id := range machines {
		state, online := "offline", false
		if name == "online" || name == "dropped" {
			state, online = "online", true
		}
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,online,seat_state) VALUES($1,$2,$3,$6,'linux','amd64','/workspace',$4,$5,'occupied')`, id, owner, "env_"+id, state, online, strings.ReplaceAll(id, "_", "-"))
	}
	exec(`UPDATE paperboat.user_machines SET revoked_at=$2 WHERE id=$1`, machines["revoked"], now)
	lease := func(name, machine, kind, terminal string, userDeadline *time.Time) string {
		host := name + "-" + suffix + ".tunnels.example.test"
		l := testutil.LeasedTunnel{ID: "prv_" + name + "_" + suffix, Host: host, Account: owner, Machine: machine, SessionKind: kind, Ready: true, Created: now.Add(-2 * time.Hour)}
		if terminal != "active" {
			l.EndReason = terminal
		}
		if userDeadline != nil {
			l.Expires = *userDeadline
		}
		l.Insert(t, store.SQL())
		exec(`INSERT INTO paperboat.endpoints(id,kind,account_id,agent_machine_id,access_mode,lifetime,tunnel_id) VALUES($1,'tunnel',$2,$3,'public','persistent',$1)`, l.ID, owner, machine)
		return host
	}
	deadline := now.Add(time.Hour)
	want := lease("asleep", machines["asleep"], "foreground", "active", nil)
	wantLocal := lease("local", machines["asleep"], "local_lease", "active", nil)
	lease("online", machines["online"], "foreground", "active", nil)
	// Online, but its carrier ended after being ready: listed before the machine is marked offline.
	wantDropped := lease("dropped", machines["dropped"], "foreground", "active", nil)
	// Each online machine's carrier: one still ready (served), one ended after it was ready.
	for _, c := range []struct {
		name  string
		ready bool
	}{{"online", true}, {"dropped", false}} {
		carrier, id := "crt_off_"+c.name+"_"+suffix, machines[c.name]
		exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id,desired_state) VALUES($1,$1,$2,'active')`, "env_"+id, owner)
		exec(`INSERT INTO paperboat.control_routes(id,environment_id,kind,public_host,target_host,target_port) VALUES($1,$2,'runtime_https_wss',$1||'.runtime.example.test','127.0.0.1',38080)`, carrier, "env_"+id)
		exec(`INSERT INTO paperboat.runtime_carrier_attachments(route_id,machine_id,account_id,installation_generation,worker_generation,process_id,generation,edge_node_id,edge_process_epoch,public_identity_key,route_revision,session_id,lease_session_id,admission,expires_at,active,ready,ever_ready)
VALUES($1,$2,$3,1,1,'process_off',1,$4,'epoch',$5,1,$6,$6,'{}',now()+interval '1 hour',true,$7,true)`, carrier, id, owner, node, "pk_test_"+strings.Repeat("a", 43), testutil.CarrierSessionID(carrier), c.ready)
		t.Cleanup(func() {
			_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_routes WHERE id=$1`, carrier)
			_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_environments WHERE id=$1`, "env_"+id)
		})
	}
	wantBackground := lease("background", machines["asleep"], "local_lease", "active", &deadline)
	lease("stopped", machines["asleep"], "foreground", "stopped", nil)
	lease("revoked", machines["revoked"], "foreground", "active", nil)

	ws := strings.ReplaceAll(uuid.NewString(), "-", "")
	exec(`INSERT INTO paperboat.workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_"+ws, owner, ws+".example.test")
	exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_reference,certificate_expires_at,certificate_state,caa_state,conflict_state,workspace_domain_id) VALUES($1,$2,$3,'rte_'||$3||'_default',$4,'exact','dns:test','edge.example.test','managed','cert_ref',now()+interval '60 days','ready','ready','clear',$5)`, "pd_off_"+suffix, owner, "prv_asleep_"+suffix, "custom-"+suffix+".example.test", "wsd_"+ws)
	wantCustom := "custom-" + suffix + ".example.test"
	got, err := offlineTunnels(ctx, store, node)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, o := range got {
		if strings.Contains(o.Hostname, suffix) { // the shared test database may hold other tests' tunnels
			listed[o.Hostname] = true
		}
	}
	if len(listed) != 5 || !listed[want] || !listed[wantLocal] || !listed[wantCustom] || !listed[wantDropped] || !listed[wantBackground] {
		t.Fatalf("offline tunnels = %v, want exactly %s, %s, %s, %s and %s", got, want, wantLocal, wantCustom, wantDropped, wantBackground)
	}
}
