package browserterminal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// A ticket of pb lives and ends with pb's own sign-in, only watches or types, and has no second principal.
func TestPBTicketsPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	user, browser, cli, machine, terminal := "usr_pbt_"+suffix, "ses_pbt_"+suffix, "cli_pbt_"+suffix, "mch_pbt_"+suffix, "term_pbt_"+suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	defer store.SQL().ExecContext(ctx, `DELETE FROM users WHERE id=$1`, user)
	exec(`INSERT INTO sessions(id,user_id,session_hash,csrf_hash,expires_at) VALUES($1,$2,$1,$1,now()+interval '1 hour')`, browser, user)
	exec(`INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'paperboat','laptop','desktop','linux',ARRAY['machines:connect'],'active',now(),now())`, cli, user)
	exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$1,'pb-ticket-host','linux','amd64','/workspace','offline','released')`, machine, user)
	exec(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,name,owner_account) VALUES($1,$2,'pb-ticket',$3)`, terminal, machine, user)

	tickets := TicketStore{DB: store}
	in := Ticket{UserID: user, CLISessionID: cli, TerminalSessionID: terminal, Origin: "https://dashboard.example.test", Role: "interactive", PolicyGeneration: 2, BrowserPublicKeySHA256: testBrowserKeyDigest}
	issue := func() Ticket {
		t.Helper()
		out, err := tickets.Issue(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := issue()
	used, err := tickets.Consume(ctx, first.Value, in.Origin, terminal)
	if err != nil || used.CLISessionID != cli || used.UserID != user || used.BrowserSessionID != "" || used.Role != "interactive" {
		t.Fatalf("pb's ticket: %+v %v", used, err)
	}
	if _, err = tickets.Consume(ctx, first.Value, in.Origin, terminal); !errors.Is(err, ErrTicketInvalid) {
		t.Fatalf("used twice: %v", err)
	}
	for name, change := range map[string]func(*Ticket){
		"an owner": func(t *Ticket) { t.Role = "owner" }, "a machine's files": func(t *Ticket) { t.Role, t.MachineID = "machine", machine },
		"a recording": func(t *Ticket) { t.Role = RoleRecording }, "two sign-ins": func(t *Ticket) { t.BrowserSessionID = browser },
		"a guest too": func(t *Ticket) { t.GuestSessionID = "guest" }, "no account": func(t *Ticket) { t.UserID = "" },
		"another account's sign-in": func(t *Ticket) { t.UserID = "someone" },
	} {
		wrong := in
		change(&wrong)
		if _, err := tickets.Issue(ctx, wrong); err == nil {
			t.Errorf("a ticket for %s", name)
		}
	}
	// The table holds to it as well.
	for name, columns := range map[string]string{
		"two sign-ins": `'` + browser + `','` + cli + `','viewer'`, "none": `NULL,NULL,'viewer'`, "pb as owner": `NULL,'` + cli + `','owner'`,
	} {
		_, err := store.SQL().ExecContext(ctx, `INSERT INTO browser_terminal_tickets(token_hash,user_id,terminal_session_id,origin,policy_generation,browser_public_key_sha256,expires_at,browser_session_id,cli_client_session_id,role)
 VALUES(sha256($1::text::bytea),$2,$3,'https://dashboard.example.test',1,$4,now()+interval '30 seconds',`+columns+`)`, name+suffix, user, terminal, testBrowserKeyDigest)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.ConstraintName != "browser_terminal_ticket_principal" {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, end := range []struct{ name, change, restore, id string }{
		{"signed out", `UPDATE cli_client_sessions SET state='revoked',revoked_at=now() WHERE id=$1`, `UPDATE cli_client_sessions SET state='active',revoked_at=NULL WHERE id=$1`, cli},
		{"account suspended", `UPDATE users SET status='suspended' WHERE id=$1`, `WITH restored AS (UPDATE users SET status='active' WHERE id=$1) UPDATE cli_client_sessions SET state='active',revoked_at=NULL WHERE user_id=$1`, user},
	} {
		waiting := issue()
		exec(end.change, end.id)
		if active, err := tickets.CLISessionActive(ctx, user, cli); err != nil || active {
			t.Errorf("%s: still active, %v", end.name, err)
		}
		if _, err := tickets.Consume(ctx, waiting.Value, in.Origin, terminal); !errors.Is(err, ErrTicketInvalid) {
			t.Errorf("%s: a waiting ticket: %v", end.name, err)
		}
		if _, err := tickets.Issue(ctx, in); !errors.Is(err, ErrSessionInactive) {
			t.Errorf("%s: a new ticket: %v", end.name, err)
		}
		exec(end.restore, end.id)
		if active, err := tickets.CLISessionActive(ctx, user, cli); err != nil || !active {
			t.Fatalf("%s, restored: %v %v", end.name, active, err)
		}
	}
	if active, err := tickets.CLISessionActive(ctx, "someone", cli); err != nil || active {
		t.Errorf("another account's sign-in: %v %v", active, err)
	}
	exec(`DELETE FROM cli_client_sessions WHERE id=$1`, cli)
	var left int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM browser_terminal_tickets WHERE terminal_session_id=$1`, terminal).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d tickets outlive the sign-in, %v", left, err)
	}
}
