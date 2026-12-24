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

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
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
	}
	clean()
	t.Cleanup(clean)
	if _, err := store.Pool().Exec(ctx, `INSERT INTO paperboat.operator_accounts(id,email,password_hash,status,role) VALUES('operator_1','operator_1@example.test','x','active','admin') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	return ctx, &Machines{Store: store, Nodes: selfhost.New(store, "0123456789abcdef0123456789abcdef"), Audit: audit.NewWriter(store), Now: time.Now, PreviewDomain: "preview.example.test"}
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
	in := JoinRequest{Code: code, PublicKey: base64.RawURLEncoding.EncodeToString(m.key.Public().(ed25519.PublicKey)), Name: "rack 1", Address: address, Version: "2026.12.24.1"}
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
	for _, parts := range [][]string{nil, {"node", "node"}, {"mainframe"}, {"storage"}} {
		if _, _, err := machines.CreateCode(ctx, "operator_1", parts); !errors.Is(err, ErrParts) {
			t.Errorf("%v: %v", parts, err)
		}
	}
	code, expires, err := machines.CreateCode(ctx, "operator_1", []string{"console", "node"})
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
		if err != nil || joined.MachineID != first.id || joined.Node == nil || joined.Node.Region == "" || joined.Node.PreviewDomain != "preview.example.test" {
			t.Fatalf("joined %+v %v", joined, err)
		}
	}
	if _, err := second.join(ctx, machines, code); !refused(err, "join_used") {
		t.Fatalf("a used code: %v", err)
	}
	if _, _, err := machines.CreateCode(ctx, "operator_1", []string{"console"}); !errors.Is(err, ErrRunsElsewhere) {
		t.Fatalf("a second console: %v", err)
	}
	if _, err := second.join(ctx, machines, CodePrefix+"nothing"); !refused(err, "join_unknown") {
		t.Fatalf("an unknown code: %v", err)
	}
	later, _, err := machines.CreateCode(ctx, "operator_1", []string{"node"})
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

// The server's own machine joins with a code made on it; after a restore on another machine that one takes over.
func TestTheServersMachineTakesOverOnPostgres(t *testing.T) {
	ctx, machines := machinesOnPostgres(t)
	old, restored := newTestMachine(t), newTestMachine(t)
	for _, machine := range []testMachine{old, restored} {
		code, _, err := machines.CreateCode(ctx, "", []string{"server", "database", "watcher"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := machine.join(ctx, machines, code); err != nil {
			t.Fatal(err)
		}
	}
	var parts []string
	if err := machines.Store.Pool().QueryRow(ctx, `SELECT parts FROM paperboat.installation_machines WHERE machine_id=$1`, old.id).Scan(&parts); err != nil || !slices.Equal(parts, []string{"watcher"}) {
		t.Fatalf("the old machine keeps %v %v", parts, err)
	}
	if err := machines.Remove(ctx, "operator_1", restored.id); !errors.Is(err, ErrRunsServer) {
		t.Fatalf("the server's machine was removed: %v", err)
	}
}

// A machine may say another address until its node is claimed, and never after.
func TestAClaimedNodeStaysAtItsAddressOnPostgres(t *testing.T) {
	ctx, machines := machinesOnPostgres(t)
	code, _, err := machines.CreateCode(ctx, "operator_1", []string{"node"})
	if err != nil {
		t.Fatal(err)
	}
	machine := newTestMachine(t)
	for _, address := range []string{"203.0.113.7", "203.0.113.8"} {
		if _, err := machine.joinAt(ctx, machines, code, address); err != nil {
			t.Fatal(err)
		}
	}
	node, key := "node_"+machine.id, make([]byte, 32)
	copy(key, machine.id)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := machines.Store.Pool().Exec(context.Background(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,state,ready,region,failure_domain,roles,transports,capacity_observed_at,registry_expires_at)
 VALUES($1,$1,'1.0','epoch','203.0.113.8',443,444,'registered',false,'main','rack',ARRAY['relay'],ARRAY['derp_quic','derp_wss'],now(),now())`, node)
	t.Cleanup(func() { exec(`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, node) })
	exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$1,$2,$2,'\x00','rack 1','relay','global','global',$1,true)`, node, key)
	t.Cleanup(func() { exec(`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, node) })
	exec(`UPDATE paperboat.installation_machines SET node_public_key=$2 WHERE machine_id=$1`, machine.id, key)

	if _, err := machine.joinAt(ctx, machines, code, "203.0.113.9"); !refused(err, "join_refused") {
		t.Fatalf("a claimed node moved: %v", err)
	}
	if _, err := machine.joinAt(ctx, machines, code, "203.0.113.8"); err != nil {
		t.Fatalf("the same address again: %v", err)
	}
}
