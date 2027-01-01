package httpapi

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pb, pbh, the edge and the relay name server routes as strings in their own modules, each tested against a stand-in
// server. Every such path must be one the server names: in the OpenAPI document or in its own source.
func TestEveryGoClientPathIsNamedByTheServer(t *testing.T) {
	raw, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct{ Paths map[string]any }
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	var routes [][]string
	for path := range document.Paths {
		routes = append(routes, strings.Split(path, "/"))
	}
	for _, written := range writtenPaths(t, "../..") {
		routes = append(routes, strings.Split(strings.TrimSuffix(written.path, "/"), "/"))
	}
	// Named by a client, not spelled out in the server.
	elsewhere := map[string]string{
		"/v1/usage/native-flows":           "registered from shared/nativeflow.Path",
		"/v1/machine-peer-network/carrier": "in the client's list of machine-signed paths; nothing requests it",
		"/v1/environment-variables":        "in the client's list of workspace-scoped prefixes; nothing requests it",
	}
	values := regexp.MustCompile(`%[-0-9.]*[sdqv]`)
	seen := 0
	for _, root := range []string{"../../../cli/internal/api", "../../../shared/client", "../../../helper", "../../../edge/internal/control", "../../../shared/nodelifecycle"} {
		for _, written := range writtenPaths(t, root) {
			path, _, _ := strings.Cut(written.path, "?")
			path = strings.TrimSuffix(values.ReplaceAllString(path, "{}"), "/")
			seen++
			if path != "/v1" && elsewhere[path] == "" && !routeNamed(routes, path) {
				t.Errorf("%s: the server has no route %s", written.at, written.path)
			}
		}
	}
	if seen < 150 {
		t.Fatalf("read %d client paths; the scan lost most of them", seen)
	}
}

// routeNamed says whether path is a route or the start of one; "{}" stands for a value the client puts in.
func routeNamed(routes [][]string, path string) bool {
	parts := strings.Split(path, "/")
next:
	for _, route := range routes {
		if len(route) < len(parts) {
			continue
		}
		for i, part := range parts {
			pattern := "^" + strings.ReplaceAll(regexp.QuoteMeta(part), `\{\}`, ".*") + "$"
			if !strings.HasPrefix(route[i], "{") && !regexp.MustCompile(pattern).MatchString(route[i]) {
				continue next
			}
		}
		return true
	}
	return false
}

type writtenPath struct{ at, path string }

var pathLiteral = regexp.MustCompile(`"(?:(?:GET|POST|PUT|PATCH|DELETE) )?(/v1/[^"\s]*)"`)

// writtenPaths is every /v1/ literal in the Go sources under root, comments and tests aside.
func writtenPaths(t *testing.T, root string) []writtenPath {
	var out []writtenPath
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "testdata" {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(source), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			for _, found := range pathLiteral.FindAllStringSubmatch(line, -1) {
				out = append(out, writtenPath{path, found[1]})
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
