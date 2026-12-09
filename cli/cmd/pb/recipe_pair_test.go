package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// pb pair pbr_… sends exactly the token to paperboatd's recipe-bind and starts no session itself.
func TestRecipePairBindsThroughTheService(t *testing.T) {
	token, _ := recipe.NewToken("")
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	var got adminapi.Request
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		got = request
		return adminapi.Response{OK: true}, nil
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL.Path)
	}))
	defer srv.Close()
	path, _ := browserLoginFixture(t, srv.URL)
	t.Setenv("PB_RECIPE", "")
	if _, err := runBrowserLogin(t, context.Background(), path, "pair", token.String()); err != nil {
		t.Fatal(err)
	}
	var args adminapi.RecipeBindArgs
	if got.Op != adminapi.OpRecipeBind || json.Unmarshal(got.Args, &args) != nil || args.Token != token.String() {
		t.Fatalf("sent %+v", got)
	}
}

func TestRecipePairRefusesBadInputAtOnce(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL.Path)
	}))
	defer srv.Close()
	path, _ := browserLoginFixture(t, srv.URL)
	t.Setenv("PB_RECIPE", "")
	out, err := runBrowserLogin(t, context.Background(), path, "pair", "pbr_short")
	if err == nil || !strings.Contains(err.Error()+out, "not a recipe token") {
		t.Fatalf("malformed: %v %s", err, out)
	}
	token, _ := recipe.NewToken("")
	if _, err := runBrowserLogin(t, context.Background(), path, "pair", token.String(), "--enrollment-token", "x"); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("both tokens: %v", err)
	}
	t.Setenv("PB_RECIPE", "garbage")
	if _, err := runBrowserLogin(t, context.Background(), path, "pair"); err == nil || !strings.Contains(err.Error(), "not a recipe token") {
		t.Fatalf("PB_RECIPE malformed: %v", err)
	}
}

func TestHostMachineNameSanitizesLikeBootstrap(t *testing.T) {
	for host, want := range map[string]string{"Manageds-Virtual-Machine.local": "manageds-virtual-machine-local", "rcp-l": "rcp-l", " macmini.lan ": "macmini-lan", "Zoë's_Build.local": "zoes-build-local"} {
		if got := hostMachineName(host); got != want {
			t.Fatalf("%q -> %q, want %q", host, got, want)
		}
	}
}

// A rotated token is refused with 401 recipe_replaced: pb pair says the token was replaced and which
// recipe to rotate, not that a session must log in again (F26-07 device check, Windows test machine).
func TestRecipePairNamesAReplacedToken(t *testing.T) {
	token, _ := recipe.NewToken("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"ok":false,"error":{"code":"recipe_replaced","message":"x","details":{"recipe":"ci","at":"2026-11-16T10:00:00Z"}}}`))
	}))
	defer srv.Close()
	_, err := api.StartRecipeSession(context.Background(), srv.URL, token, "l", "cli", "linux", srv.Client())
	got := commandFailureMessage(err, classifyCommandFailure(err))
	if !strings.Contains(got, "token was replaced") || !strings.Contains(got, "pb recipe rotate ci") {
		t.Fatalf("message = %q", got)
	}
}
