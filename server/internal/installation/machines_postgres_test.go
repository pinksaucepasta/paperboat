package installation

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

func machinesOnPostgres(t *testing.T) (context.Context, *Machines) {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	clean := func() {
		if _, err := store.Pool().Exec(context.Background(), `DELETE FROM paperboat.installation_join_codes`); err != nil {
			t.Error(err)
		}
		if _, err := store.Pool().Exec(context.Background(), `DELETE FROM paperboat.installation_machines`); err != nil {
			t.Error(err)
		}
		if _, err := store.Pool().Exec(context.Background(), `DELETE FROM paperboat.operator_regions WHERE id='mumbai'`); err != nil {
			t.Error(err)
		}
	}
	clean()
	t.Cleanup(clean)
	if _, err := store.Pool().Exec(ctx, `INSERT INTO paperboat.operator_accounts(id,email,password_hash,status,role) VALUES('operator_1','operator_1@example.test','x','active','admin') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	return ctx, &Machines{Store: store, Nodes: selfhost.New(store, "0123456789abcdef0123456789abcdef"), Now: time.Now, TunnelDomain: "tunnel.example.test"}
}

type testMachine struct {
	key ed25519.PrivateKey
	id  string
}

func newTestMachine(t *testing.T) testMachine {
	t.Helper()
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return testMachine{key, installation.IDOf(public)}
}

func (m testMachine) request(path string, body []byte) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	installation.Sign(r, m.id, m.key, body)
	return r
}

func (m testMachine) join(ctx context.Context, machines *Machines, code string) (Joined, error) {
	return m.joinAt(ctx, machines, code, "203.0.113.7")
}

func (m testMachine) joinAt(ctx context.Context, machines *Machines, code, address string) (Joined, error) {
	in := JoinRequest{Code: code, PublicKey: base64.RawURLEncoding.EncodeToString(m.key.Public().(ed25519.PublicKey)), Name: "rack 1", Address: address, Version: "2026.12.24.1",
		RegionName: "Mumbai", RegionID: "mumbai", NodeID: "mumbai-1"}
	body, _ := json.Marshal(in)
	return machines.Join(ctx, m.request("/v1/selfhost/installation/join", body), body, in)
}

func refused(err error, code string) bool {
	var join *selfhost.JoinError
	return errors.As(err, &join) && join.Code == code
}

// A code adds one machine, which proves it holds the key it brings and may ask again; a part with one place is never given twice.
func TestACodeAddsOneMachineOnPostgres(t *testing.T) {
	ctx, machines := machinesOnPostgres(t)
	for _, parts := range [][]string{nil, {"node", "node"}, {"mainframe"}, {"storage"}, {"tracker"}, {"server"}, {"database"}, {"node"}, {"console", "node"}} {
		if _, _, err := machines.CreateCode(ctx, "operator_1", parts); !errors.Is(err, ErrParts) {
			t.Errorf("%v: %v", parts, err)
		}
	}
	code, expires, err := machines.CreateCode(ctx, "", []string{"console", "node"})
	if err != nil || time.Until(expires) > time.Hour || time.Until(expires) < 58*time.Minute {
		t.Fatalf("expires %s: %v", expires, err)
	}
	var stored int
	if err := machines.Store.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.installation_join_codes c WHERE c::text LIKE '%'||$1||'%'`, code).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("the code itself is stored: %d %v", stored, err)
	}
	asked, err := machines.Join(ctx, nil, nil, JoinRequest{Code: code})
	if err != nil || !slices.Equal(asked.Parts, []string{"console", "node"}) || asked.MachineID != "" {
		t.Fatalf("asked %+v %v", asked, err)
	}

	first, second := newTestMachine(t), newTestMachine(t)
	thief := testMachine{second.key, first.id} // somebody else's id
	if _, err := thief.join(ctx, machines, code); !errors.Is(err, installation.ErrSignature) {
		t.Fatalf("a foreign id joined: %v", err)
	}
	for range 2 { // the first answer may get lost
		joined, err := first.join(ctx, machines, code)
		if err != nil || joined.MachineID != first.id || joined.Node == nil || joined.Node.Region == "" || joined.Node.TunnelDomain != "tunnel.example.test" {
			t.Fatalf("joined %+v %v", joined, err)
		}
	}
	if _, err := second.join(ctx, machines, code); !refused(err, "join_used") {
		t.Fatalf("a used code: %v", err)
	}
	if _, _, err := machines.CreateCode(ctx, "operator_1", []string{"console"}); !errors.Is(err, ErrRunsElsewhere) {
		t.Fatalf("a second console: %v", err)
	}
	// pbh admin machine: the checks of the admin panel, without somebody who is signed in.
	for parts, want := range map[string]error{"console": ErrRunsElsewhere, "node": ErrParts, "admin": nil} {
		if _, _, err := machines.CreateCode(ctx, CommandLine, []string{parts}); !errors.Is(err, want) {
			t.Fatalf("a code for %s from the command line: %v", parts, err)
		}
	}
	if _, err := second.join(ctx, machines, CodePrefix+"nothing"); !refused(err, "join_unknown") {
		t.Fatalf("an unknown code: %v", err)
	}
	later, _, err := machines.CreateCode(ctx, "operator_1", []string{"watcher"})
	if err != nil {
		t.Fatal(err)
	}
	machines.Now = func() time.Time { return time.Now().Add(61 * time.Minute) }
	if _, err := machines.Join(ctx, nil, nil, JoinRequest{Code: later}); !refused(err, "join_expired") {
		t.Fatalf("an old code: %v", err)
	}
	machines.Now = time.Now

	body := []byte(`{"code":"pbh1.a.b"}`)
	if err := machines.ClaimNode(ctx, second.request("/v1/selfhost/installation/node", body), body); !errors.Is(err, installation.ErrSignature) {
		t.Fatalf("a machine nobody added had its node claimed: %v", err)
	}
	if err := machines.ClaimNode(ctx, first.request("/v1/selfhost/installation/node", body), body); err == nil {
		t.Fatal("a wrong claim code was taken")
	}
	if err := machines.Remove(ctx, "operator_1", first.id); err != nil {
		t.Fatal(err)
	}
	if err := machines.ClaimNode(ctx, first.request("/v1/selfhost/installation/node", body), body); !errors.Is(err, installation.ErrSignature) {
		t.Fatalf("a removed machine is still known: %v", err)
	}
	if err := machines.Remove(ctx, "operator_1", first.id); !errors.Is(err, ErrMachineNotFound) {
		t.Fatalf("removed twice: %v", err)
	}
}

// The server's own machine joins with a code made on it; after a restore on another machine that one takes over, and the machine that
// is gone leaves with its node, which could hold the address of the new one.
func TestTheServersMachineTakesOverOnPostgres(t *testing.T) {
	ctx, machines := machinesOnPostgres(t)
	old, database, restored := newTestMachine(t), newTestMachine(t), newTestMachine(t)
	for _, join := range []struct {
		machine testMachine
		parts   []string
	}{{old, []string{"server", "watcher", "node"}}, {database, []string{"database", "watcher"}}} {
		code, _, err := machines.CreateCode(ctx, "", join.parts)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := join.machine.join(ctx, machines, code); err != nil {
			t.Fatal(err)
		}
	}
	node := claimedNode(t, machines, old, "203.0.113.7")
	code, _, err := machines.CreateCode(ctx, "", []string{"server", "database", "node"})
	if err != nil {
		t.Fatal(err)
	}
	there := func() (machine bool, state string) {
		t.Helper()
		if err := machines.Store.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.installation_machines WHERE machine_id=$1 AND 'server'=ANY(parts)),
 (SELECT state FROM paperboat.selfhost_installations WHERE id=$2)`, old.id, node).Scan(&machine, &state); err != nil {
			t.Fatal(err)
		}
		return machine, state
	}
	// A join that is refused changes nothing: a code that is over, and one that fails after the old machine was taken out.
	exec := func(query string) {
		t.Helper()
		if _, err := machines.Store.Pool().Exec(context.Background(), query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE paperboat.installation_join_codes SET expires_at=expires_at-interval '2 hours' WHERE used_at IS NULL`)
	if _, err := restored.join(ctx, machines, code); !refused(err, "join_expired") {
		t.Fatalf("a code that is over: %v", err)
	}
	exec(`UPDATE paperboat.installation_join_codes SET expires_at=expires_at+interval '2 hours' WHERE used_at IS NULL`)
	exec(`ALTER TABLE paperboat.installation_machines ADD CONSTRAINT test_refuses CHECK (address<>'203.0.113.99')`)
	t.Cleanup(func() { exec(`ALTER TABLE paperboat.installation_machines DROP CONSTRAINT IF EXISTS test_refuses`) })
	if _, err := restored.joinAt(ctx, machines, code, "203.0.113.99"); err == nil {
		t.Fatal("the join did not fail")
	}
	if machine, state := there(); !machine || state != "active" {
		t.Fatalf("a refused join left the old server %v, its node %s", machine, state)
	}
	for range 2 { // the same request may come again
		if _, err := restored.join(ctx, machines, code); err != nil {
			t.Fatal(err)
		}
	}
	if machine, state := there(); machine || state != "removed" {
		t.Fatalf("the old machine is there %v, its node is %s", machine, state)
	}
	var parts []string
	if err := machines.Store.Pool().QueryRow(ctx, `SELECT parts FROM paperboat.installation_machines WHERE machine_id=$1`, database.id).Scan(&parts); err != nil || !slices.Equal(parts, []string{"watcher"}) {
		t.Fatalf("the machine that had the database keeps %v %v", parts, err)
	}
	if err := machines.Remove(ctx, "operator_1", restored.id); !errors.Is(err, ErrRunsServer) {
		t.Fatalf("the server's machine was removed: %v", err)
	}
}

// claimedNode gives machine a node that was claimed at address.
func claimedNode(t *testing.T, machines *Machines, machine testMachine, address string) string {
	t.Helper()
	node, key := "node_"+machine.id, make([]byte, 32)
	copy(key, machine.id)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := machines.Store.Pool().Exec(context.Background(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,state,ready,region,failure_domain,roles,transports,capacity_observed_at,registry_expires_at)
 VALUES($1,$1,'1.0','epoch',$2,443,444,'registered',false,'main','rack',ARRAY['relay'],ARRAY['derp_quic','derp_wss'],now(),now())`, node, address)
	t.Cleanup(func() { exec(`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, node) })
	exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$1,$2,$2,'\x00','rack 1','relay','global','global',$1,true)`, node, key)
	t.Cleanup(func() { exec(`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, node) })
	exec(`UPDATE paperboat.installation_machines SET node_public_key=$2 WHERE machine_id=$1`, machine.id, key)
	return node
}

// A machine may say another address until its node is claimed, and never after.
func TestAClaimedNodeStaysAtItsAddressOnPostgres(t *testing.T) {
	ctx, machines := machinesOnPostgres(t)
	code, _, err := machines.CreateCode(ctx, "", []string{"node"})
	if err != nil {
		t.Fatal(err)
	}
	machine := newTestMachine(t)
	for _, address := range []string{"203.0.113.7", "203.0.113.8"} {
		if _, err := machine.joinAt(ctx, machines, code, address); err != nil {
			t.Fatal(err)
		}
	}
	claimedNode(t, machines, machine, "203.0.113.8")
	if _, err := machine.joinAt(ctx, machines, code, "203.0.113.9"); !refused(err, "join_refused") {
		t.Fatalf("a claimed node moved: %v", err)
	}
	if _, err := machine.joinAt(ctx, machines, code, "203.0.113.8"); err != nil {
		t.Fatalf("the same address again: %v", err)
	}
}

func TestMachineJoinRequiresAndStoresChosenRegionAndNodeIDOnPostgres(t *testing.T) {
	ctx, machines := machinesOnPostgres(t)
	code, _, err := machines.CreateCode(ctx, "", []string{"node"})
	if err != nil {
		t.Fatal(err)
	}
	m := newTestMachine(t)
	joinWith := func(regionName, regionID, nodeID string) error {
		in := JoinRequest{Code: code, PublicKey: base64.RawURLEncoding.EncodeToString(m.key.Public().(ed25519.PublicKey)), Name: "anvit", Address: "203.0.113.10", Version: "2026.12.24.1",
			RegionName: regionName, RegionID: regionID, NodeID: nodeID}
		body, _ := json.Marshal(in)
		_, err := machines.Join(ctx, m.request("/v1/selfhost/installation/join", body), body, in)
		return err
	}
	if err := joinWith("", "mumbai", "mumbai-1"); !refused(err, "join_refused") {
		t.Fatalf("missing region_name: %v", err)
	}
	if err := joinWith("Mumbai", "", "mumbai-1"); !refused(err, "join_refused") {
		t.Fatalf("missing region_id: %v", err)
	}
	if err := joinWith("Mumbai", "mumbai", ""); !refused(err, "join_refused") {
		t.Fatalf("missing node_id: %v", err)
	}
	if err := joinWith("Mumbai", "mumbai", "Bad ID"); !errors.Is(err, ErrMachine) {
		t.Fatalf("invalid node_id: %v", err)
	}
	if err := joinWith("Mumbai", "mumbai", "mumbai-1"); err != nil {
		t.Fatalf("valid region and node_id: %v", err)
	}
	var region, regionName, slug, display string
	if err := machines.Store.Pool().QueryRow(ctx, `SELECT m.node_region,m.node_region_name,m.node_slug,r.display_name
 FROM paperboat.installation_machines m JOIN paperboat.operator_regions r ON r.id=m.node_region WHERE m.machine_id=$1`, m.id).Scan(&region, &regionName, &slug, &display); err != nil {
		t.Fatal(err)
	}
	if region != "mumbai" || regionName != "Mumbai" || slug != "mumbai-1" || display != "Mumbai" {
		t.Fatalf("stored (%q, %q, %q, %q); want (mumbai, Mumbai, mumbai-1, Mumbai)", region, regionName, slug, display)
	}
}
