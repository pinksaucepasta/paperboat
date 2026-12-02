package main

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/schemagen/schematest"
)

// The three file schemas a user points an editor at read as one author's: the same top-level keys,
// the same house style, and an $id naming the release that printed them (not main).
func TestFileSchemasShareOneHouseStyle(t *testing.T) {
	was := buildinfo.Version
	buildinfo.Version = "2026.12.2.1"
	t.Cleanup(func() { buildinfo.Version = was })
	idPattern := regexp.MustCompile(`^urn:paperboat:schema:(policy|recipe|config-sync):\d{4}\.\d{1,2}\.\d{1,2}\.\d+$`)
	var firstKeys []string
	for _, name := range []string{"policy", "recipe", "config-sync"} {
		args := []string{name, "schema"}
		if name == "config-sync" {
			args = []string{"config", "sync", "schema"}
		}
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), args, &stdout, &stderr); code != 0 {
			t.Fatalf("pb %v: code %d: %s", args, code, stderr.String())
		}
		var schema map[string]any
		if err := json.Unmarshal(stdout.Bytes(), &schema); err != nil {
			t.Fatal(err)
		}
		if id, _ := schema["$id"].(string); !idPattern.MatchString(id) || id[len(id)-len(buildinfo.Version):] != buildinfo.Version {
			t.Errorf("%s: $id %q does not name the release %s", name, id, buildinfo.Version)
		}
		schematest.House(t, stdout.Bytes())
		var keys []string
		for k := range schema {
			if k != "properties" && k != "$defs" && k != "required" {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		if firstKeys == nil {
			firstKeys = keys
		} else if !slices.Equal(keys, firstKeys) {
			t.Errorf("%s has top-level keys %v, the policy schema has %v", name, keys, firstKeys)
		}
	}
}
