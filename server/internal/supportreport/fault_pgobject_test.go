package supportreport

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// G-23: a unique violation logged only "constraint <value>", so the race could not be placed. The constraint and
// table are identifiers and are logged as their own fields; a value that is not identifier-shaped is dropped.
func TestFaultNamesPostgresConstraintAndTable(t *testing.T) {
	err := fmt.Errorf("load: %w", &pgconn.PgError{Code: "23505", Message: "duplicate key value violates unique constraint \"billing_workspace_usage_periods_pkey\"", ConstraintName: "billing_workspace_usage_periods_pkey", TableName: "billing_workspace_usage_periods"})
	f := ProjectFault(context.Background(), "server", "http_billing", "http_handler", "billing_unavailable", err)
	if f.PGConstraint != "billing_workspace_usage_periods_pkey" || f.PGTable != "billing_workspace_usage_periods" {
		t.Fatalf("pg object = %q/%q", f.PGConstraint, f.PGTable)
	}
	attrs := fmt.Sprintln(f.LogAttrs()...)
	if want := "pg_constraint billing_workspace_usage_periods_pkey"; !strings.Contains(attrs, want) {
		t.Fatalf("log attrs %q lack %q", attrs, want)
	}
	bad := ProjectFault(context.Background(), "server", "op", "stage", "code", &pgconn.PgError{Code: "23505", ConstraintName: "x' OR secret@example.test", TableName: "t"})
	if bad.PGConstraint != "" || bad.PGTable != "t" {
		t.Fatalf("non-identifier kept: %q/%q", bad.PGConstraint, bad.PGTable)
	}
}
