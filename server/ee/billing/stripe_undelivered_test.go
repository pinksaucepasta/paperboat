package billing_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
)

// undelivered is a Stripe with three events nobody took, on two pages. worked fails the test unless each was worked
// through once, oldest first. onRead hears of every subscription Stripe is asked for; handling an event asks twice in a row.
func undelivered(t *testing.T, store *db.DB, onRead func(sub string)) (service *billing.WorkspaceService, recorded func() int, worked func()) {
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
			onRead(id[:5])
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
	t.Cleanup(stripe.Close)
	recorded = func() (n int) {
		if err := store.SQL().QueryRowContext(context.Background(), `SELECT count(*) FROM paperboat.stripe_events WHERE id LIKE $1`, "evt_%"+x).Scan(&n); err != nil {
			t.Error(err)
		}
		return n
	}
	worked = func() {
		t.Helper()
		if want := []string{"sub_1", "sub_2", "sub_3"}; !slices.Equal(slices.Compact(read), want) {
			t.Fatalf("subscriptions read = %v, want %v", read, want)
		}
		if n := recorded(); n != 3 {
			t.Fatalf("recorded %d events, want 3", n)
		}
	}
	return billing.NewWorkspaceService(store, billing.HTTPStripeClient{BaseURL: stripe.URL, APIKey: "sk_test_x", Client: stripe.Client()}, "workspace-test-key"), recorded, worked
}

// After a maintenance the events Stripe could not deliver are fetched, page after page, and worked through oldest first,
// each once.
func TestUndeliveredEventsAreWorkedThroughOnce(t *testing.T) {
	service, _, worked := undelivered(t, testStore(t), func(string) {})
	for range 2 {
		if err := service.FetchUndelivered(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	worked()
}

// stopsWhen is a context that is canceled when it is asked and due says so: exactly between two events.
type stopsWhen struct {
	context.Context
	asking *sync.Mutex // database/sql reads Err in the background too: none is still asking once it is canceled
	cancel context.CancelFunc
	due    func() bool
}

func (c stopsWhen) Err() error {
	c.asking.Lock()
	defer c.asking.Unlock()
	if c.Context.Err() == nil && c.due() {
		c.cancel()
	}
	return c.Context.Err()
}

// A catch-up stopped in the middle is not done: the next one takes the rest, nothing twice, and then no other starts.
func TestAStoppedCatchUpGoesOn(t *testing.T) {
	for _, between := range []bool{false, true} {
		t.Run(fmt.Sprintf("between two events %t", between), func(t *testing.T) {
			store := testStore(t)
			clean := func() {
				if _, err := store.Pool().Exec(context.Background(), `DELETE FROM paperboat.maintenance`); err != nil {
					t.Error(err)
				}
			}
			clean()
			t.Cleanup(clean)
			if err := maintenance.StoreEnd(context.Background(), store); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			service, recorded, worked := undelivered(t, store, func(sub string) {
				if !between && sub == "sub_2" {
					cancel()
				}
			})
			fetched := 0
			var fetchErr error
			fetch := func(ctx context.Context) error {
				fetched++
				fetchErr = service.FetchUndelivered(ctx)
				return fetchErr
			}
			stopped := stopsWhen{ctx, &sync.Mutex{}, cancel, func() bool { return between && recorded() == 1 }}
			if err := maintenance.CatchUpPayments(stopped, store, fetch); err == nil || !errors.Is(fetchErr, context.Canceled) {
				t.Fatalf("a stopped catch-up = %v, its fetch = %v", err, fetchErr)
			}
			if n := recorded(); n != 1 {
				t.Fatalf("recorded %d events before the stop, want 1", n)
			}
			for range 2 {
				if err := maintenance.CatchUpPayments(context.Background(), store, fetch); err != nil {
					t.Fatal(err)
				}
			}
			if fetched != 2 {
				t.Fatalf("fetched %d times, want 2: the stopped one and the one after it", fetched)
			}
			worked()
		})
	}
}
