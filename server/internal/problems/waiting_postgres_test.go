package problems

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
)

func TestAdminsGetOneMailAnHourAboutPeopleWhoWait(t *testing.T) {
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
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mailtest.On(t, store))
	s := &Service{Store: store, Mail: config.TransactionalMail{ConsoleOrigin: "https://console.example.test"}, AdminOrigin: "https://admin.example.test"}
	to := []string{strings.ReplaceAll(uuid.NewString(), "-", "") + "@example.test"}
	at := time.Now().UTC()
	last := marks{}
	look := func(open []Problem, count int, newest, now time.Time) (mails int) {
		t.Helper()
		if err := store.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
			return s.mailWaiting(ctx, tx, open, &last, to, Waiting{Count: count, Newest: newest}, now)
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.Pool().QueryRow(t.Context(), `SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE payload->'to' ? $1`, to[0]).Scan(&mails); err != nil {
			t.Fatal(err)
		}
		return mails
	}
	if n := look(nil, 0, time.Time{}, at); n != 0 {
		t.Fatalf("nobody waits: %d mails", n)
	}
	if n := look(nil, 1, at, at); n != 1 {
		t.Fatalf("the first: %d mails", n)
	}
	second := at.Add(time.Minute)
	if n := look(nil, 2, second, at.Add(59*time.Minute)); n != 1 {
		t.Fatalf("within the hour: %d mails", n)
	}
	until := at.Add(24 * time.Hour)
	if n := look([]Problem{{Key: peopleWaiting, MutedUntil: &until}}, 2, second, at.Add(time.Hour)); n != 1 {
		t.Fatalf("muted: %d mails", n)
	}
	if n := look(nil, 2, second, at.Add(time.Hour)); n != 2 {
		t.Fatalf("after the hour: %d mails", n)
	}
	if n := look(nil, 2, second, at.Add(5*time.Hour)); n != 2 {
		t.Fatalf("nobody new: %d mails", n)
	}
}
