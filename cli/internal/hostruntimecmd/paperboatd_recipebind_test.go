package hostruntimecmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
)

// On a user-mode platform RecipeBind refuses before the recipe token is touched: the refusal is
// errUnavailableUserMode, none of Bind's errors surfaces, and an empty token gets the same refusal.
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
