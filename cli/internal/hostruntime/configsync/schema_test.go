package configsync

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/configsync"
	"github.com/pinksaucepasta/paperboat/shared/schemagen"
	"github.com/pinksaucepasta/paperboat/shared/schemagen/schematest"
	"github.com/tailscale/hujson"
)

// shared/configsync/schema.json is generated from the Go types (go test . -run TestSchemaIsGenerated -update).
func TestSchemaIsGenerated(t *testing.T) {
	schematest.Generated(t, "../../../../shared/configsync/schema.json", SourceConfig{}, SchemaOptions())
}

func TestSchemaIsDocumented(t *testing.T) {
	schematest.Documented(t, configsync.Schema)
	schematest.House(t, configsync.Schema)
}

// The schema refuses what the reader refuses and accepts what it accepts. What a schema cannot say
// (a pattern that is not a valid glob, paths that contain one another, reserved Windows names) is
// checked by ParseSourceConfig only.
func TestSchemaAgreesWithTheReader(t *testing.T) {
	valid := []string{
		`{}`,
		"// only a comment\n{}",
		`{"mode": "bidirectional", "automatic_updates": false,
		  "pull": {"repository": "dotfiles", "branch": "main"}, "push": {"repository": "dotfiles", "url": "https://git.example.test/d.git"},
		  "paths": {"shell/zshrc": {"local_path": "~/.zshrc", "kind": "file"}, "editor": {"local_path": "~/e", "kind": "directory", "include": ["*.json"], "exclude": []}},
		  "os": {"windows": {"paths": {"editor": {"local_path": "%APPDATA%/editor"}}}},
		  "machine": {"laptop-1": {"mode": "pull_only"}},}`,
	}
	invalid := []string{
		`{"unexpected": true}`, `{"Paths": {}}`, `{"version": 1}`, `{"enabled": true}`, `{"mode": "sideways"}`, `{"mode": 3}`,
		`{"automatic_updates": "true"}`, `{"paths": 3}`, `{"os": 3}`, `{"pull": 3}`, `{"pull": {}}`, `{"pull": {"repository_id": "r"}}`, `{"pull": {"repository": 3}}`, `{"pull": {"repository": "r", "x": 1}}`,
		`{"paths": {"a": {"include": 1}}}`, `{"paths": {"a": {"exclude": [1]}}}`, `{"paths": {"a": {"kind": "link"}}}`, `{"paths": {"a": {"local_path": ""}}}`,
		`{"paths": {"a": {"unknown": 1}}}`, `{"os": {"plan9": {}}}`, `{"os": {"linux": {"os": {}}}}`, `{"os": {"linux": {"machine": {}}}}`,
		`{"machine": {"LAPTOP": {}}}`, `{"machine": {"-laptop": {}}}`, `{"machine": {"laptop-": {}}}`, `{"machine": {"a b": {}}}`, `{"machine": {"laptop": {"os": {}}}}`, `{"machine": {"laptop": {"mode": 3}}}`,
	}
	for _, doc := range valid {
		if problems := checkAgainstSchema(t, doc); problems != nil {
			t.Errorf("schema refuses a valid file: %v\n%s", problems, doc)
		}
		if _, err := ParseSourceConfig([]byte(doc), DefaultSourceConfigLimits()); err != nil {
			t.Errorf("the reader refuses the example: %v\n%s", err, doc)
		}
	}
	for _, doc := range invalid {
		if problems := checkAgainstSchema(t, doc); problems == nil {
			t.Errorf("schema accepts %s, which the reader refuses", doc)
		}
		if _, err := ParseSourceConfig([]byte(doc), DefaultSourceConfigLimits()); !errors.Is(err, ErrSourceConfigInvalid) {
			t.Errorf("%s: the reader says %v, want ErrSourceConfigInvalid", doc, err)
		}
	}
}

func checkAgainstSchema(t *testing.T, doc string) []string {
	t.Helper()
	standard, err := hujson.Standardize([]byte(doc))
	if err != nil {
		standard = []byte("{}") // only comments: an empty file
	}
	return schematest.Validate(t, configsync.Schema, standard)
}

// SchemaOptions describes the config sync file (.paperboat/config-sync.jsonc in a repository, and the
// per-machine config-sync.jsonc) for schemagen; shared/configsync/schema.json is generated from them
// (go test ./internal/hostruntime/configsync -run TestSchemaIsGenerated -update).
// The server serves and pb prints that file, so it lives in shared; this test keeps it equal to SourceConfig, the
// type pb reads the file into.
func SchemaOptions() schemagen.Options {
	return schemagen.Options{
		Title:       "Paperboat config sync file",
		Description: "Which files and directories config sync keeps in a Git repository, where they live on each machine and which way they move, in the shared .paperboat/config-sync.jsonc or a machine's own config-sync.jsonc (which wins), with // comments and trailing commas allowed (HuJSON) and an empty file valid.",
		Examples: []json.RawMessage{
			json.RawMessage(`{"mode": "pull_only", "paths": {"shell/zshrc": {"local_path": "~/.zshrc", "kind": "file"}, "editor": {"local_path": "~/.config/editor", "kind": "directory", "exclude": ["**/*.tmp"]}}}`),
		},
		Defs: map[string]any{
			"mode":       map[string]any{"type": "string", "enum": []string{"pull_only", "push_only", "bidirectional"}, "description": "How files move: pull_only when this machine only receives changes, push_only when it only publishes them, bidirectional for both.", "examples": []string{"pull_only"}},
			"onConflict": map[string]any{"type": "string", "enum": []string{"ask", "repository_wins"}, "description": "What happens when a file differs on the machine and in the repository: ask changes neither side until a person chooses, repository_wins writes the repository's version and keeps the machine's as a copy, while later changes still wait for approval unless automatic_updates is true.", "examples": []string{"repository_wins"}},
			"kind":       map[string]any{"type": "string", "enum": []string{"file", "directory"}, "description": "Whether a path is a single file or a directory tree.", "examples": []string{"file", "directory"}},
		},
		Extra: map[reflect.Type]map[string]any{
			reflect.TypeOf(RepositoryTarget{}): {"description": "A registered config sync repository."},
			reflect.TypeOf(RuleConfig{}):       {"description": "How one path syncs, each key left out being inherited from the os section or the shared file."},
		},
		Post: func(schema map[string]any) {
			// os and machine sections hold the same keys as the file, minus os and machine.
			defs := schema["$defs"].(map[string]any)
			section := map[string]any{}
			for k, v := range defs["sourceConfig"].(map[string]any) {
				section[k] = v
			}
			properties := map[string]any{}
			for k, v := range section["properties"].(map[string]any) {
				if k != "os" && k != "machine" {
					properties[k] = v
				}
			}
			section["properties"] = properties
			section["description"] = "One os or machine section: the keys of the file except os and machine."
			section["examples"] = []any{map[string]any{"mode": "pull_only"}}
			defs["section"] = section
			for _, key := range []string{"os", "machine"} {
				for _, root := range []map[string]any{schema, defs["sourceConfig"].(map[string]any)} {
					root["properties"].(map[string]any)[key].(map[string]any)["additionalProperties"] = map[string]any{"$ref": "#/$defs/section"}
				}
			}
		},
	}
}
