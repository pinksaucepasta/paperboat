package daemoncmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
)

func covR2ApiWriteRecipeEnvRecord(t *testing.T, env systemenv.Env, data []byte) {
	t.Helper()
	path := env.RecordPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCovR2ApiRecipeEnvReady(t *testing.T) {
	cases := []struct {
		name   string
		recipe string
		key    bool
		record string // "", "valid", "bad-schema", or "malformed"
		want   bool
	}{
		{name: "no key, no recipe, no record", recipe: "", key: false, record: "", want: true},
		{name: "no key, blank recipe, no record", recipe: "   ", key: false, record: "", want: true},
		{name: "no key, blank recipe, bad record ignored", recipe: "   ", key: false, record: "bad-schema", want: true},
		{name: "no key, recipe, no record", recipe: "example-recipe", key: false, record: "", want: false},
		{name: "no key, recipe, valid record", recipe: "example-recipe", key: false, record: "valid", want: true},
		{name: "no key, recipe, bad-schema record", recipe: "example-recipe", key: false, record: "bad-schema", want: false},
		{name: "key, no recipe, no record", recipe: "", key: true, record: "", want: false},
		{name: "key, no recipe, valid record", recipe: "", key: true, record: "valid", want: true},
		{name: "key, recipe, malformed record", recipe: "example-recipe", key: true, record: "malformed", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PB_RECIPE", tc.recipe)
			env := systemenv.Env{
				GOOS:   "linux",
				Root:   t.TempDir(),
				Getenv: func(string) string { return "" },
				Exists: func(path string) bool { _, err := os.Stat(path); return err == nil },
			}
			configPath := filepath.Join(t.TempDir(), "config.json")
			if tc.key {
				if err := os.WriteFile(recipekey.Path(configPath), []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.record {
			case "valid":
				data, err := json.Marshal(systemenv.Record{Schema: systemenv.RecordSchema, Files: []string{}, Values: map[string]string{"COV_R2_API_EXAMPLE": "x"}})
				if err != nil {
					t.Fatal(err)
				}
				covR2ApiWriteRecipeEnvRecord(t, env, data)
			case "bad-schema":
				data, err := json.Marshal(systemenv.Record{Schema: "cov-r2-api-bogus", Files: []string{}, Values: map[string]string{}})
				if err != nil {
					t.Fatal(err)
				}
				covR2ApiWriteRecipeEnvRecord(t, env, data)
			case "malformed":
				covR2ApiWriteRecipeEnvRecord(t, env, []byte("{not json"))
			case "":
			default:
				t.Fatalf("unknown record kind %q", tc.record)
			}
			if got := recipeEnvReady(configPath, env); got != tc.want {
				t.Fatalf("recipeEnvReady=%v, want %v (recipe=%q key=%v record=%q)", got, tc.want, tc.recipe, tc.key, tc.record)
			}
		})
	}
}
