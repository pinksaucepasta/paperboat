package usermachines

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/helperruntime"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// seedTerminalNoise gives the account `machines` extra machines with 2 sessions each, the fixture machine `sessions` sessions,
// and `others` other accounts with 3 machines x 3 sessions: the shape of a production database for the list/descriptor cost tests.
func seedTerminalNoise(t *testing.T, f workspaceMachineFixture, machines, sessions, others int) {
	t.Helper()
	pre := "tl" + f.suffix
	ctx := context.Background()
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for _, q := range []string{
			`DELETE FROM paperboat.user_machine_terminal_sessions WHERE id LIKE $1`,
			`DELETE FROM paperboat.user_machines WHERE id LIKE $1`,
			`DELETE FROM paperboat.users WHERE id LIKE $1`,
		} {
			if _, err := f.store.SQL().ExecContext(c, q, pre+"%"); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT $1||'u'||g,$1||'u'||g,$1||'u'||g||'@invalid.test','active' FROM generate_series(1,$2::int) g`, []any{pre, others}},
		{`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
SELECT $1||'m'||g||'_'||o,$1||'u'||g,$1||'e'||g||'_'||o,'linux','amd64','/workspace','online','occupied',true,ARRAY['terminal_host'],ARRAY['terminal_host'] FROM generate_series(1,$2::int) g, generate_series(1,3) o`, []any{pre, others}},
		{`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
SELECT $1||'x'||g,$2,$1||'ex'||g,'linux','amd64','/workspace','online','occupied',true,ARRAY['terminal_host'],ARRAY['terminal_host'] FROM generate_series(1,$3::int) g`, []any{pre, f.account, machines}},
		{`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name,idempotency_key,launch_cwd,runtime_state)
SELECT $1||'s'||g||'_'||o||'_'||s,$1||'m'||g||'_'||o,$1||'u'||g,'s'||s,$1||'s'||g||'_'||o||'_'||s,'/workspace','running' FROM generate_series(1,$2::int) g, generate_series(1,3) o, generate_series(1,3) s`, []any{pre, others}},
		{`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name,idempotency_key,launch_cwd,runtime_state)
SELECT $1||'sx'||g||'_'||s,$1||'x'||g,$2,'s'||s,$1||'sx'||g||'_'||s,'/workspace','running' FROM generate_series(1,$3::int) g, generate_series(1,2) s`, []any{pre, f.account, machines}},
		{`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name,idempotency_key,launch_cwd,runtime_state)
SELECT $1||'sf'||g,$3,$2,'f'||g,$1||'sf'||g,'/workspace','running' FROM generate_series(1,$4::int) g`, []any{pre, f.account, f.machine, sessions}},
		{`ANALYZE paperboat.user_machine_terminal_sessions`, nil},
		{`ANALYZE paperboat.user_machines`, nil},
	} {
		if _, err := f.store.SQL().ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
}

// delayedRuntime answers a host snapshot after a fixed latency, like a real host behind an edge.
type delayedRuntime struct {
	terminalIdentificationRuntime
	delay time.Duration
}

func (r *delayedRuntime) Terminal(ctx context.Context, route, credential, operation, session, operationID string) (helperruntime.Snapshot, error) {
	select {
	case <-time.After(r.delay):
	case <-ctx.Done():
		return helperruntime.Snapshot{}, ctx.Err()
	}
	return r.terminalIdentificationRuntime.Terminal(ctx, route, credential, operation, session, operationID)
}

// CreateTerminal starts a shell after the same latency (a real create took p50 2.6 s on production).
func (r *delayedRuntime) CreateTerminal(ctx context.Context, route, credential, session, operationID, name, cwd string) (helperruntime.Snapshot, error) {
	r.calls.Add(1)
	select {
	case <-time.After(r.delay):
	case <-ctx.Done():
		return helperruntime.Snapshot{}, ctx.Err()
	}
	return helperruntime.Snapshot{ID: session, Name: name, State: "running", Generation: 1}, nil
}

// A list is database work only: with 200 + 900 other machines and 120 sessions on this one, and a host 80 ms away that
// is never asked.
func TestTerminalListCostPostgres(t *testing.T) {
	f, _, signer := newWorkspaceDescriptorFixture(t)
	seedTerminalNoise(t, f, 200, 120, 300)
	runtime := &delayedRuntime{terminalIdentificationRuntime: terminalIdentificationRuntime{signer: signer, multiple: true}, delay: 80 * time.Millisecond}
	f.service.controlRuntime = runtime
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	start := time.Now()
	items, total, err := f.service.ListTerminalSessionInventory(ctx, f.account, f.machine, InventoryOptions{Limit: 50})
	elapsed := time.Since(start)
	t.Logf("%d of %d sessions in %v", len(items), total, elapsed)
	if err != nil || total < 120 || len(items) != 50 || elapsed > 250*time.Millisecond {
		t.Fatalf("list: %d of %d in %v err=%v", len(items), total, elapsed, err)
	}
	start = time.Now()
	catalog, _, err := f.service.TerminalSessionInventory(ctx, f.account, InventoryOptions{Limit: 200})
	t.Logf("catalog of %d in %v", len(catalog), time.Since(start))
	if err != nil || len(catalog) != 200 || runtime.calls.Load() != 0 {
		t.Fatalf("catalog: %d, %d host calls, err=%v", len(catalog), runtime.calls.Load(), err)
	}
}

func TestTerminalDescriptorCostPostgres(t *testing.T) {
	f, source, _ := newWorkspaceDescriptorFixture(t)
	seedTerminalNoise(t, f, 200, 120, 300)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	// The new session's create is still pending and the host takes 2 s to start a shell: the descriptor leaves the
	// create to the CLI's create-or-get on attach instead of waiting for it.
	runtime := &delayedRuntime{delay: 2 * time.Second}
	f.service.controlRuntime = runtime
	session, err := f.service.CreateTerminalSession(ctx, f.account, f.machine, "descriptor", "descriptor_cost"+f.suffix)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		var pending bool
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.user_machine_terminal_session_operations WHERE terminal_session_id=$1 AND operation='create' AND state='pending')`, session.ID).Scan(&pending); err != nil || !pending || runtime.calls.Load() != 0 {
			t.Fatalf("create pending for the worker = %t, host calls = %d, err = %v", pending, runtime.calls.Load(), err)
		}
	}()
	for i := 0; i < 3; i++ {
		start := time.Now()
		d, err := f.service.ConnectTerminalSession(ctx, f.account, source, f.machine, "cli_"+f.suffix, session.ID)
		elapsed := time.Since(start)
		t.Logf("descriptor %d: %v", i, elapsed)
		// Waiting for the host's shell start would take runtime.delay (2 s); the database work around it is ~25 ms
		// and grows with the noise rows earlier iterations leave behind (435 ms under -race on 2 cores), so the bound is
		// half the host's delay: the property is "does not wait for the host", not a latency budget.
		if err != nil || !d.Connectable || elapsed > runtime.delay/2 {
			t.Fatalf("descriptor %d: connectable=%t in %v err=%v", i, d.Connectable, elapsed, err)
		}
	}
}
