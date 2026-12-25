package retention

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// A sign-in nobody ended goes 30 days after its last credential ran out. One that ran out since, still works or is a live
// machine's login stays.
func TestExpiredSignInsAreDeletedPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	user := "ret_signin_" + fmt.Sprint(time.Now().UnixNano())
	fixture, err := store.Pool().Begin(ctx) // one transaction: another test's pass must not see half of it
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Rollback(ctx)
	for _, query := range []string{
		`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`,
		`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state) VALUES($1,$1,$1,'linux','amd64','/w','offline','occupied')`,
		`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,user_machine_id)
SELECT $1||k,$1,'pb','ci','server','linux',ARRAY['machines:connect'],'active',now()-interval '200 days',now()-interval '200 days',CASE WHEN k='_machine' THEN $1 END
FROM unnest(ARRAY['_old','_recent','_usable','_access','_machine']) k`,
		`INSERT INTO paperboat.cli_refresh_tokens(token_hash,cli_client_session_id,state,expires_at,created_at)
SELECT 'r'||$1||k,$1||k,'active',e,now()-interval '200 days' FROM (VALUES('_old',now()-interval '40 days'),('_recent',now()-interval '10 days'),
 ('_usable',now()+interval '10 days'),('_access',now()-interval '40 days'),('_machine',now()-interval '40 days')) v(k,e)`,
		`INSERT INTO paperboat.cli_access_tokens(token_hash,cli_client_session_id,expires_at,created_at)
SELECT 'a'||$1||k,$1||k,e,now()-interval '200 days' FROM (VALUES('_old',now()-interval '100 days'),('_access',now()+interval '10 minutes')) v(k,e)`,
	} {
		if _, err := fixture.Exec(ctx, query, user); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	if err := fixture.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, store, config.Default().Retention); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := store.SQL().QueryRowContext(ctx, `SELECT string_agg(replace(id,$1,''),',' ORDER BY id) FROM paperboat.cli_client_sessions WHERE user_id=$1`, user).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if want := "_access,_machine,_recent,_usable"; left != want {
		t.Fatalf("sign-ins left = %s, want %s", left, want)
	}
}
