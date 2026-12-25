package teams

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

var errRollback = errors.New("rollback")

func revokeSetStore(t *testing.T) (context.Context, *db.DB, string) {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	return ctx, store, fmt.Sprint(time.Now().UnixNano())
}

// seedRevokeSet inserts n machines per account (two accounts, every third machine personal, the rest in one of two
// teams), each with a CLI session, certificates, identities, a pending enrollment request and access sessions to other
// machines of both accounts. With random, some rows are missing or already revoked.
func seedRevokeSet(ctx context.Context, t *testing.T, tx *db.Tx, x string, n int, random *rand.Rand, oneTeam bool) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	one := 0
	if oneTeam {
		one = 1
	}
	chance := 0.0
	if random != nil {
		chance = 0.3
		exec(`SELECT setseed($1)`, random.Float64())
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@invalid.test','active' FROM unnest(ARRAY['rs_a_'||$1::text,'rs_b_'||$1::text]) u`, x)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) SELECT unnest(ARRAY['rs-t0-'||$1::text,'rs-t1-'||$1::text]),'rs_a_'||$1::text,1`, x)
	exec(`CREATE TEMP TABLE rs ON COMMIT DROP AS SELECT u AS usr,g,u||'_m'||g AS machine,u||'_s'||g AS cli,u||'_e'||g AS env,
CASE WHEN $3=1 THEN 'rs-t0-'||$1::text WHEN g%3=0 THEN NULL ELSE 'rs-t'||(g%3-1)||'-'||$1::text END AS team
FROM unnest(ARRAY['rs_a_'||$1::text,'rs_b_'||$1::text]) u, generate_series(0,$2::int-1) g WHERE $3::int=0 OR u='rs_a_'||$1::text`, x, n, one)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) SELECT env,env,usr FROM rs`)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,owner_team_id,revoked_at,deleted_at)
SELECT machine,usr,env,'m'||g||substr(usr,4,1),'linux','amd64','/w',CASE WHEN r THEN 'revoked' ELSE 'online' END,CASE WHEN r THEN 'released' ELSE 'occupied' END,NOT r,1,team,CASE WHEN r THEN now()-interval '1 day' END,CASE WHEN r THEN now()-interval '1 day' END
FROM (SELECT *,random()<$1::float8/3 AS r FROM rs) z`, chance)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,user_machine_id,revoked_at,revocation_reason)
SELECT cli,usr,'client','rs','desktop','test',ARRAY['machines:connect'],CASE WHEN r THEN 'revoked' ELSE 'active' END,now(),now(),machine,CASE WHEN r THEN now()-interval '1 day' END,CASE WHEN r THEN 'client_logout' END
FROM (SELECT *,random()<$1::float8 AS r FROM rs) z`, chance)
	exec(`CREATE TEMP TABLE rse ON COMMIT DROP AS SELECT usr,g,machine AS id,'machine' AS role FROM rs UNION ALL SELECT usr,g,cli,'cli' FROM rs`)
	exec(`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,created_at,key_id,signer_public_key,revoked_at,revocation_reason)
SELECT sha256(convert_to('q'||id,'UTF8')),usr,id,role,1,1,decode(repeat('00',200),'hex'),sha256(convert_to('k'||id,'UTF8')),now()-interval '2 days',now()+interval '1 day',now()-interval '2 days','key',sha256(convert_to('k'||id,'UTF8')),
CASE WHEN r THEN now()-interval '1 day' END,CASE WHEN r THEN 'endpoint_replaced' END FROM (SELECT *,random()<$1::float8 AS r FROM rse) z`, chance)
	exec(`INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,wireguard_public_key,quic_certificate_fingerprint,virtual_address,created_at,updated_at,revoked_at)
SELECT usr,id,role,CASE WHEN role='machine' THEN id END,1,CASE WHEN role='machine' THEN 1 ELSE 0 END,1,sha256(convert_to('wg'||id,'UTF8')),sha256(convert_to('q'||id,'UTF8')),
('fd7a:115c:a1e0::'::inet+nextval('paperboat.peer_network_virtual_address_seq')),now(),now()-interval '1 day',CASE WHEN random()<$1::float8 THEN now()-interval '1 day' END FROM rse WHERE random()>=$1::float8/2`, chance)
	exec(`INSERT INTO paperboat.peer_endpoint_enrollment_requests(id,operation_key,request_hash,user_id,endpoint_id,generation,role,quic_public_key,state,created_at,expires_at)
SELECT 'per_'||md5(id),'operation_'||md5(id),sha256(convert_to(id,'UTF8')),usr,id,2,role,sha256(convert_to(id,'UTF8')),CASE WHEN random()<$1::float8 THEN 'expired' ELSE 'pending' END,now(),now()+interval '1 hour' FROM rse`, chance)
	exec(`INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,expires_at,state,revoked_at,helper_revoked_at,helper_terminal_session_id,capabilities,operation_id)
SELECT 'control_plane_signed','rs_x_'||c.cli||'_'||m.machine,m.machine,c.usr,m.env,c.cli,'',now()+interval '1 hour',CASE WHEN c.r THEN 'revoked' ELSE 'active' END,
CASE WHEN c.r THEN now()-interval '1 day' END,CASE WHEN c.r THEN now()-interval '1 day' END,'h_'||c.cli||'_'||m.machine,ARRAY['exec'],'op'
FROM (SELECT *,random()<$1::float8 AS r FROM rs) c JOIN rs m ON m.g=(c.g+1)%$2::int OR ($1::float8>0 AND m.g=(c.g*7+3)%$2::int)`, chance, n)
}

// Every table a revoke's statements and triggers write, as rows keyed by primary key.
func revokeSetRows(ctx context.Context, t *testing.T, tx *db.Tx) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for table, key := range map[string]string{
		"cli_client_sessions": "id", "peer_endpoint_certificates": "fingerprint::text", "peer_network_identities": "user_id||'/'||endpoint_id",
		"user_machine_access_sessions": "id", "peer_endpoint_enrollment_requests": "id", "account_e2ee_keys": "to_jsonb(t)::text",
		"managed_ssh_client_keys": "to_jsonb(t)::text", "machine_topic_generations": "machine_id||'/'||topic", "account_topic_generations": "account_id||'/'||topic",
		"native_usage_authorities": "access_session_id", "user_machines": "id", "cli_access_tokens": "to_jsonb(t)::text", "cli_refresh_tokens": "to_jsonb(t)::text",
	} {
		rows, err := tx.Query(ctx, `SELECT `+key+`,to_jsonb(t) FROM paperboat.`+table+` t`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id string
			var raw []byte
			if err := rows.Scan(&id, &raw); err != nil {
				t.Fatal(err)
			}
			row := map[string]any{}
			if err := json.Unmarshal(raw, &row); err != nil {
				t.Fatal(err)
			}
			out[table+" "+id] = row
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// Generations count statements, not rows, and times are each run's own clock: both compare by whether the revoke
// advanced them past the value before it. Everything else compares exactly.
func normalizeRevoked(base, rows map[string]map[string]any) map[string]map[string]any {
	for id, row := range rows {
		for column, value := range row {
			before := base[id][column]
			if strings.HasSuffix(column, "generation") || strings.HasSuffix(column, "_at") || column == "retain_until" {
				number, isNumber := value.(float64)
				old, _ := before.(float64)
				if isNumber {
					row[column] = number > old
				} else {
					row[column] = []any{value == nil, reflect.DeepEqual(value, before)}
				}
			}
		}
	}
	return rows
}

// The per-machine revoke with the row triggers of before migration 813, the Down sections of 813-815.
func oldRevoke(ctx context.Context, t *testing.T, tx *db.Tx, team, machine string, measure func(func())) {
	t.Helper()
	for _, file := range []string{"815_cli_session_statement_trigger", "814_peer_certificate_statement_trigger", "813_peer_identity_statement_triggers"} {
		raw, err := os.ReadFile("../db/migrations/" + file + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		_, down, _ := strings.Cut(string(raw), "-- +goose Down")
		for strings.TrimSpace(down) != "" {
			var block, rest string
			if at := strings.Index(down, "-- +goose StatementBegin"); at >= 0 {
				block = down[:at]
				rest = down[at+len("-- +goose StatementBegin"):]
				var function string
				function, rest, _ = strings.Cut(rest, "-- +goose StatementEnd")
				block += function
			} else {
				block = down
			}
			// The simple protocol runs several statements.
			if _, err := tx.Exec(ctx, "DO $run$ BEGIN EXECUTE $sql$"+block+"$sql$; END $run$"); err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			down = rest
		}
	}
	measure(func() {
		rows, err := tx.Query(ctx, `SELECT id,user_id FROM user_machines WHERE owner_team_id=$1 AND ($2='' OR id=$2) AND deleted_at IS NULL AND revoked_at IS NULL ORDER BY id FOR UPDATE`, team, machine)
		if err != nil {
			t.Fatal(err)
		}
		var ids, users []string
		for rows.Next() {
			var id, user string
			if err := rows.Scan(&id, &user); err != nil {
				t.Fatal(err)
			}
			ids, users = append(ids, id), append(users, user)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		for i, id := range ids {
			if _, err := tx.Exec(ctx, `UPDATE cli_client_sessions SET state='revoked',revoked_at=coalesce(revoked_at,$3),revocation_reason=coalesce(revocation_reason,'machine_removed'),version=version+1 WHERE user_machine_id=$1 AND user_id=$2 AND state='active'`, id, users[i], now); err != nil {
				t.Fatal(err)
			}
			p := dbsqlc.RevokeUserMachinePeerAuthorityParams{TargetMachineID: id, TargetUserID: users[i]}
			p.RevocationTime.Time, p.RevocationTime.Valid = now, true
			if _, err := tx.Queries().RevokeUserMachinePeerAuthority(ctx, p); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func inRolledBack(ctx context.Context, t *testing.T, store *db.DB, fn func(*db.Tx)) {
	t.Helper()
	if err := store.InReadCommittedTxUnderSessionLock(ctx, "revoke-set-test", 1, func(ctx context.Context, tx *db.Tx) error {
		fn(tx)
		return errRollback
	}); !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
}

func TestPostgresTeamRevokeSetWritesWhatTheRowTriggersWrote(t *testing.T) {
	ctx, store, x := revokeSetStore(t)
	for seed := range int64(12) {
		run := func(revoke func(*db.Tx, string, string)) map[string]map[string]any {
			var after map[string]map[string]any
			inRolledBack(ctx, t, store, func(tx *db.Tx) {
				random := rand.New(rand.NewSource(seed))
				key := fmt.Sprintf("%s_%d", x, seed)
				seedRevokeSet(ctx, t, tx, key, 12, random, false)
				machine := ""
				if seed%3 == 2 {
					machine = "rs_a_" + key + "_m1"
				}
				base := revokeSetRows(ctx, t, tx)
				revoke(tx, "rs-t0-"+key, machine)
				after = normalizeRevoked(base, revokeSetRows(ctx, t, tx))
			})
			return after
		}
		old := run(func(tx *db.Tx, team, machine string) { oldRevoke(ctx, t, tx, team, machine, func(f func()) { f() }) })
		now := run(func(tx *db.Tx, team, machine string) {
			if err := RevokeTeamMachinesPeerCredentialsTx(ctx, tx, team, machine); err != nil {
				t.Fatal(err)
			}
		})
		// virtual_address comes from a sequence, which a rollback does not restore.
		revoked := 0
		for _, rows := range []map[string]map[string]any{old, now} {
			for id, row := range rows {
				delete(row, "virtual_address")
				if strings.HasPrefix(id, "cli_client_sessions ") && row["revocation_reason"] == "machine_removed" {
					revoked++
				}
			}
		}
		if revoked == 0 {
			t.Errorf("seed %d revoked nothing", seed)
		}
		for id := range old {
			if !reflect.DeepEqual(old[id], now[id]) {
				t.Errorf("seed %d %s:\n old %v\n new %v", seed, id, old[id], now[id])
			}
		}
		if len(old) != len(now) {
			t.Errorf("seed %d: %d rows before, %d now", seed, len(old), len(now))
		}
	}
}

func TestPostgresTeamRevokeSetTiming(t *testing.T) {
	ctx, store, x := revokeSetStore(t)
	for _, n := range []int{10, 100, 1000} {
		// Statistics of the tables while they are empty: joins planned from them took 108 s for 1,000 machines.
		if _, err := store.SQL().ExecContext(ctx, `ANALYZE paperboat.cli_client_sessions, paperboat.peer_endpoint_certificates, paperboat.peer_network_identities, paperboat.user_machine_access_sessions, paperboat.user_machines`); err != nil {
			t.Fatal(err)
		}
		var old, now, bumpOld, bumpNew time.Duration
		for round, took := range []*time.Duration{&old, &now} {
			inRolledBack(ctx, t, store, func(tx *db.Tx) {
				key := fmt.Sprintf("%s_%d_%d", x, n, round)
				seedRevokeSet(ctx, t, tx, key, n, nil, true)
				measure := func(f func()) { start := time.Now(); f(); *took = time.Since(start) }
				bump := &bumpNew
				if round == 0 {
					oldRevoke(ctx, t, tx, "rs-t0-"+key, "", measure)
					bump = &bumpOld
				} else {
					measure(func() {
						if err := RevokeTeamMachinesPeerCredentialsTx(ctx, tx, "rs-t0-"+key, ""); err != nil {
							t.Fatal(err)
						}
					})
				}
				start := time.Now()
				for range 500 {
					if _, err := tx.Exec(ctx, `UPDATE peer_network_identities SET config_generation=config_generation+1 WHERE user_id=$1 AND endpoint_id=$2`, "rs_a_"+key, "rs_a_"+key+"_m1"); err != nil {
						t.Fatal(err)
					}
				}
				*bump = time.Since(start) / 500
			})
		}
		t.Logf("%d machines: row triggers %v, set %v; one identity bump %v, %v", n, old, now, bumpOld, bumpNew)
		// 100 machines take half the time. 1,000 take as long as the row triggers when those get a good plan (6.6 s and
		// 6.4 s) and a third of it when not, so there only a clear loss counts.
		if n == 100 && now > old || n == 1000 && now > old*3/2 {
			t.Errorf("%d machines took %v, the row triggers took %v", n, now, old)
		}
	}
}

// Revoking 1,000 machines while the revoked sessions' identities are bumped one by one and pairwise in the opposite
// order, and an unrelated account writes: no deadlock reaches the revoke, and the other account never waits for it.
func TestPostgresTeamRevokeSetUnderPeerConfigRefreshes(t *testing.T) {
	ctx, store, x := revokeSetStore(t)
	seed := func(key string, n int) {
		if err := store.InReadCommittedTxUnderSessionLock(ctx, "revoke-set-test", 1, func(ctx context.Context, tx *db.Tx) error {
			seedRevokeSet(ctx, t, tx, key, n, nil, true)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed(x, 1000)
	seed(x+"z", 2)
	t.Cleanup(func() { deleteRevokeSet(t, store, x, x+"z") })
	if _, err := store.SQL().ExecContext(ctx, `ANALYZE paperboat.cli_client_sessions, paperboat.peer_endpoint_certificates, paperboat.peer_network_identities, paperboat.user_machine_access_sessions, paperboat.user_machines`); err != nil {
		t.Fatal(err)
	}
	loadCtx, stop := context.WithCancel(ctx)
	var load sync.WaitGroup
	var mu sync.Mutex
	var slowest time.Duration
	var failures []error
	var refreshes, others int
	for w := range 4 {
		load.Go(func() {
			for i := 0; loadCtx.Err() == nil; i++ {
				lo, hi := (w*251+i)%1000, (w*251+i*7+500)%1000
				_, err := store.SQL().ExecContext(loadCtx, `UPDATE paperboat.peer_network_identities SET config_generation=config_generation+1 WHERE user_id=$1 AND endpoint_id=$2`, "rs_a_"+x, fmt.Sprintf("rs_a_%s_m%d", x, lo))
				if err == nil {
					// Another bulk writer of the same identities: an access session bump, which locks in key order.
					_, err = store.SQL().ExecContext(loadCtx, `UPDATE paperboat.user_machine_access_sessions SET expires_at=expires_at+interval '1 second' WHERE user_id=$1 AND cli_client_session_id=$2 AND state='active'`, "rs_a_"+x, fmt.Sprintf("rs_a_%s_s%d", x, hi))
				}
				mu.Lock()
				refreshes++
				if err != nil && loadCtx.Err() == nil {
					failures = append(failures, err)
				}
				mu.Unlock()
			}
		})
	}
	// The team's machines come online and publish new endpoints, which tells the team, while the revoke holds its row.
	for _, publish := range []func(i int) error{
		func(i int) error { return machineOnline(loadCtx, store, fmt.Sprintf("rs_a_%s_m%d", x, i*13%1000)) },
		func(i int) error {
			return newEndpoints(loadCtx, store, i, "rs_a_"+x, fmt.Sprintf("rs_a_%s_m%d", x, i*17%1000))
		},
	} {
		load.Go(func() {
			for i := 0; loadCtx.Err() == nil; i++ {
				if err := publish(i); err != nil && loadCtx.Err() == nil {
					mu.Lock()
					failures = append(failures, err)
					mu.Unlock()
				}
			}
		})
	}
	load.Go(func() {
		for loadCtx.Err() == nil {
			start := time.Now()
			_, err := store.SQL().ExecContext(loadCtx, `UPDATE paperboat.peer_network_identities SET config_generation=config_generation+1 WHERE user_id=$1 AND endpoint_id=$2`, "rs_a_"+x+"z", "rs_a_"+x+"z_m0")
			mu.Lock()
			others++
			slowest = max(slowest, time.Since(start))
			if err != nil && loadCtx.Err() == nil {
				failures = append(failures, err)
			}
			mu.Unlock()
		}
	})
	time.Sleep(200 * time.Millisecond)
	before := store.TransactionStats().ReadCommitted
	start := time.Now()
	err := store.InReadCommittedTxUnderSessionLock(ctx, "revoke-set-test", 1, func(ctx context.Context, tx *db.Tx) error {
		if _, err := ReadTx(ctx, tx, "rs-t0-"+x); err != nil { // the team's row lock, as revokePeerCredentialsFirst
			return err
		}
		return RevokeTeamMachinesPeerCredentialsTx(ctx, tx, "rs-t0-"+x, "")
	})
	took := time.Since(start)
	stop()
	load.Wait()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("revoke took %v (before %+v, after %+v) beside %d refreshes; another account's %d writes, slowest %v", took, before, store.TransactionStats().ReadCommitted, refreshes, others, slowest)
	for _, err := range failures {
		t.Errorf("a concurrent writer failed: %v", err)
	}
	if store.TransactionStats().ReadCommitted.Retries != before.Retries {
		t.Error("the revoke was retried (deadlock)")
	}
	if slowest > 500*time.Millisecond {
		t.Errorf("another account's write waited %v", slowest)
	}
	var active int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.cli_client_sessions WHERE user_id=$1 AND state='active'`, "rs_a_"+x).Scan(&active); err != nil || active != 0 {
		t.Fatalf("%d sessions still active (%v)", active, err)
	}
}

// machineOnline is what a machine's runtime observation does when it comes online: its row, then its presence.
func machineOnline(ctx context.Context, store *db.DB, machine string) error {
	tx, err := store.SQL().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE paperboat.user_machines SET last_seen_at=now() WHERE id=$1`, machine); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `SELECT paperboat.publish_machines_audience(ARRAY[$1::text],'presence')`, machine); err != nil {
		return err
	}
	return tx.Commit()
}

// newEndpoints is a configuration request with new endpoints; several endpoints are a batch of PublishDueEndpoints.
func newEndpoints(ctx context.Context, store *db.DB, n int, account string, endpoints ...string) error {
	_, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.peer_network_identities SET published_endpoints=ARRAY['192.0.2.1:'||$1::int] WHERE user_id=$2 AND endpoint_id=ANY($3)`, 1000+n%50000, account, endpoints)
	return err
}

// A team write holds the team's row for its whole transaction. What tells the team of a machine's change holds rows that
// write may want next, so it must not wait for the team's row.
func TestPostgresMachineChangesDoNotWaitForATeamWrite(t *testing.T) {
	ctx, store, x := revokeSetStore(t)
	account, team := "rs_a_"+x, "rs-t0-"+x
	if err := store.InReadCommittedTxUnderSessionLock(ctx, "revoke-set-test", 1, func(ctx context.Context, tx *db.Tx) error {
		seedRevokeSet(ctx, t, tx, x, 3, nil, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteRevokeSet(t, store, x) })
	inRolledBack(ctx, t, store, func(tx *db.Tx) {
		if _, err := ReadTx(ctx, tx, team); err != nil {
			t.Fatal(err)
		}
		for name, publish := range map[string]func(context.Context) error{
			"a machine coming online":            func(ctx context.Context) error { return machineOnline(ctx, store, account+"_m0") },
			"a configuration with new endpoints": func(ctx context.Context) error { return newEndpoints(ctx, store, 1, account, account+"_m1") },
			"a batch of due endpoints": func(ctx context.Context) error {
				return newEndpoints(ctx, store, 2, account, account+"_m0", account+"_m1", account+"_m2")
			},
			"folding the topics": func(ctx context.Context) error {
				_, err := store.SQL().ExecContext(ctx, `SELECT paperboat.fold_account_topic_bumps(100000)`)
				return err
			},
		} {
			waiting, done := context.WithTimeout(ctx, 3*time.Second)
			if err := publish(waiting); err != nil {
				t.Errorf("%s waited for the team write: %v", name, err)
			}
			done()
		}
	})
}

func deleteRevokeSet(t *testing.T, store *db.DB, keys ...string) {
	bg, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	for _, key := range keys {
		for _, q := range []string{`DELETE FROM paperboat.user_machine_access_sessions WHERE user_id=$1`, `DELETE FROM paperboat.peer_network_identities WHERE user_id=$1`,
			`DELETE FROM paperboat.peer_endpoint_certificates WHERE user_id=$1`, `DELETE FROM paperboat.cli_client_sessions WHERE user_id=$1`,
			`DELETE FROM paperboat.user_machines WHERE user_id=$1`, `DELETE FROM paperboat.control_environments WHERE owner_user_id=$1`} {
			if _, err := store.SQL().ExecContext(bg, q, "rs_a_"+key); err != nil {
				t.Error(err)
			}
		}
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.team_topic_bumps WHERE team_id IN ('rs-t0-'||$1,'rs-t1-'||$1)`, key)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.team_topic_base WHERE team_id IN ('rs-t0-'||$1,'rs-t1-'||$1)`, key)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id IN ('rs_a_'||$1,'rs_b_'||$1)`, key)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.teams WHERE team_id IN ('rs-t0-'||$1,'rs-t1-'||$1)`, key)
	}
}
