package selfhost

import (
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// revokeIneligibleSQL raised relay_revocation_generation alone: an endpoint already fenced at config+1 ended at
// config+2, so its next configuration signed relay grants at config+1, below the floor eligible relays enforce, and an
// unchanged renewal (base == config_generation) could hold it there. Every other writer moves config_generation with
// it; this one now does too, so a signature (at config_generation or above) never falls below the floor.
func TestRevokeIneligibleKeepsConfigGenerationAtTheRelayFloorOnPostgres(t *testing.T) {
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
	ctx := t.Context()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	user := "floor_user_" + randomIdentity()
	cli := "floor_cli_" + randomIdentity()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	t.Cleanup(func() {
		for _, table := range []string{"peer_network_identities", "peer_endpoint_certificates", "cli_client_sessions", "users"} {
			column := "user_id"
			if table == "users" {
				column = "id"
			}
			if _, err := store.SQL().Exec(`DELETE FROM paperboat.`+table+` WHERE `+column+`=$1`, user); err != nil {
				t.Errorf("cleanup %s: %v", table, err)
			}
		}
	})
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'client','floor','desktop','test',ARRAY['machines:connect'],'active',now(),now())`, cli, user)
	exec(`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key)
VALUES(sha256(convert_to('q'||$2,'UTF8')),$1,$2,'cli',1,1,decode(repeat('00',200),'hex'),sha256(convert_to('k'||$2,'UTF8')),now()-interval '1 minute',now()+interval '1 day','key',sha256(convert_to('k'||$2,'UTF8')))`, user, cli)
	exec(`INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,wireguard_public_key,quic_certificate_fingerprint,virtual_address,created_at,updated_at)
VALUES($1,$2,'cli',NULL,1,0,1,sha256(convert_to('wg'||$2,'UTF8')),sha256(convert_to('q'||$2,'UTF8')),('100.74.'||(abs(hashtext($2))%200)||'.9')::inet,now(),now())`, user, cli)
	// A relay fence, as the triggers write it.
	exec(`UPDATE paperboat.peer_network_identities SET relay_revocation_generation=config_generation+1, config_generation=config_generation+1 WHERE user_id=$1`, user)
	exec(`UPDATE paperboat.peer_network_identities SET relay_revocation_generation=config_generation+1 WHERE user_id=$1`, user) // a fence that left config behind by one, as 297's CASE branches can
	read := func() (configGeneration, floor int64) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT config_generation,relay_revocation_generation FROM paperboat.peer_network_identities WHERE user_id=$1 AND endpoint_id=$2`, user, cli).Scan(&configGeneration, &floor); err != nil {
			t.Fatal(err)
		}
		return
	}
	revoke := func() {
		t.Helper()
		tx, err := store.SQL().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err = revokeIneligible(ctx, tx, Scope{Kind: "account", ID: user}); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string) {
		t.Helper()
		held, _ := read() // a grant signed at the current configuration generation
		revoke()
		configGeneration, floor := read()
		if configGeneration < floor || configGeneration <= held {
			t.Fatalf("%s: config_generation %d (held %d) with relay floor %d: the next answer could be unchanged or signed below the floor", step, configGeneration, held, floor)
		}
		if floor <= held {
			t.Fatalf("%s: relay floor %d does not cut the grant held at %d", step, floor, held)
		}
	}
	check("floor above config")
	// The steady state: configuration far ahead of the floor (renewals and peer changes bump only config_generation).
	exec(`UPDATE paperboat.peer_network_identities SET config_generation=10, relay_revocation_generation=1 WHERE user_id=$1`, user)
	check("config ahead of floor (relay removed)")
	check("relay added back")
}
