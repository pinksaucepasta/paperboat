package machineservices_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// The machine limit refuses the announcement that would exceed it (ErrLimit), the machines within it keep
// refreshing, and listing never fails because of the limit.
func TestAnnounceRefusesPastMachineLimitOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if e := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); e != nil {
		t.Fatal(e)
	}
	store, e := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	if os.Getenv("PAPERBOAT_TEST_SCHEMA_READY") != "1" {
		if e = db.Migrate(context.Background(), store); e != nil {
			t.Fatal(e)
		}
	}
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.MachinesPerService = 2 })
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner := "ml-owner-" + suffix
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := store.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active')`, owner)
	s := machineservices.New(store, "local.example.test")
	announce := func(i int) error {
		t.Helper()
		machine, environment := fmt.Sprintf("ml-machine-%d-%s", i, suffix), fmt.Sprintf("ml-env-%d-%s", i, suffix)
		snapshot := wire.Snapshot{Schema: "paperboat.machine-services/v1", InstallationGeneration: 1, BootID: "boot-012345678901", StartedAt: time.Now().UTC().Add(-time.Minute), Generation: 1, Services: []wire.Port{{Port: 80, AddressFamily: "ipv4"}}}
		_, e := s.RecordMachineServices(ctx, environment, machine, snapshot, time.Now().UTC())
		if e == nil {
			// The announcement must not expire mid-test whatever the database latency.
			exec(`UPDATE paperboat.machine_service_snapshots SET expires_at=now()+interval '1 hour' WHERE machine_id=$1`, machine)
		}
		return e
	}
	add := func(i int) error {
		t.Helper()
		machine, environment := fmt.Sprintf("ml-machine-%d-%s", i, suffix), fmt.Sprintf("ml-env-%d-%s", i, suffix)
		exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, environment, owner)
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,$4,'linux','amd64','/workspace','online','occupied',true,1)`, machine, owner, environment, fmt.Sprintf("box%d", i))
		return announce(i)
	}
	for i := 1; i <= 2; i++ {
		if e := add(i); e != nil {
			t.Fatalf("announce machine %d: %v", i, e)
		}
		if items, e := s.List(ctx, owner); e != nil || len(items) != i {
			t.Fatalf("list with %d machines: items=%d err=%v", i, len(items), e)
		}
	}
	if e := add(3); !errors.Is(e, machineservices.ErrLimit) {
		t.Fatalf("announce machine 3: %v, want ErrLimit", e)
	}
	if items, e := s.List(ctx, owner); e != nil || len(items) != 2 {
		t.Fatalf("list after the refused announcement: items=%d err=%v, want the 2 machines", len(items), e)
	}
	// A machine within the limit keeps refreshing.
	if e := announce(1); e != nil && !errors.Is(e, machineservices.ErrConflict) {
		t.Fatalf("refresh machine 1 at the limit: %v", e)
	}
	// A machine that went offline is replaced, then comes back: its snapshot outlives its presence (LeaseFor), so the
	// refusal of its return must end that snapshot, or it is listed beside its replacement, past the limit.
	exec(`UPDATE paperboat.user_machines SET online=false,state='offline' WHERE id=$1`, fmt.Sprintf("ml-machine-1-%s", suffix))
	if e := announce(3); e != nil {
		t.Fatalf("announce the replacement of an offline machine: %v", e)
	}
	exec(`UPDATE paperboat.user_machines SET online=true,state='online' WHERE id=$1`, fmt.Sprintf("ml-machine-1-%s", suffix))
	if e := announce(1); !errors.Is(e, machineservices.ErrLimit) {
		t.Fatalf("the replaced machine back online: %v, want ErrLimit", e)
	}
	if items, e := s.List(ctx, owner); e != nil || len(items) != 2 {
		t.Fatalf("list after the replaced machine came back: items=%d err=%v, want 2 (the limit)", len(items), e)
	}
	// Listing never fails because of the limit, even when more machines hold services (lowered limit).
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.MachinesPerService = 1 })
	if items, e := s.List(ctx, owner); e != nil || len(items) != 2 {
		t.Fatalf("list above a lowered limit: items=%d err=%v, want both machines", len(items), e)
	}
}
