package transactionalmail

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail"
)

// The durable boundary owns rollback, lost provider acknowledgement, lease
// recovery and the 24-hour provider idempotency limit; no production test seam.
func TestMailLeaseRetryHorizonPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	if e := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); e != nil {
		t.Fatal(e)
	}
	store, e := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if e = db.Migrate(context.Background(), store); e != nil {
		t.Fatal(e)
	}
	id := "mail_crash_" + fmt.Sprint(time.Now().UnixNano())
	defer func() {
		clean, done := context.WithTimeout(context.Background(), time.Second*10)
		defer done()
		_, _ = store.SQL().ExecContext(clean, `DELETE FROM transactional_mail_outbox WHERE mail_id LIKE $1||'%'`, id)
	}()
	if _, e = store.SQL().ExecContext(ctx, `INSERT INTO installation_settings(name,value,updated_by) VALUES('mail_server','{}','test') ON CONFLICT DO NOTHING`); e != nil {
		t.Fatal(e)
	}
	message := Message{To: []string{"recipient@example.test"}, Subject: "Product notice", HTML: "<p>Notice</p>"}
	stop := errors.New("rollback product mutation")
	e = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if e := EnqueueTx(ctx, tx, id+"_rollback", nil, message); e != nil {
			return e
		}
		return stop
	})
	if !errors.Is(e, stop) {
		t.Fatal(e)
	}
	var count int
	if e = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM transactional_mail_outbox WHERE mail_id=$1`, id+"_rollback").Scan(&count); e != nil || count != 0 {
		t.Fatal("rolled back product queued mail")
	}
	if e = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return EnqueueTx(ctx, tx, id, nil, message) }); e != nil {
		t.Fatal(e)
	}
	sendCtx, lostAck := context.WithCancel(ctx)
	var calls []smtpmail.Message
	service := Service{DB: store, Policy: config.TransactionalMail{ConsoleOrigin: "https://console.example.test"}, Deliver: func(callCtx context.Context, _ smtpmail.Server, m smtpmail.Message) (string, error) {
		// The mail server must be able to lock the claimed row: its claim transaction
		// was committed before the mail server was called.
		tx, e := store.SQL().BeginTx(ctx, nil)
		if e != nil {
			t.Error("mail server could not inspect committed claim")
		} else {
			var locked string
			e = tx.QueryRowContext(ctx, `SELECT mail_id FROM transactional_mail_outbox WHERE mail_id=$1 FOR UPDATE NOWAIT`, id).Scan(&locked)
			_ = tx.Rollback()
			if e != nil || locked != id {
				t.Error("database transaction held over the mail server")
			}
		}
		calls = append(calls, m)
		// The mail server has accepted the mail, but the caller disconnects
		// before local confirmation. The production claim must remain recoverable.
		if len(calls) == 1 {
			lostAck()
			return "", callCtx.Err()
		}
		return "<accepted-external>", nil
	}}
	store.SetEncryptionKey("test-encryption-key")
	from := func(sender string) {
		t.Helper()
		if _, e := service.SaveServer(ctx, id, ServerInput{Host: "smtp.example.test", Port: 587, Username: "user", Password: "not-a-real-password", Sender: sender}); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = store.SQL().ExecContext(ctx, `INSERT INTO operator_accounts(id,email,password_hash) VALUES($1,$1||'@example.test','x')`, id); e != nil {
		t.Fatal(e)
	}
	from("wrong@example.test")
	defer func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM operator_accounts WHERE id=$1`, id)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM installation_settings WHERE name='mail_server'`)
	}()
	_ = service.Dispatch(sendCtx)
	var state string
	var accepted *time.Time
	if e = store.SQL().QueryRowContext(ctx, `SELECT state,accepted_at FROM transactional_mail_outbox WHERE mail_id=$1`, id).Scan(&state, &accepted); e != nil || state != "queued" || accepted != nil {
		t.Fatal("lost acknowledgement fabricated acceptance")
	}
	// Advance only the expired lease, then the same durable request reconciles.
	if _, e = store.SQL().ExecContext(ctx, `UPDATE transactional_mail_outbox SET lease_until=now()-interval '1 second',next_attempt_at=now() WHERE mail_id=$1`, id); e != nil {
		t.Fatal(e)
	}
	if e = service.Dispatch(ctx); e != nil {
		t.Fatal(e)
	}
	if len(calls) != 2 || !reflect.DeepEqual(calls[0], calls[1]) || calls[0].ID != id || calls[0].Date.IsZero() || calls[0].HTML != message.HTML {
		t.Fatalf("lease recovery changed the mail: %+v", calls)
	}
	var messageID, payload string
	if e = store.SQL().QueryRowContext(ctx, `SELECT state,accepted_at,provider_id,payload::text FROM transactional_mail_outbox WHERE mail_id=$1`, id).Scan(&state, &accepted, &messageID, &payload); e != nil || state != "sent" || accepted == nil || messageID != "<accepted-external>" || payload != "{}" {
		t.Fatalf("reconciled acceptance missing or the mail was kept: %s %q %s, %v", state, messageID, payload, e)
	}
	// A real pending request beyond provider retention must never be sent again.
	if e = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return EnqueueTx(ctx, tx, id+"_expired", nil, message) }); e != nil {
		t.Fatal(e)
	}
	if _, e = store.SQL().ExecContext(ctx, `UPDATE transactional_mail_outbox SET attempts=1,first_attempt_at=now()-interval '24 hours' WHERE mail_id=$1`, id+"_expired"); e != nil {
		t.Fatal(e)
	}
	if e = service.Dispatch(ctx); e != nil {
		t.Fatal(e)
	}
	if len(calls) != 2 {
		t.Fatal("request retried beyond provider idempotency retention")
	}
	if e = store.SQL().QueryRowContext(ctx, `SELECT state FROM transactional_mail_outbox WHERE mail_id=$1`, id+"_expired").Scan(&state); e != nil || state != "failed" {
		t.Fatal("exhausted retention not terminal")
	}
	// While the mail server cannot be used at all, the mail stays as it was: no try is lost, and the round fails.
	dispatch := func(name string, send func(context.Context, smtpmail.Message) (string, error)) (tries int, first *time.Time, dispatched error) {
		t.Helper()
		if e := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return EnqueueTx(ctx, tx, id+name, nil, message) }); e != nil {
			t.Fatal(e)
		}
		stopping, stop := context.WithCancel(ctx)
		defer stop()
		service.Deliver = func(callCtx context.Context, _ smtpmail.Server, m smtpmail.Message) (string, error) {
			defer stop() // the server is told to stop while the mail goes out: the answer is noted all the same
			return send(callCtx, m)
		}
		dispatched = service.Dispatch(stopping)
		if e := store.SQL().QueryRowContext(ctx, `SELECT state,attempts,first_attempt_at FROM transactional_mail_outbox WHERE mail_id=$1 AND lease_until IS NULL`, id+name).Scan(&state, &tries, &first); e != nil {
			t.Fatal(e)
		}
		return tries, first, dispatched
	}
	away := &smtpmail.Error{Step: "sender", Code: 550, Untold: true}
	if tries, first, e := dispatch("_away", func(context.Context, smtpmail.Message) (string, error) { return "", away }); !errors.Is(e, away) || state != "queued" || tries != 0 || first != nil {
		t.Fatalf("mail server away: %v, state %q, %d tries, first %v", e, state, tries, first)
	}
	from("right@example.test")
	if _, _, e := dispatch("_away2", func(_ context.Context, m smtpmail.Message) (string, error) {
		if m.ID != id+"_away" || m.From != "right@example.test" {
			t.Errorf("sent %s from %s", m.ID, m.From)
		}
		return "<ok>", nil
	}); e != nil {
		t.Fatal(e)
	}
	if e = store.SQL().QueryRowContext(ctx, `SELECT state FROM transactional_mail_outbox WHERE mail_id=$1`, id+"_away").Scan(&state); e != nil || state != "sent" {
		t.Fatalf("the kept mail is %q, %v", state, e)
	}
	if _, e = store.SQL().ExecContext(ctx, `DELETE FROM transactional_mail_outbox WHERE mail_id=$1`, id+"_away2"); e != nil {
		t.Fatal(e)
	}
	// A final no from the mail server ends the mail at once for the operator; anything else waits for its next try.
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"_refused": {&smtpmail.Error{Step: "recipient", Code: 550, Final: true}, "failed"},
		"_later":   {&smtpmail.Error{Step: "recipient", Code: 450}, "queued"},
		"_content": {&smtpmail.Error{Step: "content", Code: 550}, "queued"},
	} {
		if e = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return EnqueueTx(ctx, tx, id+name, nil, message) }); e != nil {
			t.Fatal(e)
		}
		service.Deliver = func(context.Context, smtpmail.Server, smtpmail.Message) (string, error) { return "", tc.err }
		if e = service.Dispatch(ctx); e != nil {
			t.Fatal(e)
		}
		var due bool
		if e = store.SQL().QueryRowContext(ctx, `SELECT state,next_attempt_at<=now() FROM transactional_mail_outbox WHERE mail_id=$1`, id+name).Scan(&state, &due); e != nil || state != tc.want || due {
			t.Fatalf("%s: state %q, due %v, %v", name, state, due, e)
		}
	}
}
