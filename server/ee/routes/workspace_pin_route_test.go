package routes

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/ee/auditstream"
	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/ee/teamidentity"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// An API token acts only in its own workspace here too: every route of this package whose path names a workspace
// refuses a token of another one before its handler runs (the core's routes: httpapi's test of the same name).
func TestEveryWorkspaceInAPathIsHeldToThePin(t *testing.T) {
	router := httpapi.NewRouter(httpapi.Options{
		Config: config.Default(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: &auth.Service{}, DeviceAuth: &auth.DeviceService{},
		Workspaces: workspace.New(nil, ""),
		Extend: func(mux *http.ServeMux, opts httpapi.Options) {
			Register(mux, opts, Services{Billing: &billing.WorkspaceService{}, TeamIdentity: &teamidentity.Service{}, AuditStreams: &auditstream.Service{}})
		},
	})
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	route := regexp.MustCompile(`mux\.Handle(?:Func)?\("([A-Z]+) (/v1/(?:teams/|billing/)[^"]+)"`)
	checked := 0
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range route.FindAllStringSubmatch(string(source), -1) {
			pin, method, path := workspace.Scope{ID: "own-team", TeamID: "own-team"}, m[1], m[2]
			path = strings.NewReplacer("{team_id}", "other-team", "{kind}", "https").Replace(path)
			if code := pinnedAnswer(t, router, method, path, pin); code != "workspace_unavailable" && code != "browser_session_required" {
				t.Errorf("%s %s with a token of another workspace = %q, want workspace_unavailable", method, m[2], code)
			}
			checked++
		}
	}
	if checked < 20 {
		t.Fatalf("%d routes were checked; they are registered in a way this test no longer reads", checked)
	}
}

func pinnedAnswer(t *testing.T, router http.Handler, method, path string, pin workspace.Scope) (code string) {
	t.Helper()
	defer func() {
		if recover() != nil { // the test's empty services: past every check
			code = "reached the handler"
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	ctx = httpapi.WithUser(ctx, auth.User{ID: "user_1"}, &apitokens.Principal{TokenID: "token_1", Workspace: pin})
	ctx = workspace.WithPin(workspace.WithContext(ctx, pin), pin)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, method, path, strings.NewReader("{}")))
	var body httpapi.ErrorResponse
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	return body.Error.Code
}
