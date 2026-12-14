package hostruntimecmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
)

// Report §5/T5(2): on a non-root (user-mode) platform, RecipeBind must refuse before the recipe token is
// touched — before recipeenv.Bind can spend it. paperboatd calls recipeenv.Bind directly (it has no seam field
// like removeRecipe), so the bind is proven unreachable two ways: the refusal is paperboatd's own
// errUnavailableUserMode and none of Bind's sentinels (token parse, unavailable, not-running) surfaces; and an
// empty token — which the length check would refuse before Bind anyway — still gets the Root refusal, proving
// Root() precedes every later check.
func TestRecipeBindRefusesNonRootBeforeTheBind(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{root: false})
	for name, token := range map[string]string{
		"valid-length token": "pbr_" + strings.Repeat("a", 40),
		"empty token":        "",
	} {
		_, err := d.RecipeBind(t.Context(), adminapi.RecipeBindArgs{Token: token})
		if !errors.Is(err, errUnavailableUserMode) {
			t.Fatalf("%s: err=%v, want errUnavailableUserMode", name, err)
		}
		if errors.Is(err, recipeenv.ErrInvalidToken) || errors.Is(err, recipeenv.ErrUnavailable) || errors.Is(err, recipeenv.ErrNotRunning) {
			t.Fatalf("%s: err=%v came from recipeenv.Bind, want refusal before it", name, err)
		}
	}
}
