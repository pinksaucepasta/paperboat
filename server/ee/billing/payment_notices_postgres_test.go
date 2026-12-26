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

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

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
	service.ConfigureNotificationMail(config.TransactionalMail{From: "Paperboat <noreply@example.test>", ConsoleOrigin: "https://console.example.test"}, true)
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
	// A later renewal invoice is a separate notification key and gets its own failure notice.
	secondInvoice := invoice + "_next"
	setSnapshot("past_due", secondInvoice, "open", 800, now)
	apply("evt_payment_failed_2_"+suffix, "invoice.payment_failed", secondInvoice)
	counts(4, 3)
}
