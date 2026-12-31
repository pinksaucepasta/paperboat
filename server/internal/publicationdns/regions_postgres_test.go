package publicationdns

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// A self-hosted workspace's domains point at one name under base (never IP addresses), and WorkspaceTargetTx returns
// ErrSelfhostPlacementRequired until that name is published with at least one address. A workspace on Paperboat's edges has its name too, which the wildcard answers.
func TestWorkspaceTargetUsesOnePublishedName(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	ctx := t.Context()
	if err = db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	stamp := strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	account, managedAccount := "pubdns_"+stamp, "pubdns_m_"+stamp
	const base = "tunnels.example.test"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	var label, managedName string
	if err = database.SQL().QueryRowContext(ctx, `SELECT paperboat.own_workspace_label_v1('account',$1),paperboat.own_workspace_label_v1('account',$2)||'.'||$3::text`, account, managedAccount, base).Scan(&label, &managedName); err != nil {
		t.Fatal(err)
	}
	ownName := label + "." + base
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM paperboat.edge_dns_publications WHERE hostname=$1`,
			`DELETE FROM paperboat.workspace_edge_sets WHERE scope_id IN ($1,$2)`,
			`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id IN ($1,$2)`,
			`DELETE FROM paperboat.selfhost_installations WHERE scope_id=$1`,
			`DELETE FROM paperboat.control_tunnel_nodes WHERE id LIKE $1`,
			`DELETE FROM paperboat.users WHERE id IN ($1,$2)`,
		} {
			switch {
			case strings.Contains(q, "edge_dns_publications"):
				_, _ = database.SQL().ExecContext(ctx, q, ownName)
			case strings.Contains(q, "control_tunnel_nodes"):
				_, _ = database.SQL().ExecContext(ctx, q, "pubdns_%"+stamp)
			case strings.Contains(q, "$2"):
				_, _ = database.SQL().ExecContext(ctx, q, account, managedAccount)
			default:
				_, _ = database.SQL().ExecContext(ctx, q, account)
			}
		}
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active'),($2,$2,$2||'@example.test','active')`, account, managedAccount)
	exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'tunnel','self-hosted-only','{}')`, account)
	lookup := func(acct string) (string, error) {
		var target string
		err := database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			var inner error
			target, inner = WorkspaceTargetTx(ctx, tx, acct, sql.NullString{}, base)
			return inner
		})
		return target, err
	}
	if got, err := lookup(managedAccount); err != nil || got != managedName {
		t.Fatalf("managed target = %q, %v; want %q", got, err, managedName)
	}
	if got, err := lookup(account); !errors.Is(err, ErrSelfhostPlacementRequired) {
		t.Fatalf("unpublished own target = %q, %v; want ErrSelfhostPlacementRequired", got, err)
	}
	exec(`INSERT INTO paperboat.edge_dns_publications(hostname,owner_id,resource_generation,readiness_version,observed_at,publication_generation,desired_addresses,provider_records,state,created_at,updated_at)
VALUES($1,$2,1,'test',now(),1,'[]'::jsonb,'[]'::jsonb,'verified',now(),now())`, ownName, "tunnel_region:"+label)
	if got, err := lookup(account); !errors.Is(err, ErrSelfhostPlacementRequired) {
		t.Fatalf("empty own target = %q, %v; want ErrSelfhostPlacementRequired", got, err)
	}
	exec(`UPDATE paperboat.edge_dns_publications SET desired_addresses='["192.0.2.1","192.0.2.2"]'::jsonb WHERE hostname=$1`, ownName)
	if got, err := lookup(account); err != nil || got != ownName {
		t.Fatalf("published own target = %q, %v; want %q", got, err, ownName)
	}
}
