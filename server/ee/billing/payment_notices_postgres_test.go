package billing_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
)

type renewalFixture struct {
	t            *testing.T
	store        *db.DB
	service      *billing.WorkspaceService
	stripe       *httptest.Server
	mu           sync.Mutex
	snapshot     []byte
	subscription string
	customer     string
	code         string
	start, end   time.Time
	now          time.Time
	suffix       string
}

func newRenewalFixture(t *testing.T, store *db.DB, suffix string, mailEnabled bool) *renewalFixture {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	f := &renewalFixture{
		t: t, store: store, suffix: suffix,
		subscription: "sub_" + suffix, customer: "cus_" + suffix, code: "payment_plan_" + suffix,
		start: now.Add(-time.Hour), end: now.AddDate(0, 1, 0), now: now,
	}
	f.stripe = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/subscriptions/"+f.subscription || r.URL.Query().Get("expand[]") != "latest_invoice" {
			http.Error(w, "subscription invoice expansion required", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		body := append([]byte(nil), f.snapshot...)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(f.stripe.Close)
	f.service = billing.NewWorkspaceService(store, billing.HTTPStripeClient{BaseURL: f.stripe.URL, APIKey: "sk_test_fixture", Client: f.stripe.Client()}, "")
	f.service.ConfigureNotificationMail(config.TransactionalMail{ConsoleOrigin: "https://console.example.test"})
	if mailEnabled {
		t.Cleanup(mailtest.On(t, store))
	}
	return f
}

func (f *renewalFixture) setSnapshot(status, currentInvoice, invoiceStatus string, remaining int64, finalized time.Time) {
	f.t.Helper()
	body, err := json.Marshal(map[string]any{
		"id": f.subscription, "customer": f.customer, "status": status,
		"latest_invoice": map[string]any{
			"id": currentInvoice, "billing_reason": "subscription_cycle", "status": invoiceStatus,
			"attempted": true, "amount_remaining": remaining,
			"status_transitions": map[string]any{"finalized_at": finalized.Unix()},
		},
		"items": map[string]any{"data": []any{map[string]any{
			"id": "si_" + f.suffix, "quantity": 1, "current_period_start": f.start.Unix(),
			"current_period_end": f.end.Unix(), "price": map[string]any{"id": f.code},
		}}},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	f.snapshot = body
	f.mu.Unlock()
}

func (f *renewalFixture) apply(eventID, eventType, eventInvoice string) {
	f.t.Helper()
	raw := fmt.Sprintf(`{"id":%q,"type":%q,"created":%d,"data":{"object":{"id":%q,"object":"invoice","billing_reason":"subscription_cycle","attempt_count":2,"parent":{"type":"subscription_details","subscription_details":{"subscription":%q}}}}}`,
		eventID, eventType, f.now.Unix(), eventInvoice, f.subscription)
	event, err := billing.ParseStripeWebhook([]byte(raw))
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.service.HandleWebhook(context.Background(), event); err != nil {
		f.t.Fatal(err)
	}
}

func (f *renewalFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.store.SQL().ExecContext(context.Background(), query, args...); err != nil {
		f.t.Fatalf("%v: %s", err, query)
	}
}

func (f *renewalFixture) bellBodies(account string) []string {
	f.t.Helper()
	rows, err := f.store.SQL().QueryContext(context.Background(), `SELECT body FROM paperboat.announcements
WHERE created_by='system' AND audience_kind='user' AND audience_value=$1 AND idempotency_key LIKE 'renewal-payment:%' ORDER BY created_at,id`, account)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var bodies []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			f.t.Fatal(err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	return bodies
}

func (f *renewalFixture) mailCount(account string) int {
	f.t.Helper()
	var count int
	if err := f.store.SQL().QueryRowContext(context.Background(), `SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE payload->'to' @> jsonb_build_array($1::text)`, account+"@example.test").Scan(&count); err != nil {
		f.t.Fatal(err)
	}
	return count
}

func (f *renewalFixture) cleanup(workspace, team string, users []string) {
	bg := context.Background()
	_, _ = f.store.SQL().ExecContext(bg, `DELETE FROM paperboat.announcements WHERE audience_kind='user' AND audience_value=ANY($1::text[]) AND idempotency_key LIKE 'renewal-payment:%'`, users)
	for _, id := range users {
		_, _ = f.store.SQL().ExecContext(bg, `DELETE FROM paperboat.transactional_mail_outbox WHERE payload->'to' @> jsonb_build_array($1::text)`, id+"@example.test")
	}
	_, _ = f.store.SQL().ExecContext(bg, `DELETE FROM paperboat.stripe_events WHERE subscription_id=$1`, f.subscription)
	_, _ = f.store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspace_usage_periods WHERE workspace_id=$1`, workspace)
	_, _ = f.store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspaces WHERE id=$1`, workspace)
	_, _ = f.store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_products WHERE code=$1`, f.code)
	if team != "" {
		_, _ = f.store.SQL().ExecContext(bg, `DELETE FROM paperboat.team_members WHERE team_id=$1`, team)
		_, _ = f.store.SQL().ExecContext(bg, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	}
	_, _ = f.store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=ANY($1::text[])`, users)
}

func TestTeamRenewalPaymentNoticesOncePerInvoiceAndStep(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	team, code := "payment_team_"+suffix, "payment_plan_"+suffix
	workspace, subscription, customer, invoice := "team:"+team, "sub_"+suffix, "cus_"+suffix, "in_"+suffix
	ids := []string{"payment_owner_" + suffix, "payment_admin_" + suffix, "payment_billing_" + suffix, "payment_member_" + suffix, "payment_suspended_" + suffix, "payment_removed_" + suffix}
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
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,$1||'@example.test',true,$2)`, id, status)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, ids[0])
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES
($1,$2,1,'member',true),($1,$3,1,'admin',true),($1,$4,1,'billing',true),($1,$5,1,'member',true),($1,$6,1,'admin',true),($1,$7,1,'admin',false)`,
		team, ids[0], ids[1], ids[2], ids[3], ids[4], ids[5])
	exec(`INSERT INTO paperboat.billing_products(id,code,provider,provider_product_id,provider_price_id,catalog_type,catalog_ref,active) VALUES($1,$1,'stripe',$1,$1,'team_subscription','{}',true)`, code)
	now := time.Now().UTC().Truncate(time.Second)
	start, end := now.Add(-time.Hour), now.AddDate(0, 1, 0)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,provider_customer_id,provider_subscription_id,state,product_code,period_start,period_end)
VALUES($1,$2,$3,$4,'active',$5,$6,$7)`, workspace, team, customer, subscription, code, start, end)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.announcements WHERE audience_kind='user' AND audience_value=ANY($1::text[]) AND idempotency_key LIKE 'renewal-payment:%'`, ids)
		for _, id := range ids {
			_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.transactional_mail_outbox WHERE payload->'to' @> jsonb_build_array($1::text)`, id+"@example.test")
		}
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.stripe_events WHERE subscription_id=$1`, subscription)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspace_usage_periods WHERE workspace_id=$1`, workspace)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspaces WHERE id=$1`, workspace)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_products WHERE code=$1`, code)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.team_members WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=ANY($1::text[])`, ids)
	})
	var mu sync.Mutex
	var snapshot []byte
	setSnapshot := func(status, currentInvoice, invoiceStatus string, remaining int64, finalized time.Time) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"id": subscription, "customer": customer, "status": status,
			"latest_invoice": map[string]any{
				"id": currentInvoice, "billing_reason": "subscription_cycle", "status": invoiceStatus,
				"attempted": true, "amount_remaining": remaining,
				"status_transitions": map[string]any{"finalized_at": finalized.Unix()},
			},
			"items": map[string]any{"data": []any{map[string]any{
				"id": "si_" + suffix, "quantity": 1, "current_period_start": start.Unix(),
				"current_period_end": end.Unix(), "price": map[string]any{"id": code},
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		snapshot = body
		mu.Unlock()
	}
	setSnapshot("past_due", invoice, "open", 800, start)
	stripe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/subscriptions/"+subscription || r.URL.Query().Get("expand[]") != "latest_invoice" {
			http.Error(w, "subscription invoice expansion required", http.StatusBadRequest)
			return
		}
		mu.Lock()
		body := append([]byte(nil), snapshot...)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer stripe.Close()
	service := billing.NewWorkspaceService(store, billing.HTTPStripeClient{BaseURL: stripe.URL, APIKey: "sk_test_fixture", Client: stripe.Client()}, "")
	service.ConfigureNotificationMail(config.TransactionalMail{ConsoleOrigin: "https://console.example.test"})
	t.Cleanup(mailtest.On(t, store))
	apply := func(eventID, eventType, eventInvoice string) {
		t.Helper()
		raw := fmt.Sprintf(`{"id":%q,"type":%q,"created":%d,"data":{"object":{"id":%q,"object":"invoice","billing_reason":"subscription_cycle","attempt_count":2,"parent":{"type":"subscription_details","subscription_details":{"subscription":%q}}}}}`,
			eventID, eventType, now.Unix(), eventInvoice, subscription)
		event, err := billing.ParseStripeWebhook([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.HandleWebhook(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	counts := func(wantAnnouncements, wantMail int) {
		t.Helper()
		for i, account := range ids {
			var got int
			if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.announcements WHERE created_by='system' AND audience_kind='user' AND audience_value=$1 AND idempotency_key LIKE 'renewal-payment:%'`, account).Scan(&got); err != nil {
				t.Fatal(err)
			}
			want := 0
			if i < 3 {
				want = wantAnnouncements
			}
			if got != want {
				t.Errorf("notices for %s = %d, want %d", account, got, want)
			}
			var mail int
			if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE payload->'to' @> jsonb_build_array($1::text)`, account+"@example.test").Scan(&mail); err != nil {
				t.Fatal(err)
			}
			want = 0
			if i < 3 {
				want = wantMail
			}
			if mail != want {
				t.Errorf("mail for %s = %d, want %d", account, mail, want)
			}
		}
	}
	apply("evt_payment_failed_1_"+suffix, "invoice.payment_failed", invoice)
	apply("evt_payment_failed_retry_"+suffix, "invoice.payment_failed", invoice)
	counts(1, 1)
	var adminHTML, billingHTML string
	if err := store.SQL().QueryRowContext(ctx, `SELECT payload->>'html' FROM paperboat.transactional_mail_outbox WHERE payload->'to' @> jsonb_build_array($1::text) AND payload->>'subject' LIKE '%payment failed%'`, ids[1]+"@example.test").Scan(&adminHTML); err != nil || strings.Contains(adminHTML, "https://console.example.test/billing") || !strings.Contains(adminHTML, "Ask the owner or a billing admin") {
		t.Fatalf("admin mail = %q, err %v", adminHTML, err)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT payload->>'html' FROM paperboat.transactional_mail_outbox WHERE payload->'to' @> jsonb_build_array($1::text) AND payload->>'subject' LIKE '%payment failed%'`, ids[2]+"@example.test").Scan(&billingHTML); err != nil || !strings.Contains(billingHTML, "https://console.example.test/billing") {
		t.Fatalf("billing admin mail = %q, err %v", billingHTML, err)
	}
	exec(`UPDATE paperboat.billing_workspaces SET renewal_grace_until=now()-interval '1 second' WHERE id=$1`, workspace)
	if err := service.ReconcileExpiredRenewals(ctx, 8); err != nil {
		t.Fatal(err)
	}
	if err := service.ReconcileExpiredRenewals(ctx, 8); err != nil {
		t.Fatal(err)
	}
	counts(2, 2)
	// The failed-payment event is now stale: Stripe's current snapshot is paid, so only the recovery bell is added.
	setSnapshot("active", invoice, "paid", 0, start)
	apply("evt_payment_paid_"+suffix, "invoice.payment_failed", invoice)
	counts(3, 2)
	var recoveredBody string
	if err := store.SQL().QueryRowContext(ctx, `SELECT body FROM paperboat.announcements WHERE created_by='system' AND audience_kind='user' AND audience_value=$1 AND idempotency_key LIKE 'renewal-payment:%' ORDER BY created_at DESC,id DESC LIMIT 1`, ids[0]).Scan(&recoveredBody); err != nil || !strings.Contains(recoveredBody, "work again") {
		t.Fatalf("recovery body after pause = %q, err %v", recoveredBody, err)
	}
	// A later renewal invoice is a separate notification key and gets its own failure notice.
	secondInvoice := invoice + "_next"
	setSnapshot("past_due", secondInvoice, "open", 800, now)
	apply("evt_payment_failed_2_"+suffix, "invoice.payment_failed", secondInvoice)
	counts(4, 3)
}

func TestTeamRenewalLongNameSecondInvoiceAndNoticeIsolation(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	f := newRenewalFixture(t, store, suffix, true)
	team, invoice := "long_team_"+suffix, "in_"+suffix
	workspace := "team:" + team
	longName := strings.Repeat("T", 128)
	owner := "long_owner_" + suffix
	admin := "long_admin_" + suffix
	unverified := "long_unverified_" + suffix
	lateAdmin := "long_late_admin_" + suffix
	users := []string{owner, admin, unverified, lateAdmin}
	t.Cleanup(func() {
		f.cleanup(workspace, team, users)
	})
	for i, id := range users {
		verified := i != 2
		f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,$1||'@example.test',$2,'active')`, id, verified)
	}
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,display_name,generation) VALUES($1,$2,$3,1)`, team, owner, longName)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES
($1,$2,1,'member',true),($1,$3,1,'admin',true),($1,$4,1,'billing',true)`, team, owner, admin, unverified)
	f.exec(`INSERT INTO paperboat.billing_products(id,code,provider,provider_product_id,provider_price_id,catalog_type,catalog_ref,active) VALUES($1,$1,'stripe',$1,$1,'team_subscription','{}',true)`, f.code)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,provider_customer_id,provider_subscription_id,state,product_code,period_start,period_end)
VALUES($1,$2,$3,$4,'active',$5,$6,$7)`, workspace, team, f.customer, f.subscription, f.code, f.start, f.end)

	// 128-character team name with an admin: reconciliation commits and notice stays within 280 runes with full instruction.
	f.setSnapshot("past_due", invoice, "open", 800, f.start)
	f.apply("evt_long_1_"+suffix, "invoice.payment_failed", invoice)
	var state string
	if err := store.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.billing_workspaces WHERE id=$1`, workspace).Scan(&state); err != nil || state != "past_due" {
		t.Fatalf("state after 128-char name failure = %q, err %v", state, err)
	}
	adminBodies := f.bellBodies(admin)
	if len(adminBodies) != 1 || utf8.RuneCountInString(adminBodies[0]) > announcements.MaxBody ||
		!strings.Contains(adminBodies[0], "…") || !strings.Contains(adminBodies[0], "Ask the owner or a billing admin to pay in Billing.") {
		t.Fatalf("admin long-name notice = %v", adminBodies)
	}
	if got := f.mailCount(owner); got != 1 {
		t.Fatalf("verified owner mail = %d, want 1", got)
	}
	if got := f.mailCount(admin); got != 1 {
		t.Fatalf("verified admin mail = %d, want 1", got)
	}
	if len(f.bellBodies(unverified)) != 1 || f.mailCount(unverified) != 0 {
		t.Fatalf("unverified billing admin bell=%v mail=%d, want 1 bell and 0 mail", f.bellBodies(unverified), f.mailCount(unverified))
	}

	// Expire grace and pause once.
	f.exec(`UPDATE paperboat.billing_workspaces SET renewal_grace_until=now()-interval '1 second' WHERE id=$1`, workspace)
	if err := f.service.ReconcileExpiredRenewals(ctx, 8); err != nil {
		t.Fatal(err)
	}
	if len(f.bellBodies(owner)) != 2 || len(f.bellBodies(admin)) != 2 || len(f.bellBodies(unverified)) != 2 {
		t.Fatalf("expected failed + paused bells for all three recipients")
	}
	if f.mailCount(unverified) != 0 || f.mailCount(owner) != 2 || f.mailCount(admin) != 2 {
		t.Fatalf("mail after pause: owner=%d admin=%d unverified=%d", f.mailCount(owner), f.mailCount(admin), f.mailCount(unverified))
	}

	// Second failed invoice and a new admin after the pause must send neither a past-date warning nor a second paused notice.
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, lateAdmin)
	secondInvoice := invoice + "_unpaid_2"
	f.setSnapshot("past_due", secondInvoice, "open", 800, f.now)
	f.apply("evt_long_2_"+suffix, "invoice.payment_failed", secondInvoice)
	if err := f.service.ReconcileExpiredRenewals(ctx, 8); err != nil {
		t.Fatal(err)
	}
	if len(f.bellBodies(owner)) != 2 || len(f.bellBodies(admin)) != 2 || len(f.bellBodies(lateAdmin)) != 0 {
		t.Fatalf("unexpected notices after pause: owner=%d admin=%d lateAdmin=%d", len(f.bellBodies(owner)), len(f.bellBodies(admin)), len(f.bellBodies(lateAdmin)))
	}
	if f.mailCount(owner) != 2 || f.mailCount(admin) != 2 || f.mailCount(lateAdmin) != 0 {
		t.Fatalf("unexpected mails after pause: owner=%d admin=%d lateAdmin=%d", f.mailCount(owner), f.mailCount(admin), f.mailCount(lateAdmin))
	}

	// Paid after pause, then a failing announcement trigger for owner only: reconciliation and admin's notice still commit.
	f.setSnapshot("active", secondInvoice, "paid", 0, f.now)
	f.apply("evt_long_paid_"+suffix, "invoice.payment_succeeded", secondInvoice)
	fnName := "paperboat.fail_notice_" + suffix
	trgName := "fail_notice_" + suffix
	f.exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF NEW.audience_value='%s' THEN RAISE EXCEPTION 'notice blocked'; END IF; RETURN NEW; END $$`, fnName, owner))
	f.exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON paperboat.announcements FOR EACH ROW EXECUTE FUNCTION %s()`, trgName, fnName))
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = store.SQL().ExecContext(bg, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON paperboat.announcements`, trgName))
		_, _ = store.SQL().ExecContext(bg, fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, fnName))
	})
	thirdInvoice := invoice + "_after_paid_3"
	f.setSnapshot("past_due", thirdInvoice, "open", 800, f.now)
	f.apply("evt_long_3_"+suffix, "invoice.payment_failed", thirdInvoice)
	var eventRecorded bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.stripe_events WHERE id=$1)`, "evt_long_3_"+suffix).Scan(&eventRecorded); err != nil || !eventRecorded {
		t.Fatalf("stripe event rolled back on notice failure: recorded=%v err=%v", eventRecorded, err)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.billing_workspaces WHERE id=$1`, workspace).Scan(&state); err != nil || state != "past_due" {
		t.Fatalf("state rolled back on notice failure = %q, err %v", state, err)
	}
	if len(f.bellBodies(owner)) != 3 || len(f.bellBodies(admin)) != 4 {
		t.Fatalf("expected savepoint to isolate owner's blocked notice: owner=%d admin=%d", len(f.bellBodies(owner)), len(f.bellBodies(admin)))
	}
}

func TestRenewalPaidInGraceAndMailOff(t *testing.T) {
	store := testStore(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	f := newRenewalFixture(t, store, suffix, false)
	team, invoice := "grace_team_"+suffix, "in_"+suffix
	workspace := "team:" + team
	owner := "grace_owner_" + suffix
	t.Cleanup(func() { f.cleanup(workspace, team, []string{owner}) })
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,$1||'@example.test',true,'active')`, owner)
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,display_name,generation) VALUES($1,$2,'Grace Team',1)`, team, owner)
	f.exec(`INSERT INTO paperboat.billing_products(id,code,provider,provider_product_id,provider_price_id,catalog_type,catalog_ref,active) VALUES($1,$1,'stripe',$1,$1,'team_subscription','{}',true)`, f.code)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,provider_customer_id,provider_subscription_id,state,product_code,period_start,period_end)
VALUES($1,$2,$3,$4,'active',$5,$6,$7)`, workspace, team, f.customer, f.subscription, f.code, f.start, f.end)

	f.setSnapshot("past_due", invoice, "open", 800, f.start)
	f.apply("evt_grace_fail_"+suffix, "invoice.payment_failed", invoice)
	f.setSnapshot("active", invoice, "paid", 0, f.start)
	f.apply("evt_grace_paid_"+suffix, "invoice.payment_succeeded", invoice)

	bodies := f.bellBodies(owner)
	if len(bodies) != 2 || bodies[1] != "The payment for Grace Team went through. Nothing was interrupted." {
		t.Fatalf("paid-in-grace bells = %v", bodies)
	}
	if got := f.mailCount(owner); got != 0 {
		t.Fatalf("mail off queued %d messages, want 0", got)
	}
}

func TestPersonalRenewalNoticesGracePausePaid(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	f := newRenewalFixture(t, store, suffix, true)
	user, invoice := "pro_user_"+suffix, "in_"+suffix
	workspace := "personal:" + user
	t.Cleanup(func() { f.cleanup(workspace, "", []string{user}) })
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,$1||'@example.test',true,'active')`, user)
	f.exec(`INSERT INTO paperboat.billing_products(id,code,provider,provider_product_id,provider_price_id,catalog_type,catalog_ref,active) VALUES($1,$1,'stripe',$1,$1,'personal_subscription','{}',true)`, f.code)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,user_id,provider_customer_id,provider_subscription_id,state,product_code,period_start,period_end)
VALUES($1,$2,$3,$4,'active',$5,$6,$7)`, workspace, user, f.customer, f.subscription, f.code, f.start, f.end)

	// Fail -> pay inside grace.
	f.setSnapshot("past_due", invoice, "open", 800, f.start)
	f.apply("evt_pro_fail_1_"+suffix, "invoice.payment_failed", invoice)
	f.setSnapshot("active", invoice, "paid", 0, f.start)
	f.apply("evt_pro_paid_1_"+suffix, "invoice.payment_succeeded", invoice)

	// Fail again -> grace ends -> pause -> pay after pause.
	invoice2 := invoice + "_2"
	f.setSnapshot("past_due", invoice2, "open", 800, f.now)
	f.apply("evt_pro_fail_2_"+suffix, "invoice.payment_failed", invoice2)
	f.exec(`UPDATE paperboat.billing_workspaces SET renewal_grace_until=now()-interval '1 second' WHERE id=$1`, workspace)
	if err := f.service.ReconcileExpiredRenewals(ctx, 8); err != nil {
		t.Fatal(err)
	}
	f.setSnapshot("active", invoice2, "paid", 0, f.now)
	f.apply("evt_pro_paid_2_"+suffix, "invoice.payment_succeeded", invoice2)

	bodies := f.bellBodies(user)
	if len(bodies) != 5 {
		t.Fatalf("personal bells (%d) = %v", len(bodies), bodies)
	}
	if !strings.HasPrefix(bodies[0], "Payment failed. Pro stays until ") ||
		bodies[1] != "Your payment went through. Pro stays active." ||
		!strings.HasPrefix(bodies[2], "Payment failed. Pro stays until ") ||
		bodies[3] != "Pro ended because the payment failed. This workspace is on Free until it is paid." ||
		bodies[4] != "Payment succeeded. Pro is active again." {
		t.Fatalf("personal bells = %v", bodies)
	}
	if got := f.mailCount(user); got != 3 {
		t.Fatalf("personal mails = %d, want 3 (fail, fail, free)", got)
	}
}

func TestReconcileExpiredRenewalsConcurrentWorkers(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	f := newRenewalFixture(t, store, suffix, true)
	team, invoice := "race_team_"+suffix, "in_"+suffix
	workspace := "team:" + team
	owner := "race_owner_" + suffix
	admin := "race_admin_" + suffix
	users := []string{owner, admin}
	t.Cleanup(func() { f.cleanup(workspace, team, users) })
	for _, id := range users {
		f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,$1||'@example.test',true,'active')`, id)
	}
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,display_name,generation) VALUES($1,$2,'Race Team',1)`, team, owner)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, admin)
	f.exec(`INSERT INTO paperboat.billing_products(id,code,provider,provider_product_id,provider_price_id,catalog_type,catalog_ref,active) VALUES($1,$1,'stripe',$1,$1,'team_subscription','{}',true)`, f.code)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,provider_customer_id,provider_subscription_id,state,product_code,period_start,period_end,renewal_grace_until,renewal_grace_invoice_id)
VALUES($1,$2,$3,$4,'past_due',$5,$6,$7,now()-interval '1 second',$8)`, workspace, team, f.customer, f.subscription, f.code, f.start, f.end, invoice)
	f.setSnapshot("past_due", invoice, "open", 800, f.start)

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- f.service.ReconcileExpiredRenewals(ctx, 8)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent ReconcileExpiredRenewals error: %v", err)
		}
	}
	for _, id := range users {
		if got := len(f.bellBodies(id)); got != 1 {
			t.Fatalf("bell notices for %s = %d, want 1", id, got)
		}
		if got := f.mailCount(id); got != 1 {
			t.Fatalf("mail notices for %s = %d, want 1", id, got)
		}
	}
	var expiredInvoice string
	if err := store.SQL().QueryRowContext(ctx, `SELECT renewal_grace_expired_invoice_id FROM paperboat.billing_workspaces WHERE id=$1`, workspace).Scan(&expiredInvoice); err != nil || expiredInvoice != invoice {
		t.Fatalf("renewal_grace_expired_invoice_id = %q, want %q, err %v", expiredInvoice, invoice, err)
	}
}

// Pro ending for a failed payment pauses tunnels: the owner is told once, whichever of the two jobs runs first, and again
// running them (as after a restart) adds nothing. A cancelled Pro has only the pause notice.
func TestOneNoticeWhenProEndsAndTunnelsPausePostgres(t *testing.T) {
	const unpaid = "Pro ended because the payment failed. 2 tunnels are paused. Paying brings them back."
	for _, c := range []struct {
		name                     string
		cancelled, noticeFirst   bool
		paymentBell, tunnelsBell string
	}{
		{name: "tunnels paused first", paymentBell: unpaid},
		{name: "notice first", noticeFirst: true, paymentBell: unpaid},
		{name: "cancelled", cancelled: true, tunnelsBell: "2 tunnels are paused because Pro ended. They start again by themselves when you upgrade."},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newProWorkspace(t, 4, 0)
			w.freeRuns(2)
			f := newRenewalFixture(t, w.store, w.user, true)
			f.code = "pro-test-" + w.x
			t.Cleanup(func() { f.cleanup("personal:"+w.user, "", []string{w.user}) })
			w.exec(`INSERT INTO paperboat.billing_products(id,code,provider,provider_product_id,provider_price_id,catalog_type,catalog_ref,active) VALUES($1,$1,'stripe',$1,$1,'personal_subscription','{}',true)`, f.code)
			if c.cancelled {
				w.endPro()
			} else {
				f.setSnapshot("past_due", "in_"+w.x, "open", 800, f.now)
				w.exec(`UPDATE paperboat.billing_workspaces SET state='past_due',renewal_grace_until=now()-interval '1 second',renewal_grace_invoice_id=$2 WHERE user_id=$1`, w.user, "in_"+w.x)
			}
			notice := func() {
				if err := f.service.ReconcileExpiredRenewals(t.Context(), 8); err != nil {
					t.Fatal(err)
				}
			}
			jobs := []func(){w.fit, notice}
			if c.noticeFirst {
				jobs = []func(){notice, w.fit}
			}
			for _, job := range append(jobs, jobs...) {
				job()
			}
			w.want("Pro ended", w.web[:2], 2, 0)
			if got := strings.Join(f.bellBodies(w.user), "|"); got != c.paymentBell {
				t.Fatalf("payment bell = %q, want %q", got, c.paymentBell)
			}
			if got := w.notices("tunnels-paused:"); got != c.tunnelsBell {
				t.Fatalf("tunnels bell = %q, want %q", got, c.tunnelsBell)
			}
			if got := f.mailCount(w.user); got != 1 {
				t.Fatalf("%d mails, want 1", got)
			}
		})
	}
}
