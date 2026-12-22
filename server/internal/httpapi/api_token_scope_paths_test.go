package httpapi

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

var (
	// Every path with a parameter that the router's source names for GET, or for a method it adds elsewhere.
	readPathPattern = regexp.MustCompile(`"(?:GET )? ?(/v1/[^" ]*\{[^" ]*)"`)
	// A path the source takes from a constant.
	readConstantPattern = regexp.MustCompile(`"GET "\s*\+\s*([\w.]+)`)
	pathParameter       = regexp.MustCompile(`\{([^}.]+)(?:\.\.\.)?\}`)
)

// unknownScopedIDs are the parameters of a GET path that a scoped API token may read and that neither a scope decides nor
// the harmless list names.
func unknownScopedIDs(path string) (unknown []string) {
	if !scopedTokenRead(pathParameter.ReplaceAllString(path, "x_1")) || strings.HasPrefix(path, "/v1/environment") { // env: all or nothing
		return nil
	}
	for _, m := range pathParameter.FindAllStringSubmatch(path, -1) {
		if scopedPathKind[m[1]] == "" && !slices.Contains(scopedPathHarmless, m[1]) {
			unknown = append(unknown, m[1])
		}
	}
	return unknown
}

// A route added later cannot show a scoped token something outside its scope because its path names the id differently:
// every id in the path of a read such a token may make is one that hideOutOfScope decides, or is listed as harmless.
func TestScopedReadsNameOnlyKnownIDs(t *testing.T) {
	constants := map[string]string{"recording.PolicyPath": recording.PolicyPath, "wire.MachinePath": storedfiles.MachinePath, "viewerPolicyPath": "/v1/browser-access/policies/{resource_kind}/{resource_id}/{route_id}"}
	open := 0
	check := func(file, path string) {
		if scopedTokenRead(pathParameter.ReplaceAllString(path, "x_1")) {
			open++
		}
		for _, name := range unknownScopedIDs(path) {
			t.Errorf("%s: a scoped API token may read %s, and nothing checks {%s}: add it to scopedPathKind (or to scopedPathHarmless when it names nothing by itself)", file, path, name)
		}
	}
	for _, line := range routerSource(t) {
		if m := readPathPattern.FindStringSubmatch(line.text); m != nil {
			check(line.file, m[1])
		}
		if m := readConstantPattern.FindStringSubmatch(line.text); m != nil && strings.Contains(line.text, "mux.") {
			path, known := constants[m[1]]
			if !known {
				t.Errorf("%s registers GET %s: name the constant here so its path is checked", line.file, m[1])
			}
			check(line.file, path)
		}
	}
	if open < 30 {
		t.Fatalf("%d open reads found; the router registers its routes in a way this test no longer reads", open)
	}
	if got := unknownScopedIDs("/v1/machines/{id}/notes/{note}"); !slices.Equal(got, []string{"id", "note"}) {
		t.Fatalf("a route with new parameter names reports %v", got)
	}
}
