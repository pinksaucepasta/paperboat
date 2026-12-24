package selfhost

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/nodedrain"
)

type drainFixture struct {
	t       *testing.T
	store   *db.DB
	service *Service
	stamp   string
}

func newDrainFixture(t *testing.T) *drainFixture {
	t.Helper()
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
	if err = db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	return &drainFixture{t: t, store: store, service: New(store, "drain-test-key-with-at-least-32-bytes"), stamp: randomIdentity()}
}

func (f *drainFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.store.SQL().ExecContext(context.Background(), query, args...); err != nil {
		f.t.Fatalf("%v: %s", err, query)
	}
}

func (f *drainFixture) user(name string) string {
	id := "drain_" + name + "_" + f.stamp
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$2,'active')`, id, id+"@example.test")
	f.t.Cleanup(func() { f.exec(`DELETE FROM paperboat.users WHERE id=$1`, id) })
	return id
}

// server makes installations one server of owner.
func (f *drainFixture) server(owner, slug string, installations ...string) string {
	f.t.Helper()
	id := "srv_" + slug + "_" + f.stamp
	f.exec(`INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address) VALUES($1,'account',$2,$3,$3,'home','93.184.216.35')`, id, owner, slug)
	f.t.Cleanup(func() { f.exec(`DELETE FROM paperboat.selfhost_servers WHERE server_id=$1`, id) })
	f.exec(`UPDATE paperboat.selfhost_installations SET server_id=$1 WHERE id=ANY($2)`, id, installations)
	return id
}

func (f *drainFixture) nodeState(node string) (state string, deadline *time.Time) {
	f.t.Helper()
	if err := f.store.SQL().QueryRowContext(context.Background(), `SELECT state,drain_deadline FROM paperboat.control_tunnel_nodes WHERE id=$1`, node).Scan(&state, &deadline); err != nil {
		f.t.Fatal(err)
	}
	return
}

// drain takes an installation's node out of service as turning its role off does.
func (f *drainFixture) drain(actor, installation string) error {
	_, err := f.service.changeNodeState(f.t.Context(), actor, installation, false, drainAndMove)
	return err
}

func (f *drainFixture) resume(actor, installation string) error {
	_, err := f.service.changeNodeState(f.t.Context(), actor, installation, false, nodedrain.Resume)
	return err
}

func TestOwnerCannotDrainOtherScopeNode(t *testing.T) {
	f := newDrainFixture(t)
	owner, other := f.user("owner"), f.user("other")
	own := scopedInstallationFixture(t, f.store, "drain-test-key-with-at-least-32-bytes", owner, "tunnel")
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true WHERE id=$1`, own.NodeID)
	if err := f.drain(other, own.InstallationID); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("another account drained the node: %v", err)
	}
	if err := f.resume(other, own.InstallationID); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("another account resumed the node: %v", err)
	}
	if _, err := f.service.changeNodeState(t.Context(), owner, own.InstallationID, true, drainAndMove); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a non-operator drained through the operator path: %v", err)
	}
	if state, deadline := f.nodeState(own.NodeID); state != "ready" || deadline != nil {
		t.Fatalf("a refused drain changed the node: %s %v", state, deadline)
	}
}

func TestOwnerDrainMoveWakesMachines(t *testing.T) {
	f := newDrainFixture(t)
	ctx := t.Context()
	owner := f.user("owner")
	own := scopedInstallationFixture(t, f.store, "drain-test-key-with-at-least-32-bytes", owner, "tunnel")
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true WHERE id=$1`, own.NodeID)
	env, machine, route := "drain_env_"+f.stamp, "drain_m_"+f.stamp, "drain_r_"+f.stamp
	f.exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, env, owner)
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,1)`, machine, owner, env)
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
		f.exec(`DELETE FROM paperboat.control_environments WHERE id=$1`, env)
	})
	f.exec(`INSERT INTO paperboat.control_routes(id,environment_id,kind,public_host,target_host,target_port) VALUES($1,$2,'runtime_https_wss',$1||'.runtime.example.test','127.0.0.1',38080)`, route, env)
	f.exec(`INSERT INTO paperboat.runtime_carrier_attachments(route_id,machine_id,account_id,installation_generation,worker_generation,process_id,generation,edge_node_id,edge_process_epoch,public_identity_key,route_revision,session_id,preview_session_id,admission,expires_at,active) SELECT $1,m.id,m.user_id,1,1,'process',1,$2,'epoch',coalesce(m.public_identity_key, 'fixture-key'),1,'session_00000000-0000-4000-8000-000000000001','session_00000000-0000-4000-8000-000000000001','{}',now()+interval '1 hour',true FROM paperboat.user_machines m WHERE m.id=$3`, route, own.NodeID, machine)
	topics := func() (n int) {
		f.t.Helper()
		if err := f.store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic IN ('tunnels','previews')`, machine).Scan(&n); err != nil {
			f.t.Fatal(err)
		}
		return
	}
	server := f.server(owner, "home-1", own.InstallationID)
	if err := f.service.setRole(ctx, owner, Scope{Kind: "account", ID: owner}, Server{ServerID: server}, "tunnel", false); err != nil {
		t.Fatal(err)
	}
	if n := topics(); n != 2 {
		t.Fatalf("turning tunnels off woke the machine on %d topics, want 2", n)
	}
	if _, deadline := f.nodeState(own.NodeID); deadline == nil || time.Until(*deadline) > 2*time.Minute {
		t.Fatalf("turning tunnels off left the deadline at %v", deadline)
	}
}
