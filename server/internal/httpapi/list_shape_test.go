package httpapi

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every list is asked for and answered through shared/paging. This reads the source: nothing else parses a page's
// parameters. A new list that does fails here.
func TestOnlySharedPagingReadsAListsPage(t *testing.T) {
	reads := regexp.MustCompile(`Get\("(limit|offset|after|before|before_id|page|page_size|per_page)"\)`)
	// The search answers a few hits of each kind, not a list with pages.
	allowed := []string{"internal/httpapi/search_handlers.go"}
	root := "../.."
	for _, dir := range []string{"internal", "ee"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			name := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
			if found := reads.FindString(string(source)); found != "" && !slices.Contains(allowed, name) {
				t.Errorf("%s reads %s itself: use shared/paging", name, found)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Every documented endpoint that takes a limit, offset or cursor answers the shared shape.
func TestEveryPagedEndpointAnswersTheSharedShape(t *testing.T) {
	raw, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	// resolve follows $ref, and merges the properties of allOf.
	var resolve func(any) map[string]any
	resolve = func(node any) map[string]any {
		object, _ := node.(map[string]any)
		if ref, ok := object["$ref"].(string); ok {
			target := any(document)
			for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
				target = target.(map[string]any)[part]
			}
			return resolve(target)
		}
		parts, ok := object["allOf"].([]any)
		if !ok {
			return object
		}
		properties := map[string]any{}
		for _, part := range append(parts, map[string]any{"properties": object["properties"]}) {
			found, _ := resolve(part)["properties"].(map[string]any)
			for name, property := range found {
				properties[name] = property
			}
		}
		return map[string]any{"properties": properties}
	}
	property := func(schema map[string]any, name string) map[string]any {
		properties, _ := schema["properties"].(map[string]any)
		return resolve(properties[name])
	}
	paged := 0
	for path, item := range document["paths"].(map[string]any) {
		get, ok := item.(map[string]any)["get"].(map[string]any)
		if !ok || path == "/v1/search" || strings.HasSuffix(path, "/export") {
			continue
		}
		shared, _ := item.(map[string]any)["parameters"].([]any)
		own, _ := get["parameters"].([]any)
		asksForAPage := slices.ContainsFunc(append(shared, own...), func(parameter any) bool {
			name, _ := resolve(parameter)["name"].(string)
			return name == "limit" || name == "offset" || name == "cursor" || name == "after"
		})
		if !asksForAPage {
			continue
		}
		paged++
		answer := resolve(get["responses"].(map[string]any)["200"])
		content, _ := answer["content"].(map[string]any)["application/json"].(map[string]any)
		data := property(resolve(content["schema"]), "data")
		if property(data, "items")["type"] != "array" {
			t.Errorf("GET %s takes a page but does not answer data.items", path)
		}
		properties, _ := data["properties"].(map[string]any)
		for _, other := range []string{"next_after", "next", "next_before", "next_before_id"} {
			if _, ok := properties[other]; ok {
				t.Errorf("GET %s answers %s: a list continues with next_cursor or pagination", path, other)
			}
		}
	}
	if paged < 30 {
		t.Fatalf("only %d paged endpoints found: the test no longer reads the document", paged)
	}
}
