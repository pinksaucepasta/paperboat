package runtimeattachment

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// Migration 849: taking somebody's access away answers the held tunnel change request of an edge at once, naming the
// tunnel's route, for a temporary and for a lasting tunnel. A public tunnel is open to anyone, so a member leaving or a
// machine being removed does not name it.
func TestTakingAccessAwayWakesTheEdgesHeldTunnelChangesPostgres(t *testing.T) {
	f := newAgentFixture(t, "takenaway")
	ctx := f.ctx
	hub := machineevents.NewHub(f.database.Pool(), f.database.Direct())
	f.service.Events = hub
	listening, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for listening.Err() == nil {
			_ = hub.ListenFor(listening, time.Minute)
		}
	}()
	defer func() { stop(); <-stopped }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		var listeners int
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND query='LISTEN machine_events'`).Scan(&listeners); err == nil && listeners > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the LISTEN session never attached")
		}
	}

	team, member, other := f.prefix+"_team", f.prefix+"_member", f.prefix+"_other"
	f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, member)
	f.exec(t, `INSERT INTO teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, f.account)
	f.exec(t, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, f.account, member)
	f.exec(t, `INSERT INTO user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$1,'linux','amd64','/workspace','online','occupied',true,1)`, other, f.account)
	t.Cleanup(func() {
		for _, step := range [][2]string{
			{`DROP TRIGGER takenaway_marks ON endpoint_edge_assignments`, ""},
			{`DROP FUNCTION takenaway_mark()`, ""},
			{`DROP TABLE takenaway_marks`, ""},
			{`DELETE FROM user_machines WHERE id=$1`, other},
			{`DELETE FROM team_resource_bindings WHERE team_id=$1`, team},
			{`DELETE FROM team_members WHERE team_id=$1`, team},
			{`DELETE FROM teams WHERE team_id=$1`, team},
			{`DELETE FROM users WHERE id=$1`, member},
		} {
			var args []any
			if step[1] != "" {
				args = append(args, step[1])
			}
			_, _ = f.database.SQL().ExecContext(context.Background(), step[0], args...)
		}
	})

	// Every time an assignment is marked changed, so one statement that takes several things away is seen to mark once.
	f.exec(t, `CREATE TABLE takenaway_marks(route_id text, edge_node_id text)`)
	f.exec(t, `CREATE FUNCTION takenaway_mark() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO takenaway_marks VALUES(NEW.route_id,NEW.edge_node_id); RETURN NULL; END $$`)
	f.exec(t, `CREATE TRIGGER takenaway_marks AFTER UPDATE OF changed_at ON endpoint_edge_assignments FOR EACH ROW EXECUTE FUNCTION takenaway_mark()`)

	teamID := team // "" makes a tunnel of the account itself
	tunnel := func(name, access string, lasting bool) testutil.LeasedTunnel {
		l := testutil.LeasedTunnel{ID: f.prefix + "_" + name, Host: strings.ReplaceAll(f.prefix+"-"+name, "_", "-") + ".tunnel.example.test", Team: teamID, AccessMode: access}
		f.leaseRows(t, &l)
		if lasting { // making a tunnel lasting deletes its lease and nothing else
			f.exec(t, `DELETE FROM tunnel_leases WHERE tunnel_id=$1`, l.ID)
		}
		return l
	}
	temporary, lasting, public := tunnel("temporary", "team", false), tunnel("lasting", "team", true), tunnel("public", "public", true)

	teamID = ""
	shared := tunnel("shared", "private", true)
	f.exec(t, `INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'tunnel',$2,$3,true)`, team, shared.ID, f.account)

	both := []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityTunnelEndpoints}
	if _, err := f.service.PullSince(ctx, f.edge, both, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.PullSince(ctx, f.backupEdge, both, ""); err != nil {
		t.Fatal(err)
	}
	request := f.request
	request.Capabilities = both
	if a, err := f.service.Attach(ctx, f.proof, request); err != nil || !a.TunnelEndpointsServed {
		t.Fatalf("attach: tunnels served=%v %v", a.TunnelEndpointsServed, err)
	}
	if err := f.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return endpoints.SyncAgentTunnelsTx(ctx, tx, f.machine)
	}); err != nil {
		t.Fatal(err)
	}

	// wakes holds the edge's request, takes the access away and wants the answer within 2 s naming exactly these routes.
	wakes := func(what, change string, id string, routes ...string) {
		t.Helper()
		f.exec(t, `UPDATE endpoint_edge_assignments SET changed_at=now()-interval '1 minute' WHERE edge_node_id IN ($1,$2)`, f.node, f.backupNode)
		first, err := f.service.TunnelChanges(ctx, f.edge, both, "", 0)
		if err != nil || !first.Everything {
			t.Fatalf("%s: first answer = %+v, %v", what, first, err)
		}
		type result struct {
			answer runtimewire.TunnelChanges
			err    error
		}
		held := make(chan result, 1)
		go func() {
			answer, err := f.service.TunnelChanges(ctx, f.edge, both, first.Cursor, 10*time.Second)
			held <- result{answer, err}
		}()
		for deadline := time.Now().Add(5 * time.Second); !hub.Watching(EdgeEventKey(f.node)); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the held request never subscribed", what)
			}
		}
		select {
		case r := <-held:
			t.Fatalf("%s: answered before anything changed: %+v, %v", what, r.answer, r.err)
		case <-time.After(200 * time.Millisecond):
		}
		f.exec(t, `TRUNCATE takenaway_marks`)
		f.exec(t, change, id)
		select {
		case r := <-held:
			slices.Sort(routes)
			if r.err != nil || r.answer.Everything || !slices.Equal(r.answer.RouteIDs, routes) {
				t.Fatalf("%s: answer = %+v, %v; want routes %v", what, r.answer, r.err, routes)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: the held request was not answered within 2 s", what)
		}
		var marks, assignments int
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*), count(DISTINCT (route_id,edge_node_id)) FROM takenaway_marks`).Scan(&marks, &assignments); err != nil || marks != assignments {
			t.Fatalf("%s: %d marks of %d assignments, %v", what, marks, assignments, err)
		}
	}

	for _, l := range []testutil.LeasedTunnel{temporary, lasting} {
		f.exec(t, `INSERT INTO browser_viewer_policies(resource_kind,resource_id,route_id,owner_account_id,audience,allowed_emails,generation,updated_by_account) VALUES('tunnel',$1,$2,$3,'specific_emails','{guest@partner.test}',1,$3)`, l.ID, l.Route(), f.account)
		wakes("a changed viewer policy of "+l.ID, `UPDATE browser_viewer_policies SET allowed_emails='{}',audience='public',generation=generation+1 WHERE resource_kind='tunnel' AND resource_id=$1`, l.ID, l.Route())
		f.exec(t, `INSERT INTO access_keys(id,token_hash,resource_kind,resource_id,name,created_by,created_at) VALUES($1,sha256(convert_to($1,'UTF8')),'tunnel',$2,'hook',$3,now())`, "key_"+l.ID, l.ID, f.account)
		wakes("a deleted access key of "+l.ID, `DELETE FROM access_keys WHERE id=$1`, "key_"+l.ID, l.Route())
	}
	_ = public // it has assignments too, and neither change below may name it
	// Several of them at once, two keys on one tunnel: each tunnel's edges are told once.
	for i, l := range []testutil.LeasedTunnel{temporary, temporary, lasting} {
		id := fmt.Sprintf("%s_key_%d", f.prefix, i)
		f.exec(t, `INSERT INTO access_keys(id,token_hash,resource_kind,resource_id,name,created_by,created_at) VALUES($1,sha256(convert_to($1,'UTF8')),'tunnel',$2,$1,$3,now())`, id, l.ID, f.account)
	}
	wakes("several deleted access keys", `DELETE FROM access_keys WHERE starts_with(id,$1)`, f.prefix, temporary.Route(), lasting.Route())
	wakes("several deleted viewer lists", `DELETE FROM browser_viewer_policies WHERE starts_with(resource_id,$1)`, f.prefix, temporary.Route(), lasting.Route())
	wakes("a member leaving the team", `DELETE FROM team_members WHERE account_id=$1`, member, temporary.Route(), lasting.Route(), shared.Route())
	wakes("a removed machine of the account", `UPDATE user_machines SET revoked_at=now() WHERE id=$1`, other, temporary.Route(), lasting.Route(), shared.Route())
	var assigned int
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM endpoint_edge_assignments WHERE endpoint_id=$1 AND edge_node_id=$2 AND desired='active'`, public.ID, f.node).Scan(&assigned); err != nil || assigned != 1 {
		t.Fatalf("the public tunnel has %d assignments, %v", assigned, err)
	}
}
