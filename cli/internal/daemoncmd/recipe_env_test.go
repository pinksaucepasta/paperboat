package daemoncmd

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// Every apply hands the machine-wide ENV to pb (which reads the values and the opt-out itself);
// SystemHook follows the recipe, so the refresh timer runs only while the recipe wants it.
func TestRecipeApplyMachineEnvFollowsRecipe(t *testing.T) {
	var ran []string
	run := func(_ context.Context, args ...string) ([]byte, error) {
		ran = append(ran, strings.Join(args, " "))
		return []byte(`{"ok":true}`), nil
	}
	a := &recipeApplier{statePath: filepath.Join(t.TempDir(), "s.json"), run: run}
	for i, tc := range []struct {
		r    recipe.Recipe
		want bool
	}{
		{recipe.Recipe{Env: &recipe.Env{Vaults: []string{"ci"}, Shell: false}}, false},
		{recipe.Recipe{Env: &recipe.Env{Vaults: []string{"ci"}, Shell: true}}, true},
		{recipe.Recipe{}, false},
	} {
		ran = nil
		if _, err := a.apply(context.Background(), int64(i+1), recipeBody{Recipe: tc.r}); err != nil {
			t.Fatal(err)
		}
		if strings.Join(ran, "\n") != "env hook --install --system" || a.load().SystemHook != tc.want {
			t.Fatalf("apply %d: ran %v, SystemHook %v", i, ran, a.load().SystemHook)
		}
	}
}
