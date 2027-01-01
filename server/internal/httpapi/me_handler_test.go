package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
)

func TestMeSaysWhetherTheyMayMakeATeam(t *testing.T) {
	answer := func(may func(context.Context, string) (bool, error)) string {
		r := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
		r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: "user_1"}}))
		w := httptest.NewRecorder()
		me(nil, may)(w, r)
		return w.Body.String()
	}
	if body := answer(func(context.Context, string) (bool, error) { return false, nil }); !strings.Contains(body, `"may_create_team":false`) {
		t.Fatal(body)
	}
	if body := answer(nil); strings.Contains(body, "may_create_team") {
		t.Fatal("a server without its own accounts: " + body)
	}
}
