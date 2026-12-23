package tunnelv1

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

func TestIndependentTemporaryTunnelsShareTLSNamespaceWithoutSerializationFailure(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	user, host := f.addAccount(t, "temporary-first")
	other, otherHost := f.addAccount(t, "temporary-second")
	tunnel := "tun_names_tls_" + f.suffix
	f.createTunnel(t, user, host, tunnel, "names-tls")
	hostSuffix := strings.ReplaceAll(f.suffix, "_", "-") + ".example.test"
	conflictHost := "names-conflict-" + hostSuffix
	if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnel_routes
SET protocol='tls',match_hostname=$2,origin_scheme='tcp',path_prefix=NULL,preserve_host=false,
host_override=NULL,public_tcp_listener_id='listener_tls_443',public_tcp_port=443 WHERE tunnel_id=$1`,
		tunnel, conflictHost); err != nil {
		t.Fatal(err)
	}
	insert := func(tx pgx.Tx, id, hostname, account, machine string) error {
		for _, step := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO tunnel_leases(tunnel_id,owner_machine_id,owner_session_id,owner_session_kind,lease_deadline) VALUES($1,$2,'session','foreground',now()+interval '1 hour')`, []any{id, machine}},
			{`INSERT INTO tunnels(id,account_id,name,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$1,'public',$3,'https://'||$4::text,$5,$2)`, []any{id, account, testutil.EndpointID(id), hostname, machine}},
			{`INSERT INTO tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,created_by_actor_id,updated_by_actor_id) VALUES('rte_'||$1::text||'_default',$1,'default','http','managed',$2,'http','127.0.0.1:3000',$3,$3)`, []any{id, hostname, account}},
		} {
			if _, err := tx.Exec(ctx, step.query, step.args...); err != nil {
				return err
			}
		}
		return nil
	}
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := f.database.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(ctx, `SET LOCAL search_path TO paperboat; SET LOCAL enable_seqscan TO off`); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	first, second := begin(), begin()
	if err := insert(first, "temporary_first_"+f.suffix, "temporary-first-"+hostSuffix, user, host); err != nil {
		t.Fatal(err)
	}
	// The competing writer has its snapshot before the first finishes, as it
	// would after checking the owner and the publication plan limit.
	if _, err := second.Exec(ctx, `SELECT pg_current_snapshot()`); err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := insert(second, "temporary_second_"+f.suffix, "temporary-second-"+hostSuffix, other, otherHost); err != nil {
		t.Fatalf("independent insert: %v", err)
	}
	if err := second.Commit(ctx); err != nil {
		t.Fatalf("independent commit: %v", err)
	}

	refused := func(what string, change func(pgx.Tx) error) {
		t.Helper()
		err := change(begin())
		var conflict *pgconn.PgError
		if !errors.As(err, &conflict) || conflict.Code != "23505" || conflict.ConstraintName != "shared_443_hostname_mode_conflict" {
			t.Fatalf("%s: %v", what, err)
		}
	}
	refused("temporary tunnel taking a passthrough hostname", func(tx pgx.Tx) error {
		return insert(tx, "temporary_conflict_"+f.suffix, conflictHost, other, otherHost)
	})
	refused("tunnel moved to a passthrough hostname", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE tunnel_routes SET match_hostname=$2 WHERE tunnel_id=$1`, "temporary_second_"+f.suffix, conflictHost)
		return err
	})
	refused("route taking a temporary tunnel's hostname", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE tunnel_routes SET match_hostname=$2 WHERE tunnel_id=$1`, tunnel, "temporary-second-"+hostSuffix)
		return err
	})

	// A tunnel that ends, or reports itself ready, adds no name: it does not wait for the holder of the names lock.
	holder := begin()
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_xact_lock(1885686843)`); err != nil {
		t.Fatal(err)
	}
	end := begin()
	if _, err := end.Exec(ctx, `SET LOCAL lock_timeout='200ms'`); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{`UPDATE tunnel_leases SET origin_state='ready' WHERE tunnel_id=$1`, `UPDATE tunnel_leases SET end_reason='stopped' WHERE tunnel_id=$1`,
		`UPDATE tunnel_routes SET desired_state='deleted',deleted_at=now() WHERE tunnel_id=$1`, `UPDATE tunnels SET desired_state='deleted',deleted_at=now() WHERE id=$1`} {
		if _, err := end.Exec(ctx, change, "temporary_first_"+f.suffix); err != nil {
			t.Fatalf("%s waited for the names lock: %v", change, err)
		}
	}
	if err := end.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// Its name is free again, and the tunnel cannot come back over the route that took it.
	if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnel_routes SET match_hostname=$2 WHERE tunnel_id=$1`,
		tunnel, "temporary-first-"+hostSuffix); err != nil {
		t.Fatal(err)
	}
	if _, err := begin().Exec(ctx, `UPDATE tunnels SET desired_state='active',deleted_at=NULL WHERE id=$1`, "temporary_first_"+f.suffix); err == nil {
		t.Fatal("an ended tunnel became active again")
	}
}
