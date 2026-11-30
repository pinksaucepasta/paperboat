package inspectaccess

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

func TestPostgresIssueRefusesPastActiveCredentialLimit(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() }) // the first cleanup runs last: later cleanups still use store
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	if os.Getenv("PAPERBOAT_TEST_SCHEMA_READY") != "1" {
		if err = db.Migrate(context.Background(), store); err != nil {
			t.Fatal(err)
		}
	}
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.ActiveCredentials = 2 })
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, machine := "usr_ial_"+suffix, "mch_ial_"+suffix
	tunnel, route := "tun_ial_"+suffix, "rte_ial_"+suffix
	endpoint := uuid.NewString()
	now := time.Now().UTC().Truncate(time.Microsecond)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := store.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	t.Cleanup(func() {
		c := context.Background()
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.inspector_credentials WHERE account_id=$1`, owner)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.tunnels WHERE id=$1`, tunnel)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.users WHERE id=$1`, owner)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@test.invalid','active')`, owner)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true)`, machine, owner, "env_ial_"+suffix)
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,created_at,updated_at) VALUES($1,$2,$1,'active','team',1,$3,$4,$6,$2,$5,$5)`, tunnel, owner, "endpoint_"+endpoint, "https://"+endpoint+".tunnels.example.test", now, machine)
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,origin_scheme,origin_address,generation,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at) VALUES($1,$2,'web','http','catch_all','http','127.0.0.1:3000',1,'active',$3,$3,$4,$4)`, route, tunnel, owner, now)

	svc := NewService(store)
	svc.now = func() time.Time { return now }
	issue := func() (IssueResult, error) {
		return svc.Issue(ctx, IssueRequest{AccountID: owner, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route, Action: "inspect", TTL: 5 * time.Minute})
	}
	var first IssueResult
	for i := 1; i <= 2; i++ {
		out, err := issue()
		if err != nil {
			t.Fatalf("credential %d of 2: %v", i, err)
		}
		if i == 1 {
			first = out
		}
	}
	if out, err := issue(); !errors.Is(err, ErrCapacity) || out.Token != "" {
		t.Fatalf("third credential: minted=%t err=%v, want ErrCapacity", out.Token != "", err)
	}
	var stored int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.inspector_credentials WHERE account_id=$1`, owner).Scan(&stored); err != nil || stored != 2 {
		t.Fatalf("stored credentials=%d err=%v, want 2", stored, err)
	}
	// Only live credentials count: revoking one frees its place.
	if err := svc.RevokeCredential(ctx, owner, first.CredentialID); err != nil {
		t.Fatal(err)
	}
	if _, err := issue(); err != nil {
		t.Fatalf("issue after a revocation: %v", err)
	}
}
