package httpapi

import (
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

var (
	// Every path with a parameter that the router's source names, with its method, or for a method it adds elsewhere.
	routePathPattern = regexp.MustCompile(`"(?:([A-Z]+) )? ?(/v1/[^" ]*\{[^" ]*)"`)
	// A path the source takes from a constant.
	readConstantPattern = regexp.MustCompile(`"GET "\s*\+\s*([\w.]+)`)
	pathParameter       = regexp.MustCompile(`\{([^}.]+)(?:\.\.\.)?\}`)
)

func openToScopedToken(method, path string) bool {
	return scopedTokenRoute(httptest.NewRequest(method, pathParameter.ReplaceAllString(path, "x_1"), nil))
}

// unknownScopedIDs are the parameters of a path that a scoped API token may call and that neither a scope decides nor
// the harmless list names.
func unknownScopedIDs(method, path string) (unknown []string) {
	if method+" "+path == "DELETE /v1/workspaces/{ws}/api-tokens/{id}" { // revoking a token only narrows
		return nil
	}
	if !openToScopedToken(method, path) || strings.HasPrefix(path, "/v1/environment") { // env: all or nothing
		return nil
	}
	for _, m := range pathParameter.FindAllStringSubmatch(path, -1) {
		if pathKind[m[1]] == "" && !slices.Contains(scopedPathHarmless, m[1]) {
			unknown = append(unknown, m[1])
		}
	}
	return unknown
}

// A route added later cannot show a scoped token something outside its scope because its path names the id differently:
// every id in the path of a call such a token may make is one that holdToCredential decides, or is listed as harmless.
func TestScopedRoutesNameOnlyKnownIDs(t *testing.T) {
	constants := map[string]string{"MachineListEventsPath": MachineListEventsPath, "recording.PolicyPath": recording.PolicyPath, "wire.MachinePath": storedfiles.MachinePath, "viewerPolicyPath": "/v1/browser-access/policies/{resource_kind}/{resource_id}/{route_id}"}
	open := 0
	check := func(file, method, path string) {
		if openToScopedToken(method, path) {
			open++
		}
		for _, name := range unknownScopedIDs(method, path) {
			t.Errorf("%s: a scoped API token may %s %s, and nothing checks {%s}: add it to pathKind (or to scopedPathHarmless when it names nothing by itself)", file, method, path, name)
		}
	}
	for _, line := range routerSource(t) {
		if m := routePathPattern.FindStringSubmatch(line.text); m != nil {
			methods := []string{m[1]}
			if m[1] == "" {
				methods = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
			}
			for _, method := range methods {
				check(line.file, method, m[2])
			}
		}
		if m := readConstantPattern.FindStringSubmatch(line.text); m != nil && strings.Contains(line.text, "mux.") {
			path, known := constants[m[1]]
			if !known {
				t.Errorf("%s registers GET %s: name the constant here so its path is checked", line.file, m[1])
			}
			check(line.file, "GET", path)
		}
	}
	if open < 30 {
		t.Fatalf("%d open routes found; the router registers its routes in a way this test no longer reads", open)
	}
	if got := unknownScopedIDs("GET", "/v1/machines/{id}/notes/{note}"); !slices.Equal(got, []string{"id", "note"}) {
		t.Fatalf("a route with new parameter names reports %v", got)
	}
}
