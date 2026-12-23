package tunnelv1

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestIndependentPreviewInsertsShareTLSNamespaceWithoutSerializationFailure(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	user, host := f.addAccount(t, "preview-first")
	other, otherHost := f.addAccount(t, "preview-second")
	tunnel := "tun_preview_tls_" + f.suffix
	f.createTunnel(t, user, host, tunnel, "preview-tls")
	hostSuffix := strings.ReplaceAll(f.suffix, "_", "-") + ".example.test"
	conflictHost := "preview-conflict-" + hostSuffix
	if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnel_routes
SET protocol='tls',match_hostname=$2,origin_scheme='tcp',path_prefix=NULL,preserve_host=false,
host_override=NULL,public_tcp_listener_id='listener_tls_443',public_tcp_port=443 WHERE tunnel_id=$1`,
		tunnel, conflictHost); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO preview_leases(id,endpoint,account_id,actor_id,owner_machine_id,
owner_session_id,owner_session_kind,target_scheme,target_address,access_mode,lease_deadline)
VALUES($1,'https://'||$2,$3,$3,$4,'session_preview','foreground','http','127.0.0.1:3000','public',now()+interval '1 hour')`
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
	if _, err := first.Exec(ctx, insert, "preview_first_"+f.suffix, "preview-first-"+hostSuffix, user, host); err != nil {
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
	if _, err := second.Exec(ctx, insert, "preview_second_"+f.suffix, "preview-second-"+hostSuffix, other, otherHost); err != nil {
		t.Fatalf("independent preview insert: %v", err)
	}
	if err := second.Commit(ctx); err != nil {
		t.Fatalf("independent preview commit: %v", err)
	}

	refused := func(what, statement string, args ...any) {
		t.Helper()
		_, err := begin().Exec(ctx, statement, args...)
		var conflict *pgconn.PgError
		if !errors.As(err, &conflict) || conflict.Code != "23505" || conflict.ConstraintName != "shared_443_hostname_mode_conflict" {
			t.Fatalf("%s: %v", what, err)
		}
	}
	refused("preview taking a passthrough hostname", insert, "preview_conflict_"+f.suffix, conflictHost, other, otherHost)
	refused("preview moved to a passthrough hostname", `UPDATE preview_leases SET endpoint='https://'||$2 WHERE id=$1`,
		"preview_second_"+f.suffix, conflictHost)
	refused("route taking a preview's hostname", `UPDATE tunnel_routes SET match_hostname=$2 WHERE tunnel_id=$1`,
		tunnel, "preview-second-"+hostSuffix)

	// A preview that ends, or reports itself ready, adds no name: it does not wait for the holder of the names lock.
	holder := begin()
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_xact_lock(1885686843)`); err != nil {
		t.Fatal(err)
	}
	end := begin()
	if _, err := end.Exec(ctx, `SET LOCAL lock_timeout='2s'`); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{`origin_state='ready',terminal_state=terminal_state`, `terminal_state='stopped',stopped_at=now()`} {
		if _, err := end.Exec(ctx, `UPDATE preview_leases SET `+change+` WHERE id=$1`, "preview_first_"+f.suffix); err != nil {
			t.Fatalf("%s waited for the names lock: %v", change, err)
		}
	}
	if err := end.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// Its name is free again, and the preview cannot come back over the route that took it.
	if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnel_routes SET match_hostname=$2 WHERE tunnel_id=$1`,
		tunnel, "preview-first-"+hostSuffix); err != nil {
		t.Fatal(err)
	}
	refused("ended preview made active again", `UPDATE preview_leases SET terminal_state='active',stopped_at=NULL WHERE id=$1`,
		"preview_first_"+f.suffix)
}
