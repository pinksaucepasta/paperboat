package billing

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPStripeClientGetPriceValidatesRecurringLicensedPrice(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantErr    bool
	}{
		{"valid", `{"id":"price_ok","object":"price","active":true,"livemode":false,"currency":"usd","product":"prod_ok","type":"recurring","unit_amount":1200,"recurring":{"interval":"month","interval_count":1,"usage_type":"licensed"}}`, false},
		{"inactive-archive", `{"id":"price_ok","object":"price","active":false,"livemode":false,"currency":"usd","product":"prod_ok","type":"recurring","unit_amount":1200,"recurring":{"interval":"month","interval_count":1,"usage_type":"licensed"}}`, false},
		{"free", `{"id":"price_ok","object":"price","active":true,"livemode":false,"currency":"usd","product":"prod_ok","type":"recurring","unit_amount":0,"recurring":{"interval":"month","interval_count":1,"usage_type":"licensed"}}`, true},
		{"metered", `{"id":"price_ok","object":"price","active":true,"livemode":false,"currency":"usd","product":"prod_ok","type":"recurring","unit_amount":1200,"recurring":{"interval":"month","interval_count":1,"usage_type":"metered"}}`, true},
		{"custom-amount", `{"id":"price_ok","object":"price","active":true,"livemode":false,"currency":"usd","product":"prod_ok","type":"recurring","unit_amount":null,"recurring":{"interval":"month","interval_count":1,"usage_type":"licensed"}}`, true},
		{"invalid-currency", `{"id":"price_ok","object":"price","active":true,"livemode":false,"currency":"US","product":"prod_ok","type":"recurring","unit_amount":1200,"recurring":{"interval":"month","interval_count":1,"usage_type":"licensed"}}`, true},
		{"compound-interval", `{"id":"price_ok","object":"price","active":true,"livemode":false,"currency":"usd","product":"prod_ok","type":"recurring","unit_amount":1200,"recurring":{"interval":"month","interval_count":2,"usage_type":"licensed"}}`, true},
		{"unsupported-daily", `{"id":"price_ok","object":"price","active":true,"livemode":false,"currency":"usd","product":"prod_ok","type":"recurring","unit_amount":1200,"recurring":{"interval":"day","interval_count":1,"usage_type":"licensed"}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/prices/price_ok" {
					t.Fatalf("request %s %s", r.Method, r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer sk_test_operator" {
					t.Fatal("missing Stripe authorization")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			price, err := (HTTPStripeClient{BaseURL: server.URL, APIKey: "sk_test_operator"}).GetPrice(context.Background(), "price_ok")
			if tc.wantErr != (err != nil) {
				t.Fatalf("price=%+v err=%v", price, err)
			}
			if !tc.wantErr && (price.ProductID != "prod_ok" || price.UnitAmount != 1200 || price.Currency != "usd" || price.Interval != "month" || (tc.name == "inactive-archive" && price.Active)) {
				t.Fatalf("price=%+v", price)
			}
		})
	}
}

// stripeCalls answers the catalogue's requests as Stripe does and keeps what was sent.
func stripeCalls(t *testing.T, answer func(r *http.Request) (int, string)) (HTTPStripeClient, *[]string) {
	t.Helper()
	calls := &[]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		*calls = append(*calls, r.Method+" "+r.URL.Path+" "+r.Form.Encode())
		status, body := answer(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return HTTPStripeClient{BaseURL: server.URL, APIKey: "sk_test_catalogue"}, calls
}

func TestCatalogueRequestsToStripe(t *testing.T) {
	const price = `{"id":"price_new","object":"price","active":true,"livemode":false,"currency":"usd","product":"paperboat_pro","type":"recurring","lookup_key":"paperboat-pro-month","unit_amount":800,"recurring":{"interval":"month","interval_count":1,"usage_type":"licensed"}}`
	client, calls := stripeCalls(t, func(r *http.Request) (int, string) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/products/paperboat_pro":
			return http.StatusNotFound, `{"error":{}}`
		case "POST /v1/products":
			return http.StatusOK, `{"id":"paperboat_pro","livemode":false}`
		case "POST /v1/prices":
			return http.StatusOK, price
		case "GET /v1/prices":
			return http.StatusOK, `{"data":[` + price + `]}`
		case "GET /v1/billing_portal/configurations/bpc_1":
			return http.StatusOK, `{"id":"bpc_1","livemode":false,"features":{"subscription_update":{"enabled":true}}}`
		}
		return http.StatusOK, `{"id":"bpc_1","livemode":false}`
	})
	made, err := client.CreatePrice(t.Context(), NewStripePrice{ProductID: "paperboat_pro", ProductName: "Paperboat Pro", LookupKey: "paperboat-pro-month", Interval: "month", Cents: 800}, "key")
	if err != nil || made.ID != "price_new" || made.UnitAmount != 800 {
		t.Fatalf("made=%+v err=%v", made, err)
	}
	found, err := client.PricesByLookupKey(t.Context(), []string{"paperboat-pro-month"})
	if err != nil || found["paperboat-pro-month"].ID != "price_new" {
		t.Fatalf("found=%+v err=%v", found, err)
	}
	if err := client.OfferInPortal(t.Context(), "bpc_1", map[string][]string{"paperboat_pro": {"price_new", "price_year"}}); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(*calls, "\n")
	for _, want := range []string{
		"POST /v1/products id=paperboat_pro&name=Paperboat+Pro",
		"POST /v1/prices currency=usd&lookup_key=paperboat-pro-month&product=paperboat_pro&recurring%5Binterval%5D=month&transfer_lookup_key=true&unit_amount=800",
		"GET /v1/prices active=true&limit=100&lookup_keys%5B%5D=paperboat-pro-month",
		"POST /v1/billing_portal/configurations/bpc_1 features%5Bsubscription_update%5D%5Bproducts%5D%5B0%5D%5Bprices%5D%5B%5D=price_new&features%5Bsubscription_update%5D%5Bproducts%5D%5B0%5D%5Bprices%5D%5B%5D=price_year&features%5Bsubscription_update%5D%5Bproducts%5D%5B0%5D%5Bproduct%5D=paperboat_pro",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("Stripe did not get %q in\n%s", want, all)
		}
	}
}

func TestCatalogueNamesTheMissingStripePermission(t *testing.T) {
	for refused, want := range map[string]string{"/v1/products/paperboat_pro": "Products: Write", "/v1/prices": "Prices: Write", "/v1/billing_portal/configurations/bpc_1": "Customer portal: Write"} {
		client, _ := stripeCalls(t, func(r *http.Request) (int, string) {
			if r.URL.Path == refused {
				return http.StatusForbidden, `{"error":{}}`
			}
			return http.StatusOK, `{"id":"paperboat_pro","livemode":false}`
		})
		_, err := client.CreatePrice(t.Context(), NewStripePrice{ProductID: "paperboat_pro", ProductName: "Paperboat Pro", LookupKey: "k", Interval: "month", Cents: 800}, "key")
		if strings.HasPrefix(refused, "/v1/billing_portal") {
			err = client.OfferInPortal(t.Context(), "bpc_1", nil)
		}
		var missing *StripePermissionError
		if !errors.As(err, &missing) || missing.Permission != want {
			t.Errorf("%s refused: %v, want %q", refused, err, want)
		}
	}
}
