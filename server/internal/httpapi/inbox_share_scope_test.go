package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/accessrules"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/previewdomain"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/previewv1"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// testAppScopes is what the Paperboat app's token holds (auth appScopes, cli api.AppScopes).
var testAppScopes = []string{"account:read", "machines:read", "machines:connect", "session:refresh", "previews:read", "tunnels:read", "inbox:share"}

const inboxShareRoute = "POST /v1/machines/{machine_id}/inbox/{file_id}/share"

type sourceLine struct{ file, text string }

// serversRoutePattern matches read("/servers", …) and write("PATCH", "/servers/{serverID}", …) of registerServers.
var serversRoutePattern = regexp.MustCompile(`^\t(?:read|write)\((?:"([A-Z]+)", )?"(/[^"]+)"`)

func routerSource(t *testing.T) []sourceLine {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	edition, _ := filepath.Glob("../../ee/routes/*.go") // none in a checkout without server/ee
	files = append(files, edition...)
	var lines []sourceLine
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range strings.Split(string(data), "\n") {
			if strings.Contains(text, "at.prefix+pattern") {
				continue // registerServers adds the routes of the lines below under each prefix
			}
			if m := serversRoutePattern.FindStringSubmatch(text); m != nil && file == "selfhost_servers.go" {
				for _, prefix := range []string{"/v1/selfhost", "/v1/admin/selfhost"} {
					lines = append(lines, sourceLine{file, `mux.Handle("` + cmp.Or(m[1], "GET") + " " + prefix + m[2] + `"`})
				}
				continue
			}
			lines = append(lines, sourceLine{file, text})
		}
	}
	return lines
}

// registeredRoutes is every "METHOD /path" the router's source registers (the pattern TestOpenAPIMatchesRegisteredRoutes
// holds against docs/openapi.json in both directions).
func registeredRoutes(lines []sourceLine) []string {
	seen := map[string]bool{}
	var routes []string
	for _, line := range lines {
		if m := registeredRoutePattern.FindStringSubmatch(line.text); m != nil && !seen[m[1]+" "+m[2]] {
			seen[m[1]+" "+m[2]] = true
			routes = append(routes, m[1]+" "+m[2])
		}
	}
	return routes
}

// The app's inbox:share changes the answer of the Inbox share route only: the real router gives an app token with it
// and the same token without it the same answer on every other registered route (a scope refusal stays a scope
// refusal; nothing it opens is reached only through inbox:share), and no other handler names the scope.
func TestInboxShareScopeIsAcceptedOnlyOnTheShareRoute(t *testing.T) {
	lines := routerSource(t)
	for _, line := range lines {
		if strings.Contains(line.text, `"inbox:share"`) && line.file != "inbox_share_handler.go" && !strings.Contains(line.text, `"`+inboxShareRoute+`"`) {
			t.Errorf("%s names inbox:share outside the share route: %s", line.file, strings.TrimSpace(line.text))
		}
	}
	router := NewRouter(Options{
		Config: config.Default(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: &auth.Service{}, DeviceAuth: &auth.DeviceService{},
		PreviewLeases: struct{ PreviewLeaseAPI }{}, PreviewTunnelAPI: struct{ PreviewTunnelAPI }{}, LazyPolicies: struct{ LazyPolicyAPI }{},
		IPRules: &accessrules.Store{}, PreviewDomains: struct{ previewdomain.API }{}, Machines: &usermachines.Service{}, Inbox: &fakeInboxAPI{},
	})
	param := regexp.MustCompile(`\{[^}]+\}`)
	// answer is what the router says to an app token holding scopes: status and error code, or that a handler ran
	// (it panics on the test's empty services, which only happens past every scope check).
	answer := func(route string, scopes []string) (out string) {
		defer func() {
			if recover() != nil {
				out = "reached a handler"
			}
		}()
		method, path, _ := strings.Cut(route, " ")
		path = param.ReplaceAllStringFunc(path, func(p string) string {
			if p == "{file_id}" {
				return validInboxFile
			}
			return "x_1"
		})
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		app := principal{User: auth.User{ID: "user_1", Role: auth.Role("user")}, APIToken: &apitokens.Principal{TokenID: "token_1"},
			Client: &auth.ClientPrincipal{SessionID: "app_1", Scopes: scopes}}
		request := httptest.NewRequestWithContext(context.WithValue(ctx, authContextKey{}, app), method, path, strings.NewReader("{}"))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var body struct {
			Error struct{ Code string } `json:"error"`
		}
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		return fmt.Sprintf("%d %s", recorder.Code, body.Error.Code)
	}
	without := slices.DeleteFunc(slices.Clone(testAppScopes), func(v string) bool { return v == "inbox:share" })
	const scopeRefusal = "403 insufficient_scope"
	routes := registeredRoutes(lines)
	if !slices.Contains(routes, inboxShareRoute) {
		t.Fatalf("the share route is not among the %d registered routes", len(routes))
	}
	for _, route := range routes {
		with, base := answer(route, testAppScopes), answer(route, without)
		switch {
		case route == inboxShareRoute:
			if base != scopeRefusal || with == scopeRefusal {
				t.Errorf("share route: without inbox:share %q (want %q), with it %q (want past the scope check)", base, scopeRefusal, with)
			}
		case with != base:
			t.Errorf("%s: inbox:share changed the answer from %q to %q", route, base, with)
		}
	}
	// The preview routes are really registered here, so the comparison above covers them.
	if got := answer("POST /v1/previews", testAppScopes); got != scopeRefusal {
		t.Errorf("POST /v1/previews with the app token = %q, want %q", got, scopeRefusal)
	}
}

// actorRecorder is the preview service's own check (previewv1 Service.authorize) in front of the fake.
type actorRecorder struct {
	*fakePreviewLeaseAPI
	actor   previewtunnelapi.Actor
	creates int
}

func (r *actorRecorder) Create(ctx context.Context, request previewtunnelapi.RequestContext, create previewv1.CreateRequest) (previewv1.CreateResult, error) {
	r.actor, r.creates = request.Actor, r.creates+1
	if err := previewtunnelapi.Authorize(request.Actor, previewtunnelapi.AccessRequest{AccountID: request.Actor.AccountID, Resource: "previews", Action: "write"}); err != nil {
		return previewv1.CreateResult{}, err
	}
	return r.fakePreviewLeaseAPI.Create(ctx, request, create)
}

func shareAs(t *testing.T, client *auth.ClientPrincipal, machines inboxAuthority) (*httptest.ResponseRecorder, *actorRecorder) {
	t.Helper()
	inbox := &fakeInboxAPI{size: 10}
	previews := &actorRecorder{fakePreviewLeaseAPI: &fakePreviewLeaseAPI{create: previewv1.CreateResult{
		Preview: previewv1.Preview{ID: "preview_1", Kind: "preview_lease"}, ETag: `"e"`, Operation: previewtunnelapi.Operation{ID: "operation_1", State: "succeeded"},
	}}}
	request := shareHTTP(t, validInboxFile, shareBody(8), "key-1")
	request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "user_1", Role: auth.Role("user")}, Client: client}))
	recorder := httptest.NewRecorder()
	userMachineInboxShare(machines, inbox, previews, 1<<20).ServeHTTP(recorder, request)
	return recorder, previews
}

// An app token shares an Inbox file it may share with exactly the console's checks; the preview service sees
// previews:write only for this create. Console and CLI principals keep the scopes they had.
func TestInboxShareLetsAnAppCreateOnlyThatFilesPreview(t *testing.T) {
	recorder, previews := shareAs(t, &auth.ClientPrincipal{SessionID: "app_1", Scopes: testAppScopes}, fakeInboxAuthority{})
	if recorder.Code != http.StatusOK || previews.createRequest.Target != (previewv1.Target{Scheme: "file", Address: validInboxFile}) || !slices.Contains(previews.actor.Scopes, "previews:write") {
		t.Fatalf("app share = %d %s, actor %+v", recorder.Code, recorder.Body, previews.actor)
	}
	recorder, previews = shareAs(t, &auth.ClientPrincipal{SessionID: "app_1", Scopes: testAppScopes}, fakeInboxAuthority{err: usermachines.ErrNotFound})
	if recorder.Code != http.StatusNotFound || !strings.Contains(recorder.Body.String(), "user_machine_not_found") || previews.creates != 0 {
		t.Fatalf("app share on a machine the user may not share from = %d %s, %d creates", recorder.Code, recorder.Body, previews.creates)
	}
	cli := []string{"account:read", "machines:read", "previews:read", "previews:write"}
	recorder, previews = shareAs(t, &auth.ClientPrincipal{SessionID: "cli_1", Scopes: slices.Clone(cli)}, fakeInboxAuthority{})
	if recorder.Code != http.StatusOK || !slices.Equal(previews.actor.Scopes, cli) {
		t.Fatalf("CLI share = %d, actor scopes %v, want %v", recorder.Code, previews.actor.Scopes, cli)
	}
	recorder, previews = shareAs(t, nil, fakeInboxAuthority{})
	if recorder.Code != http.StatusOK || len(previews.actor.Scopes) != 0 {
		t.Fatalf("console share = %d, actor scopes %v, want none", recorder.Code, previews.actor.Scopes)
	}
	recorder, previews = shareAs(t, &auth.ClientPrincipal{SessionID: "app_1", Scopes: []string{"previews:read"}}, fakeInboxAuthority{})
	if recorder.Code != http.StatusForbidden || previews.creates != 1 {
		t.Fatalf("a client with neither scope reached the create = %d %s", recorder.Code, recorder.Body)
	}
}

// The share route's gate admits previews:write or inbox:share and nothing else.
func TestRequireAnyScopeAdmitsOnlyTheListedScopes(t *testing.T) {
	gate := requireAnyScope([]string{"previews:write", "inbox:share"}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	for scopes, want := range map[string]int{
		"inbox:share":                 http.StatusNoContent,
		"previews:write":              http.StatusNoContent,
		"previews:read tunnels:write": http.StatusForbidden,
		"":                            http.StatusForbidden,
	} {
		request := httptest.NewRequest(http.MethodPost, "/", nil)
		request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "user_1"}, Client: &auth.ClientPrincipal{Scopes: strings.Fields(scopes)}}))
		recorder := httptest.NewRecorder()
		gate.ServeHTTP(recorder, request)
		if recorder.Code != want {
			t.Errorf("scopes %q = %d, want %d", scopes, recorder.Code, want)
		}
	}
}
