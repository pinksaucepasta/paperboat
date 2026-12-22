package usermachines

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// The app list pages by keyset in last-seen order (never seen last, ties by id), counts the whole search on every
// page and past the end, searches the label, and lists only the account's own active app sessions.
func TestAppsPagedSearchedAndCountedPostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	mate := addTeammate(t, f)
	id := func(name string) string { return phoneID("app_pg_" + name + "_" + f.suffix) }
	session := func(name string) string { return strings.TrimPrefix(id(name), "machine_") }
	for _, name := range []string{"a1", "a2", "a3", "a4", "a5"} {
		addCLISession(t, f, session(name), f.account, "app")
	}
	addCLISession(t, f, session("desktop"), f.account, "desktop")
	addCLISession(t, f, session("mate"), mate, "app")
	for _, row := range []struct{ name, label, seen string }{
		{"a1", "Pixel 9", "now()-interval '1 minute'"},
		{"a2", "Living room TV", "timestamptz '2026-12-01 10:00:00.123456+00'"},
		{"a3", "Kitchen TV", "timestamptz '2026-12-01 10:00:00.123456+00'"}, // ties with a2: id order
		{"a4", "Tablet", "NULL"},
		{"a5", "Old tv", "NULL"},
	} {
		if _, err := f.store.SQL().ExecContext(f.ctx, `UPDATE paperboat.cli_client_sessions SET last_used_at=`+row.seen+` WHERE id=$1`, session(row.name)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.SQL().ExecContext(f.ctx, `UPDATE paperboat.phones SET name=$2 WHERE id=$1`, id(row.name), row.label); err != nil {
			t.Fatal(err)
		}
	}
	walk := func(q string, limit int) (ids []string, totals []int) {
		t.Helper()
		var after *InventoryPosition
		for range 10 {
			apps, total, next, err := f.service.Apps(ctx, f.account, AppListOptions{Limit: limit, Q: q, After: after})
			if err != nil || len(apps) > limit {
				t.Fatalf("page after %+v: %d apps, %v", after, len(apps), err)
			}
			for _, app := range apps {
				ids = append(ids, app.ID)
			}
			totals = append(totals, total)
			if next == nil {
				return ids, totals
			}
			after = next
		}
		t.Fatal("paging never ended")
		return nil, nil
	}

	ids, totals := walk("", 2)
	if want := []string{id("a1"), id("a2"), id("a3"), id("a4"), id("a5")}; !slices.Equal(ids, want) || !slices.Equal(totals, []int{5, 5, 5}) {
		t.Fatalf("pages of 2 = %v totals %v, want %v and 5 on every page (the desktop session and the teammate's app are not listed)", ids, totals, want)
	}
	if ids, totals = walk("TV", 2); !slices.Equal(ids, []string{id("a2"), id("a3"), id("a5")}) || !slices.Equal(totals, []int{3, 3}) {
		t.Fatalf("search tv = %v totals %v, want the three TVs (case-insensitive) counted as 3", ids, totals)
	}
	if ids, _ = walk("no such app", 50); len(ids) != 0 {
		t.Fatalf("search matched %v", ids)
	}
	// A page past the end (the last app was removed meanwhile) is empty but still reports the total.
	apps, total, next, err := f.service.Apps(ctx, f.account, AppListOptions{Limit: 2, After: &InventoryPosition{Key: "", ID: "zzz"}})
	if err != nil || len(apps) != 0 || total != 5 || next != nil {
		t.Fatalf("past the end = %v total %d next %v, %v; want none, 5, nil", apps, total, next, err)
	}
	for _, limit := range []int{0, 201} {
		if _, _, _, err := f.service.Apps(ctx, f.account, AppListOptions{Limit: limit}); err == nil {
			t.Fatalf("limit %d was accepted", limit)
		}
	}
}

// An app is read and renamed one at a time, only by its own account and only while it is signed in; the name keeps
// its spaces and capitals and is refused when blank, too long or holding a line break.
func TestAppGetAndRenamePostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	mate := addTeammate(t, f)
	app, other := "app_rn_"+f.suffix, "app_rn_mate_"+f.suffix
	addCLISession(t, f, app, f.account, "app")
	addCLISession(t, f, other, mate, "app")
	app, other = phoneID(app), phoneID(other)
	got, err := f.service.GetApp(ctx, f.account, app)
	if err != nil || got.ID != app || got.Label != "Pixel" || got.Platform != "android" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	renamed, err := f.service.RenameApp(ctx, f.account, app, "  Anvit's Pixel 6a ", 120)
	if err != nil || renamed.Label != "Anvit's Pixel 6a" {
		t.Fatalf("rename = %+v, %v; want the trimmed name kept as typed", renamed, err)
	}
	for _, label := range []string{"", "   ", "two\nlines", strings.Repeat("x", 121)} {
		if _, err := f.service.RenameApp(ctx, f.account, app, label, 120); !errors.Is(err, ErrInvalidAppLabel) {
			t.Fatalf("rename to %q = %v, want ErrInvalidAppLabel", label, err)
		}
	}
	if _, err := f.service.RenameApp(ctx, f.account, other, "mine now", 120); !errors.Is(err, ErrNotFound) {
		t.Fatalf("renaming another account's app = %v, want ErrNotFound", err)
	}
	if _, err := f.service.GetApp(ctx, f.account, "app_missing_"+f.suffix); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get of a missing app = %v", err)
	}
}
