package machineevents

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// An account's wait is answered at once by its own audience-wide topics and by the topics of any machine it owns,
// and never by another account's.
func TestAccountWaitSeesItsAccountAndMachinesOnlyOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err = db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	stamp := fmt.Sprint(time.Now().UnixNano())
	mine, other := "acct_wait_mine_"+stamp, "acct_wait_other_"+stamp
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	for _, account := range []string{mine, other} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, account)
		exec(`INSERT INTO paperboat.user_machines (id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,last_seen_at) VALUES ($1,$2,$3,'box','linux','amd64','/workspace','online','occupied',now())`, account+"_m", account, "env_"+account)
		account := account
		t.Cleanup(func() {
			_, _ = database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, account)
		})
	}
	hub := NewHub(database.Pool(), database.Direct())
	go func() {
		for ctx.Err() == nil {
			_ = hub.ListenFor(ctx, 10*time.Second)
		}
	}()
	waitListening(t, ctx, database)
	known := map[string]int64{TopicInventory: 0, TopicTunnels: 0, TopicTeamInbox: 0}
	// Inserting the machine already moved some topics: start from what the account reads now.
	baseline, err := hub.WaitAccount(ctx, mine, known, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for topic, generation := range baseline {
		known[topic] = generation
	}
	wait := func(maxWait time.Duration) <-chan map[string]int64 {
		out := make(chan map[string]int64, 1)
		go func() {
			changed, err := hub.WaitAccount(ctx, mine, known, maxWait)
			if err != nil {
				t.Error(err)
			}
			out <- changed
		}()
		return out
	}

	// Another account's changes, and a topic the caller did not list, do not answer the wait.
	idle := wait(500 * time.Millisecond)
	waitSubscribed(t, hub, accountKey(mine), mine+"_m")
	exec(`SELECT paperboat.publish_machine_topic(ARRAY[$1],'tunnels')`, other+"_m")
	exec(`SELECT paperboat.publish_account_topic(ARRAY[$1],'inventory')`, other)
	exec(`SELECT paperboat.publish_machine_topic(ARRAY[$1],'previews')`, mine+"_m")
	if changed := <-idle; len(changed) != 0 {
		t.Fatalf("woken by another account or an unlisted topic: %v", changed)
	}

	// A topic of an owned machine answers at once.
	machineMoved := wait(MaxWait)
	waitSubscribed(t, hub, accountKey(mine), mine+"_m")
	started := time.Now()
	exec(`SELECT paperboat.publish_machine_topic(ARRAY[$1],'tunnels')`, mine+"_m")
	select {
	case changed := <-machineMoved:
		if changed[TopicTunnels] != known[TopicTunnels]+1 || len(changed) != 1 || time.Since(started) > 3*time.Second {
			t.Fatalf("machine topic: %v after %v (known %v), want tunnels moved by one at once", changed, time.Since(started), known)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a tunnel change on an owned machine never woke the account wait")
	}
	known[TopicTunnels]++

	// An account topic answers at once too.
	accountMoved := wait(MaxWait)
	waitSubscribed(t, hub, accountKey(mine), mine+"_m")
	exec(`SELECT paperboat.publish_account_topic(ARRAY[$1],'inventory')`, mine)
	select {
	case changed := <-accountMoved:
		if changed[TopicInventory] != known[TopicInventory]+1 || len(changed) != 1 {
			t.Fatalf("account topic: %v (known %v), want inventory moved by one only", changed, known)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("an account inventory change never woke the account wait")
	}
}
