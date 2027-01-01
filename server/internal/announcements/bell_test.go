package announcements

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// A notice of the admin panel reaches that operator alone, no console bell and no list; what is read is each one's own.
func TestTheAdminBellIsTheOperatorsOwnPostgres(t *testing.T) {
	f := newFixture(t)
	mine, theirs := "op_bell_a_"+f.sfx, "op_bell_b_"+f.sfx
	for _, id := range []string{mine, theirs} {
		if _, err := f.svc.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.operator_accounts(id,email,role,password_hash,status) VALUES($1,$2,'support','x','active')`, id, id+"@example.test"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			f.svc.store.SQL().Exec(`DELETE FROM paperboat.announcements WHERE audience_kind='admin' AND audience_value=$1`, id)
			f.svc.store.SQL().Exec(`DELETE FROM paperboat.operator_accounts WHERE id=$1`, id)
		})
	}
	title := "passkey added " + f.sfx
	if err := f.svc.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		return AdminNoticeTx(ctx, tx, mine, title, "Not you?", "/settings?tab=me")
	}); err != nil {
		t.Fatal(err)
	}
	bell, err := f.svc.AdminBell(f.ctx, mine)
	if err != nil || len(bell.Notices) != 1 || bell.Notices[0].Title != title || len(bell.Read) != 0 {
		t.Fatalf("my bell: %+v %v", bell, err)
	}
	if other, err := f.svc.AdminBell(f.ctx, theirs); err != nil || len(other.Notices) != 0 {
		t.Fatalf("another operator sees %+v %v", other, err)
	}
	view, err := f.svc.ForUser(f.ctx, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range view.Notices {
		if n.Title == title {
			t.Fatal("the console shows it")
		}
	}
	page, err := f.svc.List(f.ctx, "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range page.Items {
		if a.Title == title {
			t.Fatal("the Announcements page lists it")
		}
	}

	at := time.Now().UTC().Truncate(time.Second)
	notice := BellMark{Key: bell.Notices[0].ID, Since: at, Level: "later"}
	gone := BellMark{Key: "disk:gone", Since: at, Level: "today"}
	read := func(operator string) map[string]string {
		t.Helper()
		bell, err := f.svc.AdminBell(f.ctx, operator)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, m := range bell.Read {
			out[m.Key] = m.Level
		}
		return out
	}
	mark := func(complete bool, marks ...BellMark) {
		t.Helper()
		if err := f.svc.MarkAdminBell(f.ctx, mine, marks, complete); err != nil {
			t.Fatal(err)
		}
	}
	mark(false, notice, gone)
	gone.Level = "now"
	mark(false, gone, gone) // again, and twice
	if got := read(mine); len(got) != 2 || got[gone.Key] != "now" {
		t.Fatalf("marks: %v", got)
	}
	if got := read(theirs); len(got) != 0 {
		t.Fatalf("their marks: %v", got)
	}
	mark(true, notice) // the problem is gone
	if got := read(mine); len(got) != 1 || got[notice.Key] != "later" {
		t.Fatalf("after it is gone: %v", got)
	}
	if err := f.svc.MarkAdminBell(f.ctx, mine, []BellMark{{Key: "x", Since: at, Level: "urgent"}}, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown level: %v", err)
	}
}
