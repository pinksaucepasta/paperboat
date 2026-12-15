package httpapi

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
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/accessrules"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/inboxdispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/previewdomain"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/previewv1"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// testAppScopes is what the Paperboat app's token holds (auth appScopes, cli api.AppScopes).
var testAppScopes = []string{"account:read", "machines:read", "machines:connect", "session:refresh", "previews:read", "tunnels:read", "inbox:share"}

const inboxShareRoute = "POST /v1/machines/{machine_id}/inbox/{file_id}/share"

type sourceLine struct{ file, text string }

func routerSource(t *testing.T) []sourceLine {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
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
			lines = append(lines, sourceLine{file, text})
		}
	}
	return lines
}

// previewsWriteRoutes reads the router's source for every route that requires previews:write: the scope written on
// the registration line, or a wrapper (closure or function) that requires it, directly or through another wrapper,
// or such a wrapper handed to a register function as a parameter.
func previewsWriteRoutes(t *testing.T, lines []sourceLine) []string {
	t.Helper()
	decl := regexp.MustCompile(`^\s*(?:(\w+) := func\(next http\.Handler\) http\.Handler \{|func (\w+)\()`)
	calls := func(text string, names map[string]bool) bool {
		if strings.Contains(text, `requireScope("previews:write"`) {
			return true
		}
		for name := range names {
			if strings.Contains(text, name+"(") {
				return true
			}
		}
		return false
	}
	wrappers := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for i, line := range lines {
			m := decl.FindStringSubmatch(line.text)
			if m == nil || wrappers[m[1]+m[2]] || m[2] == "NewRouter" {
				continue
			}
			end := line.text[:len(line.text)-len(strings.TrimLeft(line.text, " \t"))] + "}" // the closing brace at the declaration's indent
			for _, next := range lines[i+1:] {
				if next.text == end || next.file != line.file {
					break
				}
				if calls(next.text, wrappers) {
					wrappers[m[1]+m[2]], changed = true, true
					break
				}
			}
		}
	}
	// A wrapper passed to registerX(mux, ..., previewWrite) is that function's parameter at the same position.
	params := map[string]map[string]bool{} // function -> its parameters that are previews:write wrappers
	call := regexp.MustCompile(`(register\w+)\(mux, ([^)]*)\)`)
	for _, line := range lines {
		for _, m := range call.FindAllStringSubmatch(line.text, -1) {
			for position, argument := range strings.Split(m[2], ", ") {
				if !wrappers[strings.TrimSpace(argument)] {
					continue
				}
				for _, d := range lines {
					if !strings.HasPrefix(d.text, "func "+m[1]+"(mux ") {
						continue
					}
					list := strings.TrimSuffix(strings.SplitN(strings.TrimPrefix(d.text, "func "+m[1]+"("), ") {", 2)[0], ")")
					names := strings.Split(list, ", ")
					if position+1 < len(names) {
						if params[m[1]] == nil {
							params[m[1]] = map[string]bool{}
						}
						params[m[1]][strings.Fields(names[position+1])[0]] = true
					}
				}
			}
		}
	}
	var routes []string
	inside := ""
	for _, line := range lines {
		if strings.HasPrefix(line.text, "func ") {
			inside = strings.SplitN(strings.TrimPrefix(line.text, "func "), "(", 2)[0]
		}
		m := registeredRoutePattern.FindStringSubmatch(line.text)
		if m == nil {
			continue
		}
		if strings.Contains(line.text, `"previews:write"`) || calls(line.text, wrappers) || calls(line.text, params[inside]) {
			routes = append(routes, m[1]+" "+m[2])
		}
	}
	return routes
}

// The app's inbox:share is honoured on the Inbox share route only: every other previews:write route of the real router
// refuses an app token with 403 insufficient_scope, and no other handler names the scope.
func TestInboxShareScopeIsAcceptedOnlyOnTheShareRoute(t *testing.T) {
	lines := routerSource(t)
	routes := previewsWriteRoutes(t, lines)
	if !slices.Contains(routes, inboxShareRoute) || len(routes) < 10 {
		t.Fatalf("previews:write routes read from the router = %v; the source scan no longer finds them", routes)
	}
	for _, line := range lines {
		if strings.Contains(line.text, `"inbox:share"`) && line.file != "inbox_share_handler.go" && !strings.Contains(line.text, `"POST /v1/machines/{machine_id}/inbox/{file_id}/share"`) {
			t.Errorf("%s names inbox:share outside the share route: %s", line.file, strings.TrimSpace(line.text))
		}
	}
	router := NewRouter(Options{
		Config: config.Default(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: &auth.Service{}, DeviceAuth: &auth.DeviceService{},
		PreviewLeases: struct{ PreviewLeaseAPI }{}, PreviewTunnelAPI: struct{ PreviewTunnelAPI }{}, LazyPolicies: struct{ LazyPolicyAPI }{},
		IPRules: &accessrules.Store{}, PreviewDomains: struct{ previewdomain.API }{},
	})
	app := principal{User: auth.User{ID: "user_1", Role: auth.Role("user")}, APIToken: &apitokens.Principal{TokenID: "token_1"},
		Client: &auth.ClientPrincipal{SessionID: "app_1", Scopes: testAppScopes}}
	param := regexp.MustCompile(`\{(\w+)\}`)
	for _, route := range routes {
		if route == inboxShareRoute {
			continue
		}
		method, path, _ := strings.Cut(route, " ")
		path = param.ReplaceAllStringFunc(path, func(p string) string {
			if p == "{file_id}" {
				return validInboxFile
			}
			return strings.Trim(p, "{}") + "_1"
		})
		request := httptest.NewRequest(method, path, strings.NewReader("{}"))
		request.Header.Set("Content-Type", "application/json")
		request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, app))
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var answer struct {
			Error struct{ Code string } `json:"error"`
		}
		_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
		if recorder.Code != http.StatusForbidden || answer.Error.Code != "insufficient_scope" {
			t.Errorf("%s with the app token = %d %s, want 403 insufficient_scope", route, recorder.Code, recorder.Body)
		}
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
	inbox := &fakeInboxAPI{listing: inboxdispatch.Listing{Total: 1, Items: []inboxdispatch.Item{{ID: validInboxFile, Name: "report.pdf", Size: 10}}}}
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
