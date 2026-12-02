package daemoncmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// The machine-wide hook follows the recipe: installed for a recipe with ENV, never when the recipe sets
// "env": {"shell": false}, and removed when a later revision declines it.
func TestRecipeApplySystemHookFollowsOptOut(t *testing.T) {
	var ran []string
	run := func(_ context.Context, args ...string) ([]byte, error) {
		ran = append(ran, strings.Join(args, " "))
		return []byte(`{"ok":true}`), nil
	}
	a := &recipeApplier{statePath: filepath.Join(t.TempDir(), "s.json"), run: run}
	declined := recipe.Recipe{Env: &recipe.Env{Vaults: []string{"ci"}, Shell: false}}
	if _, err := a.apply(context.Background(), 1, declined); err != nil || len(ran) != 0 {
		t.Fatalf("declined recipe ran %v (%v)", ran, err)
	}
	wanted := recipe.Recipe{Env: &recipe.Env{Vaults: []string{"ci"}, Shell: true}}
	for revision := int64(2); revision <= 3; revision++ { // the second apply is a no-op
		if _, err := a.apply(context.Background(), revision, wanted); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.apply(context.Background(), 4, declined); err != nil {
		t.Fatal(err)
	}
	want := "env hook --install --system\nenv hook --uninstall --system"
	if got := strings.Join(ran, "\n"); got != want {
		t.Fatalf("ran:\n%s", got)
	}
}

// The daemon serves the recipe's values only while the machine record exists, and caches pb's answer.
func TestRecipeEnvServerServesValuesWhileHookInstalled(t *testing.T) {
	env := systemenv.Env{GOOS: "linux", Root: t.TempDir(), Getenv: func(string) string { return "" }, Exists: func(string) bool { return false }}
	calls := 0
	now := time.Unix(1000, 0)
	s := &recipeEnvServer{env: env, now: func() time.Time { return now }, run: func(_ context.Context, args ...string) ([]byte, error) {
		calls++
		if strings.Join(args, " ") != "env hook --recipe-values" {
			t.Fatalf("ran %v", args)
		}
		return []byte(`{"values":["API_KEY=s3cr3t"]}`), nil
	}}
	get := func() []string {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, systemenv.ValuesPath, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d", w.Code)
		}
		var body struct{ Values []string }
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Values
	}
	if v := get(); len(v) != 0 || calls != 0 {
		t.Fatalf("no record: %v, %d calls", v, calls)
	}
	if err := os.MkdirAll(filepath.Dir(env.RecordPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.RecordPath(), []byte(`{"schema":"`+systemenv.RecordSchema+`","files":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if v := get(); len(v) != 1 || v[0] != "API_KEY=s3cr3t" {
		t.Fatalf("values %v", v)
	}
	get()
	if calls != 1 {
		t.Fatalf("pb ran %d times within the cache window", calls)
	}
	now = now.Add(recipeEnvCacheTTL)
	get()
	if calls != 2 {
		t.Fatalf("cache never expired: %d calls", calls)
	}
}
