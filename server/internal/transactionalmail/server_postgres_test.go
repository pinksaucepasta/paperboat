package transactionalmail

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail/smtpmailtest"
)

func openStore(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.SetEncryptionKey("test-encryption-key")
	return store
}

func TestTheMailServerFromThePanel(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	fake := smtpmailtest.Start(t, false, nil)
	process := func(store *db.DB) *Service {
		return &Service{DB: store, Policy: config.TransactionalMail{ConsoleOrigin: "https://console.example.test"},
			Deliver: func(ctx context.Context, server smtpmail.Server, message smtpmail.Message) (string, error) {
				server.Dial, server.RootCAs = fake.Dial, fake.Roots
				return server.Send(ctx, message)
			}}
	}
	service, other := process(store), process(openStore(t)) // two server processes
	admin, mailID := "operator_"+uuid.NewString(), "mail_server_"+uuid.NewString()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(context.Background(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	clean := func() {
		exec(`DELETE FROM paperboat.installation_settings WHERE name='mail_server'`)
		exec(`DELETE FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE $1||'%'`, mailID)
		exec(`DELETE FROM paperboat.operator_accounts WHERE id=$1`, admin)
	}
	clean()
	t.Cleanup(clean)
	exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash) VALUES($1,$1||'@example.test','x')`, admin)
	queue := func(id string) (queued bool) {
		t.Helper()
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
			queued, err = EnqueueOnceTx(ctx, tx, mailID+id, Message{To: []string{"person@example.test"}, Subject: "Notice", Text: "Hello"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return queued
	}
	state := func(id string) (state string) {
		t.Helper()
		if err := store.Pool().QueryRow(ctx, `SELECT state FROM paperboat.transactional_mail_outbox WHERE mail_id=$1`, mailID+id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}

	if queue("_off") {
		t.Fatal("a notice was queued without a mail server")
	}
	if err := service.Test(ctx, "admin@example.test"); !errors.Is(err, ErrOff) {
		t.Fatalf("test without a server: %v", err)
	}
	good := ServerInput{Host: smtpmailtest.Host, Port: 587, Username: "boat", Password: "first-hidden-one", Sender: "Paperboat <boat@example.test>"}
	for name, change := range map[string]func(*ServerInput){
		"scheme": func(in *ServerInput) { in.Host = "smtps://mail.example.test" }, "port in the host": func(in *ServerInput) { in.Host += ":587" }, "port": func(in *ServerInput) { in.Port = 25 },
		"no user": func(in *ServerInput) { in.Username = " " }, "header in the sender": func(in *ServerInput) { in.Sender += "\r\nBcc: x@example.test" }, "no sender": func(in *ServerInput) { in.Sender = "boat" },
	} {
		in := good
		change(&in)
		var invalid InvalidServer
		if _, err := service.SaveServer(ctx, admin, in); !errors.As(err, &invalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	noPassword := good
	noPassword.Password = ""
	if _, err := service.SaveServer(ctx, admin, noPassword); !errors.Is(err, ErrPasswordNeeded) {
		t.Fatalf("a new server without its password: %v", err)
	}
	if _, err := service.SaveServer(ctx, admin, good); err != nil {
		t.Fatal(err)
	}
	var sealed []byte
	if err := store.Pool().QueryRow(ctx, `SELECT sealed FROM paperboat.installation_settings WHERE name='mail_server'`).Scan(&sealed); err != nil || bytes.Contains(sealed, []byte("hidden")) {
		t.Fatalf("stored in the clear: %v", err)
	}

	// The other process sends through it at once, also what waited.
	if !queue("_on") {
		t.Fatal("not queued with a mail server")
	}
	if err := other.Dispatch(ctx); err != nil || state("_on") != "sent" || !strings.Contains(<-fake.Mails, "boat@example.test") {
		t.Fatalf("the other process: %v, %s", err, state("_on"))
	}
	// Without a password the saved one stays, but only for the same host: nobody gets it by naming a server of theirs.
	noPassword.Sender, noPassword.Port = "new@example.test", 465
	if _, err := service.SaveServer(ctx, admin, noPassword); err != nil {
		t.Fatal(err)
	}
	if server, err := ReadServer(ctx, other.DB); err != nil || server.Password != "first-hidden-one" || server.Sender != "new@example.test" || server.Port != 465 {
		t.Fatalf("the other process after a change: %v", err)
	}
	elsewhere := noPassword
	elsewhere.Host = "mail.attacker.test"
	if _, err := service.SaveServer(ctx, admin, elsewhere); !errors.Is(err, ErrPasswordNeeded) {
		t.Fatalf("the saved password went to another host: %v", err)
	}
	if _, err := service.SaveServer(ctx, admin, good); err != nil {
		t.Fatal(err)
	}

	// The test mail says what the mail server said.
	if err := other.Test(ctx, "admin@example.test"); err != nil || !strings.Contains(<-fake.Mails, "To: <admin@example.test>") {
		t.Fatal(err)
	}
	fake = smtpmailtest.Start(t, false, func(s *smtpmailtest.Server) { s.Replies = map[string]string{"AUTH": "535 5.7.8 Bad credentials"} })
	var failed *smtpmail.Error
	if err := service.Test(ctx, "admin@example.test"); !errors.As(err, &failed) || failed.Told() != "mail server refused the sign-in: 535 5.7.8 Bad credentials" {
		t.Fatalf("a refused sign-in: %v", err)
	}

	// Removed: nothing is queued or sent, and what waited does not go out through a later server.
	queue("_waits")
	if err := service.RemoveServer(ctx, admin); err != nil {
		t.Fatal(err)
	}
	if on, err := On(ctx, other.DB.Pool()); err != nil || on || queue("_removed") || state("_waits") != "cancelled" {
		t.Fatalf("after the removal: on %v, %v, waiting mail %s", on, err, state("_waits"))
	}
	if err := errors.Join(other.Dispatch(ctx), service.RemoveServer(ctx, admin)); err != nil {
		t.Fatal(err)
	}
	var changed, removed int
	var said string
	if err := store.Pool().QueryRow(ctx, `SELECT count(*) FILTER (WHERE event_type='mail_server.changed'),count(*) FILTER (WHERE event_type='mail_server.removed'),string_agg(changes::text||metadata::text,'')
 FROM paperboat.audit_events WHERE actor_user_id=$1`, admin).Scan(&changed, &removed, &said); err != nil || changed != 3 || removed != 1 || !strings.Contains(said, smtpmailtest.Host) || !strings.Contains(said, "password") || strings.Contains(said, "hidden") {
		t.Fatalf("audit: %d changes, %d removals, %s, %v", changed, removed, said, err)
	}
}
