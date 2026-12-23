// Package audittest fills the audit log of a throwaway test database with events that look like real ones.
package audittest

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Log is what Seed writes: Events events of each workspace ("" is none), evenly over the last Days days.
type Log struct {
	Workspaces, Accounts []string
	Events, Days         int
}

// Machine and Token are the i-th machine and the i-th actor token of the events; token 0 is none.
func Machine(i int) string { return "machine_" + id("m", i%7) }
func Token(i int) string {
	return []string{"", "apitok_" + id("t", 1), "recipe_" + id("t", 2)}[i%3]
}

var names = []string{"build box", "Émile's laptop", "ΑΘΗΝΑ-01", "über_server", "100%", `back\slash`, "line\nbreak", "\x01odd", "web"}

func id(kind string, n int) string {
	return uuid.NewSHA1(uuid.Nil, fmt.Appendf(nil, "%s%d", kind, n)).String()
}

// Seed inserts the events as they are, without the triggers that derive the workspace and the actor's e-mail.
func (l Log) Seed(t testing.TB, store *db.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	r := rand.New(rand.NewSource(1))
	random := func() string { return uuid.Must(uuid.NewRandomFromReader(r)).String() }
	types := audit.TypesIn("other") // the whole catalog
	total := l.Events * len(l.Workspaces)
	start, step := time.Now().Add(-time.Duration(l.Days)*24*time.Hour), time.Duration(l.Days)*24*time.Hour/time.Duration(total)
	columns := []string{"id", "actor_user_id", "actor_type", "event_type", "resource_type", "resource_id", "idempotency_key", "metadata", "created_at", "account_id",
		"actor_id", "change_type", "outcome", "request_id", "correlation_id", "source_machine_id", "cursor_sequence", "activity_workspace_id", "activity_machine_id",
		"activity_machine_name", "activity_target_name", "actor_email", "actor_token_id", "result", "reason", "client_ip", "user_agent",
		"note", "targets", "changes"}
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	row := func(n int) ([]any, error) {
		who := r.Intn(len(l.Accounts))
		account, machine, request, operation := l.Accounts[who], r.Intn(7), "req_"+random(), "op_"+random()
		email, target := fmt.Sprintf("Person.%d@Example.test", who), names[machine]
		e := map[string]any{"id": "event_" + random(), "actor_user_id": account, "actor_type": "user", "actor_email": email, "change_type": "legacy", "outcome": "changed",
			"result": "success", "activity_workspace_id": null(l.Workspaces[n%len(l.Workspaces)]), "activity_machine_id": Machine(machine), "activity_machine_name": names[machine],
			"client_ip": fmt.Sprintf("203.0.113.%d", who), "user_agent": "pb/1.4.2 (linux; amd64)", "resource_type": "machine_access", "resource_id": Machine(machine),
			// Transactions commit in nearly the order of their sequence numbers.
			"cursor_sequence": int64(n*2 + 1000), "created_at": start.Add(time.Duration(n)*step - time.Duration(r.Intn(5000))*time.Millisecond).Truncate(time.Microsecond)}
		var metadata map[string]any
		switch kind := r.Intn(100); {
		case kind < 35:
			access := "access_" + random()
			e["event_type"], e["idempotency_key"] = "machine.access_started", access
			metadata = map[string]any{"capability": "terminal", "scope_set": true, "scope_team": "team", "capabilities": []string{"terminal"}, "access_session_id": access,
				"cli_client_session_id": "clisession_" + id("c", who), "operation_id": operation, "workspace": "team", "request_id": request}
		case kind < 61:
			e["event_type"], e["idempotency_key"], e["client_ip"], e["user_agent"] = "machine.access_ended", "offline:"+random(), nil, nil
			metadata = map[string]any{"capability": "exec", "scope_set": false, "origin": "online", "peer_endpoint_id": "pep_" + id("p", who), "peer_account_id": account,
				"occurred_at": e["created_at"], "installation_generation": 1, "operation_id": operation, "outcome": "completed", "duration_ms": r.Intn(90000), "exit_code": 0}
		case kind < 88:
			e["event_type"], e["idempotency_key"] = []string{"tunnel.started", "tunnel.published", "tunnel.stopped"}[r.Intn(3)], random()
			e["resource_type"], e["resource_id"], target = "preview_lease", "preview_"+random(), "https://p-"+random()[:8]+".example.test"
			e["account_id"], e["actor_id"], e["request_id"], e["correlation_id"], e["source_machine_id"] = account, account, request, "corr_"+random(), Machine(machine)
			metadata = map[string]any{"generation": 1, "state": "ready"}
		default:
			e["event_type"], e["resource_type"], e["resource_id"] = types[r.Intn(len(types))], []string{"team", "user", "user_machine"}[r.Intn(3)], id("r", r.Intn(9))
			e["actor_token_id"] = null(Token(r.Intn(3)))
			metadata = map[string]any{"name": names[r.Intn(len(names))], "request_id": request}
			switch r.Intn(4) {
			case 0:
				e["result"], e["reason"] = "denied", "policy"
			case 1:
				e["event_type"], e["outcome"] = "test.unlisted", "unchanged"
			case 2:
				// What staff did to something of this workspace.
				e["event_type"], e["actor_type"], e["actor_user_id"], e["actor_email"], e["note"] = "tunnel.paused", "admin", "operator_"+id("o", r.Intn(3)), "staff@example.test", "ticket 12"
				e["targets"] = `[{"type":"machine","id":"` + Machine(r.Intn(7)) + `","name":"db"}]`
				e["changes"] = `[{"field":"state","before":"active","after":"paused"}]`
			case 3:
				e["actor_type"], e["actor_user_id"], e["actor_email"], e["activity_machine_id"], e["activity_machine_name"], target = "system", nil, nil, nil, nil, ""
			}
		}
		e["activity_target_name"] = null(target)
		raw, err := json.Marshal(metadata)
		e["metadata"] = raw
		values := make([]any, len(columns))
		for i, c := range columns {
			values[i] = e[c]
		}
		return values, err
	}
	conn, err := store.Direct().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role=replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"paperboat", "audit_events"}, columns, pgx.CopyFromSlice(total, row)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT setval('paperboat.audit_events_cursor_sequence_seq',$1)`, total*2+2000); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `ANALYZE paperboat.audit_events`); err != nil {
		t.Fatal(err)
	}
}

// AgeAndPack makes every event of the log 20 days older and packs what can be packed.
func AgeAndPack(t testing.TB, store *db.DB) {
	t.Helper()
	ctx := context.Background()
	if err := store.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role=replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE audit_events SET created_at=created_at-interval '20 days'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	PackAll(t, store)
}

// PackAll packs what can be packed.
func PackAll(t testing.TB, store *db.DB) {
	t.Helper()
	for {
		n, err := audit.Pack(context.Background(), store)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}
