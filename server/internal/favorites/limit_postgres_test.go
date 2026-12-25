package favorites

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
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func TestPostgresSetRefusesPastFavoriteLimit(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run favorite integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.Favorites = 2 })

	// Unscoped and workspace-scoped Set have separate check sites.
	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"unscoped", ctx},
		{"scoped", workspace.WithContext(ctx, workspace.Scope{ID: "personal"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			suffix := fmt.Sprint(time.Now().UnixNano())
			user := "fav_limit_user_" + suffix
			if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active')`, user); err != nil {
				t.Fatal(err)
			}
			var machines []string
			for i := range 3 {
				id := fmt.Sprintf("fav_limit_machine_%d_%s", i, suffix)
				if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true)`, id, user, "env_"+id); err != nil {
					t.Fatal(err)
				}
				machines = append(machines, id)
			}
			service := NewService(store)
			for _, id := range machines[:2] {
				if err := service.Set(tc.ctx, user, "machine", id, true); err != nil {
					t.Fatalf("favorite within limit: %v", err)
				}
			}
			if err := service.Set(tc.ctx, user, "machine", machines[2], true); !errors.Is(err, ErrLimit) {
				t.Fatalf("third favorite: err=%v, want ErrLimit", err)
			}
			items, err := service.List(tc.ctx, user)
			if err != nil || len(items) != 2 {
				t.Fatalf("favorites after refusal=%d err=%v, want 2", len(items), err)
			}
			// Setting an existing favorite again at the cap is not a new one.
			if err := service.Set(tc.ctx, user, "machine", machines[0], true); err != nil {
				t.Fatalf("repeat favorite at the limit: %v", err)
			}
			// The favorite of a deleted machine takes no place.
			if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET deleted_at=now() WHERE id=$1`, machines[0]); err != nil {
				t.Fatal(err)
			}
			if err := service.Set(tc.ctx, user, "machine", machines[2], true); err != nil {
				t.Fatalf("favorite in the place of a deleted machine: %v", err)
			}
			// Nor does that of a closed terminal.
			session := machines[1] + ":fav-closed"
			if _, err := store.SQL().ExecContext(ctx, `DELETE FROM paperboat.user_favorites WHERE user_id=$1 AND resource_id=$2`, user, machines[1]); err != nil {
				t.Fatal(err)
			}
			if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_favorites(user_id,kind,resource_id) VALUES($1,'session',$2)`, user, session); err != nil {
				t.Fatal(err)
			}
			if err := service.Set(tc.ctx, user, "machine", machines[1], true); err != nil {
				t.Fatalf("favorite in the place of a closed terminal: %v", err)
			}
		})
	}
}
