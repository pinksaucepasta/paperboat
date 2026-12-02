//go:build darwin || linux || windows

package runtime

import (
	"context"
	"strings"
	"testing"
)

type recipeEnvStatic []string

func (s recipeEnvStatic) Environment() ([]string, error) { return s, nil }

// pb exec and pb ssh launches get a recipe machine's values under names the workspace ENV leaves
// unset, whatever the shell's startup files do; elsewhere nothing is added.
func TestLaunchEnvironmentAddsMachineRecipeValues(t *testing.T) {
	old := machineRecipeValues
	t.Cleanup(func() { machineRecipeValues = old })
	launch := managedEnvironmentForLaunch(recipeEnvStatic{"API_KEY=workspace"})
	machineRecipeValues = func() []string { return nil }
	if got, err := launch(context.Background()); err != nil || strings.Join(got, ",") != "API_KEY=workspace" {
		t.Fatalf("non-recipe machine: %v %v", got, err)
	}
	machineRecipeValues = func() []string { return []string{"API_KEY=recipe", "DB_URL=x"} }
	if got, err := launch(context.Background()); err != nil || strings.Join(got, ",") != "API_KEY=workspace,DB_URL=x" {
		t.Fatalf("recipe machine: %v %v", got, err)
	}
}
