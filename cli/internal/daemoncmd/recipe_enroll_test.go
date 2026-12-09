package daemoncmd

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// The host child enrolls a recipe bind once: it signs in with the recipe session and root's machine key, adds the
// machine, and answers its identity with the token id. While that runs, the parts waiting for an enrolled machine
// keep waiting (the registration appears before setup finished). A second bind answers without enrolling again.
func TestHostChildRecipeEnrollSignsInSetsUpAndAnswersOnce(t *testing.T) {
	token, err := recipe.NewToken("")
	if err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{9}, 32)
	enrolled, signIns, setups, saves := false, 0, 0, 0
	public := bytes.Repeat([]byte{4}, 32)
	steps := recipeEnrollSteps{
		loadConfig: func() (*config.Config, error) { return &config.Config{ServerURL: "https://api.example.test"}, nil },
		signIn: func(_ context.Context, cfg *config.Config, got recipe.Token) error {
			signIns++
			if got.ID != token.ID || cfg.ServerURL != "https://api.example.test" {
				t.Errorf("sign-in with %s %s", got.ID, cfg.ServerURL)
			}
			return nil
		},
		saveKey: func(_ *config.Config, got recipe.Token, machineKey []byte) ([]byte, error) {
			saves++
			if got.ID != token.ID || !bytes.Equal(machineKey, key) {
				t.Errorf("key saved for %s: %x", got.ID, machineKey)
			}
			return public, nil
		},
		setup: func(context.Context) error {
			setups++
			enrolled = true
			if _, err := enrolledMachineID(); !os.IsNotExist(err) {
				t.Errorf("machine counted as enrolled while setup runs: %v", err)
			}
			return nil
		},
		identity: func() (string, string, error) {
			if !enrolled {
				return "", "", os.ErrNotExist
			}
			return "mach_1", "pk", nil
		},
	}
	enroll := hostChildRecipeEnroll(steps)
	for range 2 {
		got, err := enroll(t.Context(), localapi.RecipeEnrollRequest{Token: token.String(), MachineKey: key})
		if err != nil || got.MachineID != "mach_1" || got.IdentityPublicKey != "pk" || got.TokenID != token.ID || !bytes.Equal(got.MachinePublicKey, public) {
			t.Fatalf("enroll = %+v, %v", got, err)
		}
	}
	if signIns != 1 || setups != 1 || saves != 2 {
		t.Fatalf("sign-ins %d, setups %d, key saves %d; want 1, 1, 2", signIns, setups, saves)
	}
	if recipeEnrolling.Load() {
		t.Fatal("enrollment still marked running")
	}
	if _, err := enroll(t.Context(), localapi.RecipeEnrollRequest{Token: "pbr_bad", MachineKey: key}); err == nil {
		t.Fatal("an invalid token was accepted")
	}
}
