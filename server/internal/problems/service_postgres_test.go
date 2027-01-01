package problems

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorreporting"
	"github.com/pinksaucepasta/paperboat/server/internal/ownstorage"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

func TestAReportBecomesAProblemAndOneMailOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	run := strings.ReplaceAll(uuid.NewString(), "-", "")
	machine, watcher, operator, address := "box-"+run, "watch-"+run, "opr_"+run, run+"@example.test"
	execute := func(query string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(context.Background(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	remove := func() {
		execute(`DELETE FROM paperboat.installation_machines WHERE machine_id IN ($1,$2)`, machine, watcher)
		execute(`DELETE FROM paperboat.installation_problems`)
		execute(`DELETE FROM paperboat.installation_health`)
		execute(`DELETE FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE 'installation-problems:%'`)
		execute(`DELETE FROM paperboat.operator_accounts WHERE id=$1`, operator)
	}
	t.Cleanup(remove)
	keys := map[string]ed25519.PrivateKey{}
	for id, parts := range map[string][]string{machine: {"server", "database"}, watcher: {"watcher"}} {
		public, private, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		keys[id] = private
		execute(`INSERT INTO paperboat.installation_machines(machine_id,name,parts,public_key) VALUES($1,$1,$2,$3)`, id, parts, []byte(public))
	}
	execute(`INSERT INTO paperboat.operator_accounts(id,email,password_hash) VALUES($1,$2,'x')`, operator, address)

	at := time.Now().UTC()
	service := &Service{Store: store, Files: &ownstorage.Storage{DB: store, Here: &ownstorage.Place{Endpoint: "https://127.0.0.1:1", InternalAddress: "127.0.0.1:1"}}, Audit: audit.NewWriter(store), DatabaseDSN: dsn, Now: func() time.Time { return at },
		Mail: config.TransactionalMail{ConsoleOrigin: "https://console.example.test"}}
	mailOff := mailtest.On(t, store)
	request := func(id string, report installation.Report) (*http.Request, []byte) {
		t.Helper()
		body, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, installation.ReportPath, bytes.NewReader(body))
		installation.Sign(req, id, keys[id], body)
		return req, body
	}
	full := installation.Report{Version: "2026.12.30.1", MemoryBytes: 8 << 30, MemoryUsedBytes: 1 << 30, Disks: []installation.Disk{{Path: "/", UsedBytes: 95, Bytes: 100}}}

	// The signature is the only credential: an unknown machine, another key and a repeated report are refused.
	req, body := request(machine, full)
	if answer, err := service.Report(ctx, req, body); err != nil || answer.Watch != nil {
		t.Fatalf("report: %+v %v", answer, err)
	}
	if _, err := service.Report(ctx, req, body); !errors.Is(err, ErrStale) {
		t.Fatalf("the same report again: %v", err)
	}
	keys["nobody"] = keys[machine]
	req, body = request("nobody", full)
	if _, err := service.Report(ctx, req, body); !errors.Is(err, installation.ErrSignature) {
		t.Fatalf("unknown machine: %v", err)
	}
	req, body = request(watcher, installation.Report{Version: "2026.12.30.1"})
	installation.Sign(req, watcher, keys[machine], body)
	if _, err := service.Report(ctx, req, body); !errors.Is(err, installation.ErrSignature) {
		t.Fatalf("another machine's key: %v", err)
	}
	req, body = request(watcher, installation.Report{Version: "2026.12.30.1"})
	answer, err := service.Report(ctx, req, body)
	if err != nil || answer.Watch == nil || answer.Watch.Mail.Password != mailtest.Password || !slices.Contains(answer.Watch.To, address) {
		t.Fatalf("watcher: %+v %v", answer.Watch, err)
	}
	// A password that can no longer be decrypted keeps no report from its answer.
	execute(`UPDATE paperboat.installation_settings SET sealed='gone' WHERE name='mail_server'`)
	execute(`UPDATE paperboat.installation_machines SET report_signed_at=NULL WHERE machine_id=$1`, watcher)
	req, body = request(watcher, installation.Report{Version: "2026.12.30.1"})
	if answer, err = service.Report(ctx, req, body); err != nil || answer.Watch == nil || answer.Watch.Mail.Host != "" {
		t.Fatalf("watcher with a lost password: %+v %v", answer.Watch, err)
	}
	// Without a mail server the watcher is told that, not left with nothing to go by.
	execute(`UPDATE paperboat.installation_machines SET report_signed_at=NULL WHERE machine_id=$1`, watcher)
	mailOff()
	req, body = request(watcher, installation.Report{Version: "2026.12.30.1"})
	if answer, err = service.Report(ctx, req, body); err != nil || answer.Watch == nil || answer.Watch.Mail.Host != "" {
		t.Fatalf("watcher without mail: %+v %v", answer.Watch, err)
	}
	t.Cleanup(mailtest.On(t, store))
	req, body = request(watcher, installation.Report{Version: "2026.12.30.1", Disks: []installation.Disk{{Path: "/", UsedBytes: 2, Bytes: 1}}})
	if _, err := service.Report(ctx, req, body); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an impossible disk: %v", err)
	}

	// A machine without a node may move; one with a node stays where the server reaches it.
	for i, step := range []struct{ says, want string }{{"203.0.113.7", "203.0.113.7"}, {"203.0.113.8", "203.0.113.7"}} {
		if i == 1 {
			execute(`UPDATE paperboat.installation_machines SET node_public_key=public_key WHERE machine_id=$1`, watcher)
		}
		execute(`UPDATE paperboat.installation_machines SET report_signed_at=NULL WHERE machine_id=$1`, watcher)
		req, body = request(watcher, installation.Report{Version: "2026.12.30.1", Address: step.says})
		if _, err := service.Report(ctx, req, body); err != nil {
			t.Fatal(err)
		}
		var stored string
		if err := store.Pool().QueryRow(ctx, `SELECT address FROM paperboat.installation_machines WHERE machine_id=$1`, watcher).Scan(&stored); err != nil || stored != step.want {
			t.Fatalf("said %s, stored %s: %v", step.says, stored, err)
		}
	}
	req, body = request(watcher, installation.Report{Version: "2026.12.30.1", Address: "a b/c"})
	if _, err := service.Report(ctx, req, body); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an impossible address: %v", err)
	}

	// Not the morning list, which is due too when the test's three minutes pass its hour.
	mails := func() int {
		t.Helper()
		var n int
		if err := store.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE 'installation-problems:%' AND payload::text LIKE '%'||$1||'%' AND payload::text NOT LIKE '%Paperboat this morning%'`, address).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	check := func() {
		t.Helper()
		if err := service.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	mine := func(list []Entry) (out []Entry) {
		for _, e := range list {
			if strings.HasPrefix(e.Title, machine) {
				out = append(out, e)
			}
		}
		return out
	}
	// A full database disk is not a problem until it has lasted three minutes.
	check()
	list, err := service.List(ctx)
	if err != nil || len(mine(list.Open)) != 0 || !list.Mail {
		t.Fatalf("at once: %+v %v", list, err)
	}
	before := mails()
	at = at.Add(3 * time.Minute)
	time.Sleep(1100 * time.Millisecond) // a report is stored only when signed in a later second
	req, body = request(machine, full)
	if _, err := service.Report(ctx, req, body); err != nil {
		t.Fatal(err)
	}
	check()
	check()
	list, err = service.List(ctx)
	open := mine(list.Open)
	if err != nil || len(open) != 1 || open[0].Level != Now || open[0].Title != machine+" disk is 95% full" {
		t.Fatalf("after three minutes: %+v %v", list.Open, err)
	}
	if got := mails() - before; got != 1 {
		t.Fatalf("mails for it: %d", got)
	}
	servers, err := service.MainServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(servers.Machines, func(m MainServer) bool { return m.ID == machine })
	if i < 0 || servers.Machines[i].Problems != 1 || len(servers.Machines[i].OpenProblems) != 1 ||
		servers.Machines[i].OpenProblems[0].Title != open[0].Title || servers.Machines[i].OpenProblems[0].Detail != open[0].Detail ||
		servers.Machines[i].Silent || servers.Machines[i].Version != "2026.12.30.1" || len(servers.Machines[i].Disks) != 1 {
		t.Fatalf("main servers: %+v", servers.Machines)
	}
	if len(servers.Elsewhere) != 0 {
		t.Fatalf("the database is one of the installation's machines: %+v", servers.Elsewhere)
	}
	muted, err := service.Mute(ctx, operator, open[0].ID, 2)
	if err != nil || muted.MutedUntil == nil {
		t.Fatalf("mute: %+v %v", muted, err)
	}
	if muted, err = service.Mute(ctx, operator, open[0].ID, 0); err != nil || muted.MutedUntil != nil {
		t.Fatalf("unmute: %+v %v", muted, err)
	}
	if _, err = service.Mute(ctx, operator, "prb_none", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("mute of nothing: %v", err)
	}
	if _, err = service.Mute(ctx, operator, open[0].ID, 721); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mute too long: %v", err)
	}
	// With room again it is fixed.
	time.Sleep(1100 * time.Millisecond)
	full.Disks[0].UsedBytes = 10
	req, body = request(machine, full)
	if _, err := service.Report(ctx, req, body); err != nil {
		t.Fatal(err)
	}
	check()
	list, err = service.List(ctx)
	if err != nil || len(mine(list.Open)) != 0 || len(mine(list.Fixed)) != 1 {
		t.Fatalf("fixed: %+v %v", list, err)
	}
	servers, err = service.MainServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i = slices.IndexFunc(servers.Machines, func(m MainServer) bool { return m.ID == machine })
	if i < 0 || servers.Machines[i].Problems != 0 || servers.Machines[i].OpenProblems == nil || len(servers.Machines[i].OpenProblems) != 0 {
		t.Fatalf("fixed main server open problems: %+v", servers.Machines)
	}
	// What the error tracker said is kept from one check to the next: what comes after the first answer is new.
	var issues []operatorreporting.Issue
	service.Tracker = func(_ context.Context, search string) ([]operatorreporting.Issue, error) {
		if search == "is:unresolved" {
			return issues, nil
		}
		return nil, nil
	}
	check()
	at = at.Add(errorsEvery)
	issues = []operatorreporting.Issue{{ID: "7", ShortID: "SERVER-7", Count: 1, FirstSeen: at, LastSeen: at}}
	check()
	list, err = service.List(ctx)
	if err != nil || !slices.ContainsFunc(list.Open, func(e Entry) bool { return e.Title == "New error SERVER-7" && e.Level == Later }) {
		t.Fatalf("a new error: %+v %v", list.Open, err)
	}

	execute(`UPDATE paperboat.installation_machines SET joined_at='2000-01-01' WHERE machine_id=$1`, machine) // the first server is the one asked
	// A newer release reported by pbh appears as a neutral notice linking to Settings > Updates only when automatic updates are off.
	t.Cleanup(func() {
		execute(`DELETE FROM paperboat.installation_update_reports WHERE machine_id=$1`, machine)
		execute(`DELETE FROM paperboat.installation_settings WHERE name='updates'`)
	})
	service.Version = "2026.12.30.1"
	execute(`INSERT INTO paperboat.installation_update_reports(machine_id,version,checked_at,server) VALUES($1,'2026.12.30.1',$2,'{"available":"2027.01.06.1"}')`, machine, at)
	mailsBefore := mails()
	check()
	list, err = service.List(ctx)
	if err != nil || !slices.ContainsFunc(list.Open, func(e Entry) bool {
		return e.Title == "Version 2027.01.06.1 is available" && e.Level == Later && e.Link == "/settings?tab=updates"
	}) {
		t.Fatalf("update notice missing when automatic updates are off: %+v %v", list.Open, err)
	}
	if mails() != mailsBefore {
		t.Fatalf("update notice sent mail: %d -> %d", mailsBefore, mails())
	}
	execute(`INSERT INTO paperboat.installation_settings(name,value,updated_by) VALUES('updates','{"automatic":true,"hour":3}',$1) ON CONFLICT(name) DO UPDATE SET value=excluded.value`, operator)
	check()
	list, err = service.List(ctx)
	if err != nil || slices.ContainsFunc(list.Open, func(e Entry) bool { return e.Title == "Version 2027.01.06.1 is available" }) {
		t.Fatalf("update notice stayed open with automatic updates on: %+v %v", list.Open, err)
	}
	execute(`UPDATE paperboat.installation_settings SET value='{"automatic":false,"hour":3}' WHERE name='updates'`)
	service.Version = "2027.01.06.1"
	check()
	list, err = service.List(ctx)
	if err != nil || slices.ContainsFunc(list.Open, func(e Entry) bool { return e.Title == "Version 2027.01.06.1 is available" }) {
		t.Fatalf("update notice stayed open after installing the version: %+v %v", list.Open, err)
	}
}
