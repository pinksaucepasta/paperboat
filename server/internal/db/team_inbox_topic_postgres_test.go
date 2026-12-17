package db

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// The team_inbox topic moves for the recipient's machines when a request arrives or its status changes (579), so
// their daemons read the Inbox counts for the menu bar app at once; a write that keeps the status publishes nothing.
func TestTeamInboxTopicMovesOnArrivalAndStatusChangesOnPostgres(t *testing.T) {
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
	conn, err := store.SQL().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s := fmt.Sprint(time.Now().UnixNano())
	user, machine := "it_ti_user_"+s, "it_ti_machine_"+s
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online)
VALUES($1,$2,$1,'linux','amd64','/w','online','occupied',true)`, machine, user)
	// The real trigger function on a table with the columns it reads (an inbox request needs a whole team fixture).
	exec(`CREATE TEMP TABLE team_inbox_probe (status text, recipient_account text, note text)`)
	exec(`CREATE TRIGGER team_inbox_probe AFTER INSERT OR UPDATE ON pg_temp.team_inbox_probe FOR EACH ROW EXECUTE FUNCTION paperboat.publish_team_inbox()`)
	generation := func() (g int64) {
		t.Helper()
		if err := conn.QueryRowContext(ctx, `SELECT coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='team_inbox'),0)`, machine).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	for _, step := range []struct {
		name, query string
		bump        bool
	}{
		{"a request arrives", `INSERT INTO pg_temp.team_inbox_probe VALUES('pending',$1,'')`, true},
		{"the same status written again", `UPDATE pg_temp.team_inbox_probe SET status='pending' WHERE recipient_account=$1`, false},
		{"another column changes", `UPDATE pg_temp.team_inbox_probe SET note='x' WHERE recipient_account=$1`, false},
		{"the request is approved", `UPDATE pg_temp.team_inbox_probe SET status='approved' WHERE recipient_account=$1`, true},
	} {
		before := generation()
		exec(step.query, user)
		if bumped := generation() != before; bumped != step.bump {
			t.Fatalf("%s: topic moved=%v, want %v", step.name, bumped, step.bump)
		}
	}
}
