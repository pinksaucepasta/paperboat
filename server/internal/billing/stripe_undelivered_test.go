package billing_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/billing"
)

// After a maintenance the events Stripe could not deliver are fetched, page after page, and worked through oldest first,
// each once.
func TestUndeliveredEventsAreWorkedThroughOnce(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	t.Cleanup(func() {
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.stripe_events WHERE id LIKE $1`, "evt_%"+x)
	})
	var read []string
	stripe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		event := func(n int) string {
			return fmt.Sprintf(`{"id":"evt_%d_%s","type":"customer.subscription.updated","data":{"object":{"id":"sub_%d_%s","object":"subscription"}}}`, n, x, n, x)
		}
		if id, ok := strings.CutPrefix(r.URL.Path, "/v1/subscriptions/"); ok {
			read = append(read, id[:5])
			fmt.Fprintf(w, `{"id":%q,"customer":"cus_%s","status":"active","items":{"data":[{"id":"si_1","quantity":1,"current_period_start":1700000000,"current_period_end":1702592000,"price":{"id":"price_any"}}]}}`, id, x)
			return
		}
		q := r.URL.Query()
		if r.URL.Path != "/v1/events" || q.Get("delivery_success") != "false" {
			http.NotFound(w, r)
			return
		}
		switch q.Get("starting_after") { // newest first, as Stripe lists them
		case "":
			fmt.Fprintf(w, `{"data":[%s,%s],"has_more":true}`, event(3), event(2))
		case "evt_2_" + x:
			fmt.Fprintf(w, `{"data":[%s],"has_more":false}`, event(1))
		default:
			http.NotFound(w, r)
		}
	}))
	defer stripe.Close()
	service := billing.NewWorkspaceService(store, billing.HTTPStripeClient{BaseURL: stripe.URL, APIKey: "sk_test_x", Client: stripe.Client()}, "workspace-test-key")
	for range 2 {
		if err := service.FetchUndelivered(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Handling one event reads its subscription twice in a row.
	if want := []string{"sub_1", "sub_2", "sub_3"}; !slices.Equal(slices.Compact(read), want) {
		t.Fatalf("subscriptions read = %v, want %v", read, want)
	}
	var recorded int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.stripe_events WHERE id LIKE $1`, "evt_%"+x).Scan(&recorded); err != nil || recorded != 3 {
		t.Fatalf("recorded %d events, %v", recorded, err)
	}
}
