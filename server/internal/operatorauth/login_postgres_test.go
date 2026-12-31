package operatorauth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// F21-14 (#15): the password is checked outside the row lock, and five wrong
// passwords lock the network they came from, for the right password too, and no other network.
func TestLoginLockoutWithThePasswordCheckedOutsideTheLock(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated remote PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	email := fmt.Sprintf("lockout-%d@example.test", time.Now().UnixNano())
	password := "a sufficiently long operator password"
	encoded, err := credentials.HashPassword(context.Background(), password)
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("op_lockout_%d", time.Now().UnixNano())
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.operator_accounts(id,email,role,password_hash,status) VALUES($1,$2,'admin',$3,'active')`, id, email, encoded); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.operator_sessions WHERE operator_id=$1`, id)
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.operator_accounts WHERE id=$1`, id)
	})
	s := &Service{Store: store}
	for i := range 2 {
		if _, err := s.Login(ctx, email, "wrong password"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("failure %d: %v", i+1, err)
		}
	}
	if _, err := s.Login(ctx, email, password); err != nil {
		t.Fatalf("right password after 2 failures: %v", err)
	}
	var failures int
	if err := store.SQL().QueryRowContext(ctx, `SELECT failed_attempts FROM paperboat.operator_accounts WHERE id=$1`, id).Scan(&failures); err != nil || failures != 0 {
		t.Fatalf("a success did not reset the count: %d %v", failures, err)
	}
	for i := range 5 {
		if _, err := s.Login(ctx, email, "wrong password"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("failure %d: %v", i+1, err)
		}
	}
	if _, err := s.Login(ctx, email, password); !errors.Is(err, ErrLocked) {
		t.Fatalf("a locked network got in with the right password: %v", err)
	}
	if _, err := s.Login(audit.WithClient(ctx, audit.Client{IP: "198.51.100.9"}), email, password); err != nil {
		t.Fatalf("a stranger's wrong passwords kept the operator out on another network: %v", err)
	}

	// Every refusal hashes the password (19 MiB of argon2 memory), so its time does not tell which emails are
	// operators.
	invited := "invited-" + email
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.operator_accounts(id,email,role,password_hash,status) VALUES($1,$2,'admin',$3,'active')`, id+"_invited", invited, unsetPassword); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.operator_accounts WHERE id=$1`, id+"_invited")
	})
	for name, address := range map[string]string{"locked": email, "unknown": "nobody-" + email, "invited": invited} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := s.Login(ctx, address, "wrong password")
		runtime.ReadMemStats(&after)
		if err == nil || after.TotalAlloc-before.TotalAlloc < 19<<20 {
			t.Errorf("%s account: refused without hashing the password (%d bytes, %v)", name, after.TotalAlloc-before.TotalAlloc, err)
		}
	}
}
