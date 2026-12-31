package httpapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
)

func TestProviderSignOutAnswersAndLimits(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/auth/providers/{provider_id}/sign-out", ProviderSignOut(func(_ *http.Request, token string) error {
		switch token {
		case "right":
			return nil
		case "database":
			return errors.New("no database")
		case "provider":
			return oidclogin.ErrUnreachable
		}
		return oidclogin.ErrLogoutToken
	}))
	handler := signInLimit(ratelimit.New(1, 2, 1000), mux)
	send := func(token string) int {
		r := httptest.NewRequest(http.MethodPost, "/v1/auth/providers/a/sign-out", strings.NewReader(url.Values{"logout_token": {token}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	for range 5 { // a provider that signs many people out is not limited
		if code := send("right"); code != http.StatusOK {
			t.Fatalf("a right token: %d", code)
		}
	}
	for _, trouble := range []string{"database", "provider", "provider", "provider"} { // counts for nothing
		if code := send(trouble); code != http.StatusServiceUnavailable {
			t.Fatalf("%s: %d", trouble, code)
		}
	}
	for i, want := range []int{400, 400, 429} {
		if code := send(strings.Repeat("x", 20<<10*(i%2))); code != want {
			t.Fatalf("bad token %d: %d, want %d", i, code, want)
		}
	}
}
