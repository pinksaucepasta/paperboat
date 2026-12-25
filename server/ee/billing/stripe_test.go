package billing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStripeRejectsLiveKeyBeforeSendingRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("live credential reached provider") }))
	defer server.Close()
	for _, key := range []string{"sk_live_test", "rk_live_test"} {
		client := HTTPStripeClient{BaseURL: server.URL, APIKey: key, Client: server.Client()}
		if _, err := client.CreateCustomer(context.Background(), "team:one", "test@example.test", "op"); err == nil {
			t.Fatal("live key accepted")
		}
	}
}

func TestStripeTakesALiveKeyOnlyWhenAllowed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"cus_live","livemode":true}`)
	}))
	defer server.Close()
	client := HTTPStripeClient{BaseURL: server.URL, APIKey: "sk_live_test", Client: server.Client(), AllowLive: true}
	if id, err := client.CreateCustomer(context.Background(), "team:one", "test@example.test", "op"); err != nil || id != "cus_live" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	client.APIKey, client.AllowLive = "sk_test_secret", false
	if _, err := client.CreateCustomer(context.Background(), "team:one", "test@example.test", "op"); err == nil {
		t.Fatal("a live answer was accepted")
	}
}

func TestHTTPStripeClientRequestsPreserveWorkspaceCustomerAndQuantity(t *testing.T) {
	var requests []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Stripe-Version") != "2026-09-30.endive" || r.Header.Get("Authorization") != "Bearer sk_test_secret" {
			t.Errorf("headers = %#v", r.Header)
		}
		if r.Method == http.MethodPost {
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			requests = append(requests, r.PostForm)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/customers":
			io.WriteString(w, `{"id":"cus_team","livemode":false}`)
		case "/v1/checkout/sessions":
			io.WriteString(w, `{"id":"cs_test_1","url":"https://checkout.stripe.test/cs_test_1","customer":"cus_team","livemode":false}`)
		case "/v1/subscriptions/sub_team":
			io.WriteString(w, `{"id":"sub_team","customer":"cus_team","status":"active","livemode":false,"metadata":{"paperboat_checkout_operation":"checkout-op"},"cancel_at_period_end":false,"items":{"data":[{"id":"si_team","quantity":4,"current_period_start":1700000000,"current_period_end":1702592000,"price":{"id":"price_team"}}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := HTTPStripeClient{BaseURL: srv.URL, APIKey: "sk_test_secret", Client: srv.Client()}
	id, err := c.CreateCustomer(context.Background(), "team_1", "owner@example.com", "customer-op")
	if err != nil || id != "cus_team" {
		t.Fatalf("customer=%q err=%v", id, err)
	}
	s, err := c.CreateSubscriptionCheckout(context.Background(), StripeCheckoutInput{CustomerID: id, PriceID: "price_team", Quantity: 4, SuccessURL: "https://paperboat.test/success", CancelURL: "https://paperboat.test/cancel", IdempotencyKey: "checkout-op"})
	if err != nil || s.ProviderCustomerID != id {
		t.Fatalf("checkout=%+v err=%v", s, err)
	}
	sub, err := c.UpdateSubscriptionSeats(context.Background(), "sub_team", "si_team", 4, "seats-op")
	if err != nil || sub.Quantity != 4 || sub.CheckoutOperation != "checkout-op" || sub.PeriodStart.Unix() != 1700000000 || sub.PeriodEnd.Unix() != 1702592000 {
		t.Fatalf("subscription=%+v err=%v", sub, err)
	}
	if requests[0].Get("metadata[workspace_id]") != "team_1" || requests[1].Get("managed_payments[enabled]") != "false" || requests[1].Get("customer") != "cus_team" || requests[1].Get("line_items[0][quantity]") != "4" || requests[1].Get("metadata[paperboat_checkout_operation]") != "checkout-op" || requests[1].Get("subscription_data[metadata][paperboat_checkout_operation]") != "checkout-op" || requests[2].Get("proration_behavior") != "always_invoice" || requests[2].Get("items[0][id]") != "si_team" || requests[2].Get("items[0][quantity]") != "4" {
		t.Fatalf("forms=%#v", requests)
	}
}

func TestHTTPStripeClientGetPortalErrorsAndLiveGuard(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/v1/billing_portal/sessions":
			r.ParseForm()
			if r.PostForm.Get("customer") != "cus_only" || r.PostForm.Get("configuration") != "bpc_personal" {
				t.Error("portal customer or configuration scope lost")
			}
			io.WriteString(w, `{"url":"https://billing.stripe.test/test","customer":"cus_only","configuration":"bpc_personal","livemode":false}`)
		case "/v1/subscriptions/sub_live":
			io.WriteString(w, `{"livemode":true}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, strings.Repeat("secret-response", 100000))
		}
	}))
	defer srv.Close()
	c := HTTPStripeClient{BaseURL: srv.URL, APIKey: "sk_test_hidden", Client: srv.Client()}
	portal, err := c.CreatePortal(context.Background(), StripePortalInput{CustomerID: "cus_only", ReturnURL: "https://paperboat.test/account", IdempotencyKey: "portal-op", ConfigurationID: "bpc_personal"})
	if err != nil || portal.URL == "" {
		t.Fatalf("portal=%+v err=%v", portal, err)
	}
	before := requests.Load()
	if _, err := c.CreatePortal(context.Background(), StripePortalInput{CustomerID: "cus_only", ReturnURL: "https://example.test/account", IdempotencyKey: "missing-config"}); !errors.Is(err, ErrStripeUnavailable) || requests.Load() != before {
		t.Fatal("missing scoped configuration reached Stripe's default portal")
	}
	_, err = c.GetSubscription(context.Background(), "sub_live")
	if err == nil || strings.Contains(err.Error(), "sk_test") {
		t.Fatalf("live error=%v", err)
	}
	_, err = c.GetSubscription(context.Background(), "missing")
	var apiErr StripeAPIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 400 || strings.Contains(err.Error(), "secret-response") {
		t.Fatalf("api error=%v", err)
	}
}

func TestHTTPStripeClientRetrievesExpandedCheckoutIdentity(t *testing.T) {
	malformed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("expand[]") != "line_items" {
			t.Errorf("expand=%q", r.URL.RawQuery)
		}
		if malformed {
			io.WriteString(w, `{"id":"wrong","customer":"cus_one","status":"complete","livemode":false}`)
			return
		}
		io.WriteString(w, `{"id":"cs_one","customer":"cus_one","status":"complete","mode":"subscription","url":"https://checkout.stripe.test/cs_one","subscription":{"id":"sub_one"},"metadata":{"paperboat_checkout_operation":"checkout-one"},"line_items":{"data":[{"quantity":3,"price":{"id":"price_one"}}]},"livemode":false}`)
	}))
	defer srv.Close()
	c := HTTPStripeClient{BaseURL: srv.URL, APIKey: "sk_test_hidden", Client: srv.Client()}
	got, err := c.GetCheckoutSession(context.Background(), "cs_one")
	if err != nil || got.CustomerID != "cus_one" || got.Mode != "subscription" || got.SubscriptionID != "sub_one" || got.CheckoutOperation != "checkout-one" || got.PriceID != "price_one" || got.Quantity != 3 {
		t.Fatalf("checkout=%+v err=%v", got, err)
	}
	malformed = true
	if _, err = c.GetCheckoutSession(context.Background(), "cs_one"); err == nil {
		t.Fatal("mismatched session id accepted")
	}
}

func TestStripeWebhookSignatureRotationToleranceAndParsing(t *testing.T) {
	now := time.Unix(1700000000, 0)
	body := []byte(`{"id":"evt_1","type":"customer.subscription.updated","data":{"object":{"id":"sub_1","object":"subscription"}}}`)
	mac := hmac.New(sha256.New, []byte("whsec_new"))
	mac.Write(append([]byte(strconv.FormatInt(now.Unix(), 10)+"."), body...))
	header := "t=" + strconv.FormatInt(now.Unix(), 10) + ",v1=00,v1=" + hex.EncodeToString(mac.Sum(nil))
	if err := VerifyStripeWebhookSignatureAt(body, header, []string{"whsec_old", "whsec_new"}, 5*time.Minute, now); err != nil {
		t.Fatal(err)
	}
	if err := VerifyStripeWebhookSignatureAt(body, header, []string{"wrong"}, 5*time.Minute, now); err == nil {
		t.Fatal("wrong secret accepted")
	}
	if err := VerifyStripeWebhookSignatureAt(body, header, []string{"whsec_new"}, time.Minute, now.Add(2*time.Minute)); err == nil {
		t.Fatal("stale signature accepted")
	}
	e, err := ParseStripeWebhook(body)
	if err != nil || e.SubscriptionID() != "sub_1" {
		t.Fatalf("event=%+v err=%v", e, err)
	}
	for _, payload := range []string{
		`{"id":"evt_invoice","type":"invoice.payment_failed","data":{"object":{"object":"invoice","parent":{"type":"subscription_details","subscription_details":{"subscription":"sub_1"}}}}}`,
		`{"id":"evt_checkout","type":"checkout.session.completed","data":{"object":{"object":"checkout.session","subscription":"sub_1"}}}`,
	} {
		event, err := ParseStripeWebhook([]byte(payload))
		if err != nil || event.SubscriptionID() != "sub_1" {
			t.Fatalf("provider event lost subscription identity: %v", err)
		}
	}

}

func TestStripeOutcomeUncertainClassification(t *testing.T) {
	for _, status := range []int{http.StatusConflict, http.StatusTooManyRequests, http.StatusInternalServerError} {
		if !stripeOutcomeUncertain(StripeAPIError{StatusCode: status}) {
			t.Fatalf("status %d treated definitive", status)
		}
	}
	if stripeOutcomeUncertain(StripeAPIError{StatusCode: http.StatusBadRequest}) {
		t.Fatal("validation failure treated uncertain")
	}
}

func TestSubscriptionCancelScheduledByPortalCancelAtIsReflected(t *testing.T) {
	body := func(extra string) stripeSubscriptionResponse {
		t.Helper()
		var r stripeSubscriptionResponse
		raw := `{"id":"sub_1","customer":"cus_1","status":"active","cancel_at_period_end":false,` + extra + `"items":{"data":[{"id":"si_1","quantity":2,"current_period_start":1700000000,"current_period_end":1702592000,"price":{"id":"price_1"}}]}}`
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	for name, tc := range map[string]struct {
		extra string
		want  bool
	}{
		"no cancellation":                {``, false},
		"portal cancel_at at period end": {`"cancel_at":1702592000,`, true},
		"cancel_at before period end":    {`"cancel_at":1701000000,`, true},
		"cancel_at after this period":    {`"cancel_at":1710000000,`, false},
	} {
		subscription, err := body(tc.extra).subscription()
		if err != nil || subscription.CancelAtPeriodEnd != tc.want {
			t.Errorf("%s: cancel_at_period_end=%v err=%v, want %v", name, subscription.CancelAtPeriodEnd, err, tc.want)
		}
	}
}

func TestHTTPStripeClientSchedulesCancellationAtPeriodEnd(t *testing.T) {
	var forms []url.Values
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		forms, paths = append(forms, r.PostForm), append(paths, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/v1/subscriptions/sub_gone" {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"resource_missing","message":"No such subscription"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"sub_team","livemode":false,"cancel_at_period_end":true}`)
	}))
	defer srv.Close()
	client := HTTPStripeClient{BaseURL: srv.URL, APIKey: "sk_test_secret", Client: srv.Client()}
	if err := client.ScheduleCancelAtPeriodEnd(context.Background(), "sub_team"); err != nil {
		t.Fatal(err)
	}
	if paths[0] != "POST /v1/subscriptions/sub_team" || forms[0].Get("cancel_at_period_end") != "true" || len(forms[0]) != 1 {
		t.Fatalf("request %v %v", paths, forms)
	}
	if err := client.ScheduleCancelAtPeriodEnd(context.Background(), "sub_gone"); err != nil {
		t.Fatalf("a subscription Stripe no longer has is already ended: %v", err)
	}
}

func TestSubscriptionScheduleIDParsing(t *testing.T) {
	for name, tc := range map[string]struct {
		extra, want string
		bad         bool
	}{
		"absent":   {``, "", false},
		"null":     {`"schedule":null,`, "", false},
		"id":       {`"schedule":"sub_sched_1",`, "sub_sched_1", false},
		"expanded": {`"schedule":{"id":"sub_sched_2","object":"subscription_schedule"},`, "sub_sched_2", false},
		"empty":    {`"schedule":"",`, "", true},
		"garbage":  {`"schedule":5,`, "", true},
	} {
		var r stripeSubscriptionResponse
		raw := `{"id":"sub_1","customer":"cus_1","status":"active",` + tc.extra + `"items":{"data":[{"id":"si_1","quantity":2,"current_period_start":1700000000,"current_period_end":1702592000,"price":{"id":"price_1"}}]}}`
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		sub, err := r.subscription()
		if (err != nil) != tc.bad || sub.ScheduleID != tc.want {
			t.Errorf("%s: schedule=%q err=%v", name, sub.ScheduleID, err)
		}
	}
}

func TestHTTPStripeClientExpiresCheckoutSession(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/checkout/sessions/cs_open/expire":
			io.WriteString(w, `{"id":"cs_open","status":"expired","livemode":false}`)
		case "/v1/checkout/sessions/cs_other/expire":
			io.WriteString(w, `{"id":"cs_wrong","status":"expired","livemode":false}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"Only Checkout Sessions with a status in [\"open\"] can be expired."}}`)
		}
	}))
	defer srv.Close()
	client := HTTPStripeClient{BaseURL: srv.URL, APIKey: "sk_test_secret", Client: srv.Client()}
	if err := client.ExpireCheckoutSession(context.Background(), "cs_open"); err != nil || paths[0] != "POST /v1/checkout/sessions/cs_open/expire" {
		t.Fatalf("expire: %v %v", err, paths)
	}
	if err := client.ExpireCheckoutSession(context.Background(), "cs_other"); err == nil {
		t.Fatal("a response for another session was accepted")
	}
	if err := client.ExpireCheckoutSession(context.Background(), "cs_complete"); err == nil {
		t.Fatal("a refused expiry was reported as done")
	}
}
