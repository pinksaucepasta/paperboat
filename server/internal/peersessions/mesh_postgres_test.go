package peersessions

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// meshTestSigner keeps the last configuration's claims and returns them in a token's shape with a fixed signature,
// so a delta answer can be rebuilt and compared with the full token.
type meshTestSigner struct{ claims *peernetwork.Configuration }

func (m meshTestSigner) SignNetworkConfiguration(claims peernetwork.Configuration) (string, error) {
	if m.claims != nil {
		*m.claims = claims
	}
	payload, err := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".sig", err
}
func (meshTestSigner) SignRegionalCandidates(peernetwork.RegionalCandidates) (string, error) {
	return "candidates", nil
}
func (meshTestSigner) SignRelayGrant(peernetwork.RelayGrant) (string, error) { return "grant", nil }

// Every endpoint of an account rebuilt the whole personal mesh (3 queries per peer) on every change: N x N per
// join. The shared mesh is built once per change: on a 1,000-machine account a join writes one log row, a refresh
// with no change writes none, and every entry is exactly what loadNetworkBinding gives for that endpoint. The build
// is linear: with 9,000 more endpoints and their revoked certificates in another account on the server, the first
// build and a join each take well under a second (the build passed the 30 s statement timeout on CI before).
func TestMeshJoinOnAThousandMachineAccountWritesOneLogRowOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	store := openMeshTestStore(t, ctx)
	s := fmt.Sprint(time.Now().UnixNano())
	account := "mesh_user_" + s
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	other := "mesh_other_" + s
	for _, user := range []string{account, other} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id IN ($1,$2)`, account, other)
	})
	joinAccount := func(account string, from, to int) {
		t.Helper()
		seedMeshMachines(t, ctx, store, account, from, to)
	}
	join := func(from, to int) { t.Helper(); joinAccount(account, from, to) }
	for from := 0; from < 9000; from += 1000 { // statements of 1,000 rows stay far below the statement timeout
		joinAccount(other, from, from+999)
	}
	exec(`INSERT INTO paperboat.peer_endpoint_certificate_revocations(operation_id,user_id,certificate_fingerprint,serial,reason,created_at)
SELECT 'mesh-revocation-'||$1||'-'||g,$1,sha256(convert_to($1||'_m_'||g,'UTF8')),1,'endpoint_removed',now() FROM generate_series(0,8999) g`, other)
	join(0, 999)

	var signed peernetwork.Configuration
	service, err := NewNetworkService(store, meshTestSigner{claims: &signed}, "https://issuer.example.test")
	if err != nil {
		t.Fatal(err)
	}
	usePolicyCache(t, service, store)
	logRows := func() (rows int, last string) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT count(*),coalesce((SELECT op||' '||endpoint_id FROM paperboat.peer_mesh_log WHERE account_id=$1 ORDER BY mesh_seq DESC LIMIT 1),'')
 FROM paperboat.peer_mesh_log WHERE account_id=$1`, account).Scan(&rows, &last); err != nil {
			t.Fatal(err)
		}
		return rows, last
	}
	started := time.Now()
	state, err := service.refreshMesh(ctx, service.store.SQL(), account)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("the first build of a 1,000-machine account took %v", took)
	}
	if n, _ := logRows(); n != 1000 || state.seq != 1000 {
		t.Fatalf("first build: %d log rows, seq %d; want 1000 adds", n, state.seq)
	}

	// Every shared entry is what the per-endpoint loader gives that endpoint's peers.
	tx, err := store.SQL().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	mesh, err := latestMeshEntries(ctx, tx, account, state.seq)
	if err != nil {
		t.Fatal(err)
	}
	for id, entry := range mesh {
		want, _, err := loadNetworkBinding(ctx, tx, account, id, service.now().UTC(), false)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if !sameBinding(entry, want) {
			t.Fatalf("%s: mesh entry %+v, loadNetworkBinding %+v", id, entry, want)
		}
	}
	_ = tx.Rollback()

	if again, err := service.refreshMesh(ctx, service.store.SQL(), account); err != nil || again.seq != state.seq {
		t.Fatalf("refresh without a change: seq %d -> %d, %v", state.seq, again.seq, err)
	}
	if n, _ := logRows(); n != 1000 {
		t.Fatalf("a refresh without a change wrote %d rows", n-1000)
	}

	// A configuration build reads the mesh, not every peer: before, ~3 queries per peer (3,000 here).
	var queries atomic.Int64
	store.SetQueryObserver(func(ctx context.Context) (context.Context, func(string)) {
		queries.Add(1)
		return ctx, func(string) {}
	})
	if _, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "mesh_config_" + s, UserID: account, EndpointID: account + "_m_1"}); err != nil {
		t.Fatal(err)
	}
	store.SetQueryObserver(nil)
	if peers := signed.Peers; len(peers) != 999 {
		t.Fatalf("configuration carries %d peers, want the other 999", len(peers))
	}
	if n := queries.Load(); n > 40 {
		t.Fatalf("one configuration build on a 1,000-machine account ran %d queries, want a bounded few (it loaded every peer)", n)
	}
	// Delta answers (peernetwork.ConfigurationDelta): an endpoint that holds the last configuration gets only what
	// changed; one that holds another (a gap, a restart) gets the full configuration. Until-revoked, as every client
	// asks: mesh scopes then carry no expiry, so a rebuild leaves unchanged peers byte-identical.
	config := func(base uint64) (NetworkConfigResult, string) {
		t.Helper()
		r, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: fmt.Sprintf("mesh_delta_%s_%d", s, time.Now().UnixNano()), UserID: account, EndpointID: account + "_m_1", BaseGeneration: base, Authority: AuthorityUntilRevoked})
		if err != nil {
			t.Fatal(err)
		}
		full, _ := meshTestSigner{}.SignNetworkConfiguration(signed)
		return r, full
	}
	first, fullFirst := config(0)
	if first.ConfigurationDelta != nil || first.Configuration != fullFirst {
		t.Fatal("a request without a base got no full configuration")
	}
	held := first.Configuration
	deltaStep := func(want int, removed ...string) {
		t.Helper()
		r, full := config(peernetwork.ConfigurationGeneration(held))
		d := r.ConfigurationDelta
		if d == nil || r.Configuration != "" || len(d.Configuration.Peers) != want || fmt.Sprint(d.Removed) != fmt.Sprint(append([]string{}, removed...)) {
			var ids []string
			if d != nil {
				for _, p := range d.Configuration.Peers {
					ids = append(ids, p.Identity.EndpointID)
				}
				t.Fatalf("delta changes %v and removes %v, want %d changed peers and removed %v", ids, d.Removed, want, removed)
			}
			t.Fatalf("full answer, want a delta with %d changed peers and removed %v", want, removed)
		}
		rebuilt, err := d.Rebuild(held)
		if err != nil || rebuilt != full {
			t.Fatalf("rebuilt delta differs from the full configuration (err %v)", err)
		}
		wire, _ := json.Marshal(r)
		t.Logf("delta answer %d bytes, full configuration %d bytes", len(wire), len(full))
		held = rebuilt
	}
	stale := held
	if r, _ := config(peernetwork.ConfigurationGeneration(held)); !r.Unchanged { // nothing changed: nothing signed
		t.Fatalf("an unchanged renewal got %+v, want unchanged", r)
	}

	join(1000, 1000)
	started = time.Now()
	if state, err = service.refreshMesh(ctx, service.store.SQL(), account); err != nil || state.seq != 1001 {
		t.Fatalf("after a join: seq %d, %v; want one more entry", state.seq, err)
	}
	if took := time.Since(started); took > time.Second {
		t.Fatalf("a join on a 1,000-machine account took %v", took)
	}
	if n, last := logRows(); n != 1001 || last != "add "+account+"_m_1000" {
		t.Fatalf("a join on a 1,000-machine account wrote %d rows (last %q), want exactly one add", n-1000, last)
	}
	deltaStep(1) // the joined machine only

	exec(`UPDATE paperboat.user_machines SET revoked_at=now(),state='revoked',seat_state='released' WHERE id=$1`, account+"_m_7")
	if state, err = service.refreshMesh(ctx, service.store.SQL(), account); err != nil || state.seq != 1002 {
		t.Fatalf("after a revoke: seq %d, %v", state.seq, err)
	}
	if n, last := logRows(); n != 1002 || last != "remove "+account+"_m_7" {
		t.Fatalf("a revoke wrote %d rows (last %q), want exactly one remove", n-1001, last)
	}
	deltaStep(0, account+"_m_7") // the revoked machine is removed at once
	if r, full := config(peernetwork.ConfigurationGeneration(stale)); r.ConfigurationDelta != nil || r.Configuration != full {
		t.Fatal("an endpoint holding an older configuration got a delta, want the full configuration")
	}
}

// openMeshTestStore opens and migrates the isolated test database, or skips without one.
func openMeshTestStore(t *testing.T, ctx context.Context) *db.DB {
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
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	return store
}

// seedMeshMachines adds personal machines from..to (with environments, certificates and identities) to account.
func seedMeshMachines(t *testing.T, ctx context.Context, store *db.DB, account string, from, to int) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id,desired_state,desired_version,applied_state,applied_version,created_at,updated_at)
SELECT $1||'_env_'||g,$1||'_env_'||g,$1,'active',1,'ready',1,now(),now() FROM generate_series($2::int,$3::int) g`, account, from, to)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation)
SELECT $1||'_m_'||g,$1,$1||'_env_'||g,'m-'||g,'linux','amd64','/w','online','occupied',true,1 FROM generate_series($2::int,$3::int) g`, account, from, to)
	exec(`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key)
SELECT sha256(convert_to($1||'_m_'||g,'UTF8')),$1,$1||'_m_'||g,'machine',1,1,decode(repeat('00',200),'hex'),sha256(convert_to('key'||$1||'_m_'||g,'UTF8')),now()-interval '1 minute',now()+interval '1 day','key',
 sha256(convert_to('key'||$1||'_m_'||g,'UTF8')) FROM generate_series($2::int,$3::int) g`, account, from, to)
	exec(`INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,
wireguard_public_key,disco_public_key,quic_certificate_fingerprint,virtual_address,created_at,updated_at)
SELECT $1,$1||'_m_'||g,'machine',$1||'_m_'||g,1,1,1,sha256(convert_to('key'||$1||'_m_'||g,'UTF8')),sha256(convert_to('disco'||$1||'_m_'||g,'UTF8')),sha256(convert_to($1||'_m_'||g,'UTF8')),
 ('fd7a:115c:a1e0::'::inet+nextval('paperboat.peer_network_virtual_address_seq')),now(),now() FROM generate_series($2::int,$3::int) g`, account, from, to)
}
