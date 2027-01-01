package db

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// A presence flip (online <-> offline) must not bump the inventory topic of the machine's audience; a change
// of name, membership or lifecycle (first online, rename, seat, revoke) must. A changed set of observed
// capabilities does too (173: one rule computes the set for both writers).
func TestInventoryTopicIgnoresPresenceFlipsOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	s := fmt.Sprint(time.Now().UnixNano())
	user, flipping, peer := "it_user_"+s, "it_flip_"+s, "it_peer_"+s
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	for _, id := range []string{flipping, peer} {
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online)
VALUES($1,$2,$1,$3,'linux','amd64','/w','offline','occupied',false)`, id, user, "it-"+id[3:7]+fmt.Sprint(len(id)))
	}
	generation := func() int64 {
		t.Helper()
		var g int64
		if err := store.SQL().QueryRowContext(ctx, `SELECT (coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='inventory'),0)+coalesce((SELECT generation FROM paperboat.account_topic_generations WHERE account_id=(SELECT user_id FROM paperboat.user_machines WHERE id=$1) AND topic='inventory'),0))`, peer).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	step := func(name, update string, wantBump bool) {
		t.Helper()
		before := generation()
		exec(update, flipping)
		bumped := generation() != before
		if bumped != wantBump {
			t.Fatalf("%s: peer's inventory topic bumped=%v, want %v", name, bumped, wantBump)
		}
	}
	// A paired machine starts offline and never seen (CreateEnrolledMachine); heartbeats set last_seen_at.
	step("first online after pairing", `UPDATE paperboat.user_machines SET state='online',online=true,last_seen_at=now() WHERE id=$1`, true)
	step("goes offline", `UPDATE paperboat.user_machines SET state='offline',online=false WHERE id=$1`, false)
	step("back online", `UPDATE paperboat.user_machines SET state='online',online=true,last_seen_at=now() WHERE id=$1`, false)
	step("online flag only", `UPDATE paperboat.user_machines SET online=false WHERE id=$1`, false)
	// One rule writes observed capabilities (172): a changed set moves the topic, the same set does not.
	step("capabilities observed", `UPDATE paperboat.user_machines SET observed_capabilities=ARRAY['file_receive','terminal_host'] WHERE id=$1`, true)
	step("same capabilities reordered", `UPDATE paperboat.user_machines SET observed_capabilities=ARRAY['terminal_host','file_receive'] WHERE id=$1`, false)
	// A lease the server adds after pairing (backfill) reaches the running daemon through its inventory topic.
	step("local-address lease added", `SELECT paperboat.ensure_machine_address_leases((SELECT user_id FROM paperboat.user_machines WHERE id=$1), ARRAY[$1]::text[])`, true)
	step("ENV key registered", `INSERT INTO paperboat.environment_vault_hosts(machine_id,account_id,installation_generation,host_key_generation,host_public) SELECT id,user_id,1,1,decode(repeat('01',1216),'hex') FROM paperboat.user_machines WHERE id=$1`, true)
	step("rename", `UPDATE paperboat.user_machines SET alias='renamed-machine' WHERE id=$1`, true)
	step("seat released", `UPDATE paperboat.user_machines SET seat_state='released' WHERE id=$1`, true)
	step("revoked", `UPDATE paperboat.user_machines SET state='revoked',revoked_at=now() WHERE id=$1`, true)
}

// A machine's changed service snapshot moves the machine_services topic of its audience, not their inventory:
// the machine list carries no services.
func TestServiceSnapshotChangesMoveTheirOwnTopicOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	s := fmt.Sprint(time.Now().UnixNano())
	user, host, peer := "st_user_"+s, "st_host_"+s, "st_peer_"+s
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	for i, id := range []string{host, peer} {
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online)
VALUES($1,$2,$1,$3,'linux','amd64','/w','online','occupied',true)`, id, user, fmt.Sprintf("st-%d", i))
	}
	generation := func(topic string) int64 {
		t.Helper()
		var g int64
		if err := store.SQL().QueryRowContext(ctx, `SELECT (coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic=$2::text),0)+coalesce((SELECT generation FROM paperboat.account_topic_generations WHERE account_id=(SELECT user_id FROM paperboat.user_machines WHERE id=$1) AND topic=$2::text),0))`, peer, topic).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	inventory, services := generation("inventory"), generation("machine_services")
	exec(`INSERT INTO paperboat.machine_service_snapshots(machine_id,installation_generation,boot_id,started_at,generation,services,expires_at,updated_at)
VALUES($1,1,'boot-012345678901',now(),1,'[{"port":3000,"address_family":"ipv4"}]',now()+interval '30 seconds',now())`, host)
	exec(`UPDATE paperboat.machine_service_snapshots SET services='[{"port":3000,"address_family":"ipv4"},{"port":8080,"address_family":"ipv4"}]',generation=2 WHERE machine_id=$1`, host)
	if got := generation("inventory"); got != inventory {
		t.Fatalf("service snapshot changes moved the peer's inventory topic %d -> %d", inventory, got)
	}
	if got := generation("machine_services"); got < services+2 {
		t.Fatalf("machine_services topic %d -> %d, want two moves (insert and change)", services, got)
	}
}
