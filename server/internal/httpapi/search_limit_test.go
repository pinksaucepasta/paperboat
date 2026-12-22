package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// One account's searches are limited (429 with Retry-After) without slowing anyone else's, and typing in the
// console (a request every 200 ms at most) stays inside the limit.
func TestSearchIsLimitedPerAccount(t *testing.T) {
	rates := config.Default().RateLimits
	if rates.SearchPerMinute < 5*60 {
		t.Fatalf("%d searches a minute is less than typing asks for", rates.SearchPerMinute)
	}
	handler := search(Options{Config: config.Default()})
	get := func(account string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/v1/search?q=web", nil)
		w := httptest.NewRecorder()
		handler(w, r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: account}})))
		return w
	}
	for i := range rates.SearchBurst {
		if w := get("one"); w.Code != http.StatusOK {
			t.Fatalf("search %d = %d", i, w.Code)
		}
	}
	var refused *httptest.ResponseRecorder
	for range rates.SearchBurst { // a slow machine refills a few meanwhile
		if refused = get("one"); refused.Code != http.StatusOK {
			break
		}
	}
	if refused.Code != http.StatusTooManyRequests || refused.Header().Get("Retry-After") == "" {
		t.Fatalf("past the burst = %d, Retry-After %q", refused.Code, refused.Header().Get("Retry-After"))
	}
	if w := get("two"); w.Code != http.StatusOK {
		t.Fatalf("another account = %d", w.Code)
	}
}
