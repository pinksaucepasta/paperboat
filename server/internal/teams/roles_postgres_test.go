package teams

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// TestRoleMatrixMatchesSQL keeps paperboat.team_role_allows equal to Allowed.
func TestRoleMatrixMatchesSQL(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	for _, role := range append(Roles, "stranger") {
		for _, p := range append(Permissions, "unknown") {
			var got bool
			if err := store.SQL().QueryRowContext(ctx, `SELECT paperboat.team_role_allows($1,$2)`, role, string(p)).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if want := Allowed(role, p); got != want {
				t.Errorf("SQL team_role_allows(%q, %q) = %v, Go = %v", role, p, got, want)
			}
		}
	}
}

func TestTeamMemberIDsWithPermissionOnPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	suffix := time.Now().UnixNano()
	team := fmt.Sprintf("notice_team_%d", suffix)
	ids := []string{
		fmt.Sprintf("notice_owner_%d", suffix), fmt.Sprintf("notice_admin_%d", suffix),
		fmt.Sprintf("notice_billing_%d", suffix), fmt.Sprintf("notice_member_%d", suffix),
		fmt.Sprintf("notice_suspended_%d", suffix), fmt.Sprintf("notice_removed_%d", suffix),
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	for i, id := range ids {
		status := "active"
		if i == 4 {
			status = "suspended"
		}
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test',$2)`, id, status)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, ids[0])
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES
($1,$2,1,'member',true),($1,$3,1,'admin',true),($1,$4,1,'billing',true),($1,$5,1,'member',true),($1,$6,1,'admin',true),($1,$7,1,'admin',false)`,
		team, ids[0], ids[1], ids[2], ids[3], ids[4], ids[5])
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.team_members WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=ANY($1::text[])`, ids)
	})

	recipients := func(permission string) []string {
		t.Helper()
		rows, err := store.SQL().QueryContext(ctx, `SELECT recipient.account_id FROM paperboat.team_member_ids_with_permission($1,$2) recipient(account_id) ORDER BY 1`, team, permission)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var account string
			if err := rows.Scan(&account); err != nil {
				t.Fatal(err)
			}
			got = append(got, account)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for permission, want := range map[string][]string{
		"settings.manage": {ids[0], ids[1]},
		"billing.manage":  {ids[0], ids[2]},
		"audit.stream":    {ids[0], ids[1]},
	} {
		slices.Sort(want)
		if got := recipients(permission); !reflect.DeepEqual(got, want) {
			t.Errorf("%s recipients = %v, want %v", permission, got, want)
		}
	}
}
