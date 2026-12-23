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

// The edge answers "machine offline" for a temporary tunnel whose owner machine sleeps, so the snapshot lists exactly the
// active foreground tunnels of an offline, not removed, owner, or of an online owner whose carrier dropped (no
// live route on this edge yet before the 90 s offline mark); a served tunnel, a background one, an ended lease
// and a removed owner stay out (they keep their 502/404 answers).
func TestOfflineOwnersListOnlyActiveForegroundTunnelsWithAnOfflineOwner(t *testing.T) {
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
		return host
	}
	deadline := now.Add(time.Hour)
	want := lease("asleep", machines["asleep"], "foreground", "active", nil)
	wantLocal := lease("local", machines["asleep"], "local_lease", "active", nil)
	serving := lease("online", machines["online"], "foreground", "active", nil)
	// Online, but its carrier dropped (no live route on this edge): listed before the machine is marked offline.
	wantDropped := lease("dropped", machines["dropped"], "foreground", "active", nil)
	// The online owner's tunnel this edge serves (a live, observed route) stays out.
	exec(`INSERT INTO paperboat.endpoints(id,kind,account_id,agent_machine_id,access_mode,lifetime,tunnel_id) VALUES('lease_'||$1,'lease',$2,$3,'public','lease',$1)`, "prv_online_"+suffix, owner, machines["online"])
	exec(`INSERT INTO paperboat.endpoint_routes(id,endpoint_id,hostname,protocol) VALUES($1,$2,$3,'http')`, "prv_online_"+suffix, "lease_prv_online_"+suffix, serving)
	exec(`INSERT INTO paperboat.endpoint_edge_assignments(route_id,endpoint_id,edge_node_id,edge_process_epoch,carrier_session_id,observed_ready,observed_at) VALUES($1,$2,$3,'epoch','session_online',true,now())`, "prv_online_"+suffix, "lease_prv_online_"+suffix, node)
	lease("background", machines["asleep"], "local_lease", "active", &deadline)
	lease("stopped", machines["asleep"], "foreground", "stopped", nil)
	lease("revoked", machines["revoked"], "foreground", "active", nil)

	ws := strings.ReplaceAll(uuid.NewString(), "-", "")
	exec(`INSERT INTO paperboat.workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_"+ws, owner, ws+".example.test")
	exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_reference,certificate_state,caa_state,conflict_state,workspace_domain_id) VALUES($1,$2,$3,'rte_'||$3||'_default',$4,'exact','dns:test','edge.example.test','managed','cert_ref','ready','ready','clear',$5)`, "pd_off_"+suffix, owner, "prv_asleep_"+suffix, "custom-"+suffix+".example.test", "wsd_"+ws)
	wantCustom := "custom-" + suffix + ".example.test"
	got, err := offlineOwners(ctx, store, node)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, o := range got {
		if strings.Contains(o.Hostname, suffix) { // the shared test database may hold other tests' tunnels
			listed[o.Hostname] = true
		}
	}
	if len(listed) != 4 || !listed[want] || !listed[wantLocal] || !listed[wantCustom] || !listed[wantDropped] {
		t.Fatalf("offline owners = %v, want exactly %s, %s, %s and %s", got, want, wantLocal, wantCustom, wantDropped)
	}
}
