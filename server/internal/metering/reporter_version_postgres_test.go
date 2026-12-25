package metering

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// A machine's runtime observation records the client version it runs (the count a release that changes
// client decoding waits on); an observation without a version keeps the last one.
func TestRuntimeObservationRecordsTheReporterVersionOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s := fmt.Sprint(time.Now().UnixNano())
	user, machine := "rv_user_"+s, "rv_machine_"+s
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online) VALUES($2,$1,$2,'rv-'||right($2,6),'linux','amd64','/w','online','occupied',true)`, user, machine); err != nil {
		t.Fatal(err)
	}
	repo := NewRuntimeRepository(store, time.Minute)
	version := func() string {
		t.Helper()
		var v sql.NullString
		if err := store.SQL().QueryRowContext(ctx, `SELECT reporter_version FROM paperboat.user_machines WHERE id=$1`, machine).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v.String
	}
	hash := func() string {
		t.Helper()
		var v sql.NullString
		if err := store.SQL().QueryRowContext(ctx, `SELECT reporter_sha256 FROM paperboat.user_machines WHERE id=$1`, machine).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v.String
	}
	sum := strings.Repeat("ab", 32)
	if err := repo.RecordRuntimeObservation(ctx, RuntimeObservation{EnvironmentID: machine, MachineID: machine, ReporterVersion: "2026.10.25.1", ReporterSHA256: sum}); err != nil {
		t.Fatal(err)
	}
	if got := version(); got != "2026.10.25.1" {
		t.Fatalf("reporter version = %q, want 2026.10.25.1", got)
	}
	if got := hash(); got != sum {
		t.Fatalf("reporter hash = %q, want %q", got, sum)
	}
	if err := repo.RecordRuntimeObservation(ctx, RuntimeObservation{EnvironmentID: machine, MachineID: machine}); err != nil {
		t.Fatal(err)
	}
	if got := version(); got != "2026.10.25.1" || hash() != sum {
		t.Fatalf("an observation without a version or hash cleared it: %q %q", got, hash())
	}
	other := strings.Repeat("cd", 32) // a changed hash alone is written, though nothing else changed
	if err := repo.RecordRuntimeObservation(ctx, RuntimeObservation{EnvironmentID: machine, MachineID: machine, ReporterVersion: "2026.10.25.1", ReporterSHA256: other}); err != nil {
		t.Fatal(err)
	}
	if got := hash(); got != other {
		t.Fatalf("a changed hash was not written: %q", got)
	}

	// The protocol and capability version headers: written on change, kept when absent, and an unchanged heartbeat
	// writes no row version (xmin) at all.
	reported := func() (protocol, capability sql.NullInt32, xmin string) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT reporter_protocol_version,reporter_capability_version,xmin::text FROM paperboat.user_machines WHERE id=$1`, machine).Scan(&protocol, &capability, &xmin); err != nil {
			t.Fatal(err)
		}
		return
	}
	observe := func(protocol, capability int) {
		t.Helper()
		if err := repo.RecordRuntimeObservation(ctx, RuntimeObservation{EnvironmentID: machine, MachineID: machine, ProtocolVersion: protocol, CapabilityVersion: capability}); err != nil {
			t.Fatal(err)
		}
	}
	observe(1, 2)
	protocol, capability, written := reported()
	if protocol.Int32 != 1 || capability.Int32 != 2 {
		t.Fatalf("reported versions = %v %v, want 1 2", protocol, capability)
	}
	observe(1, 2)
	if _, _, again := reported(); again != written {
		t.Fatalf("an unchanged heartbeat wrote the row (xmin %s -> %s)", written, again)
	}
	observe(0, 0)
	if protocol, capability, again := reported(); protocol.Int32 != 1 || capability.Int32 != 2 || again != written {
		t.Fatalf("a heartbeat without the headers changed the row: %v %v xmin %s -> %s", protocol, capability, written, again)
	}
	observe(1, 3) // a changed capability version alone is written
	if _, capability, _ := reported(); capability.Int32 != 3 {
		t.Fatalf("a changed capability version was not written: %v", capability)
	}
	observe(1<<40, 0) // out of range is not reported
	if protocol, _, _ := reported(); protocol.Int32 != 1 {
		t.Fatalf("an out-of-range protocol version was stored: %v", protocol)
	}
}
