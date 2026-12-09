package daemoncmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

// The host child enrolls a recipe bind once: it signs in with the session root started, stores root's recipe key as
// is, adds the machine, and answers its identity with the key's token id and machine public key. While that runs, the
// parts waiting for an enrolled machine keep waiting (the registration appears before setup finished). A second bind
// answers without enrolling again.
func TestHostChildRecipeEnrollSignsInSetsUpAndAnswersOnce(t *testing.T) {
	session := clientapi.TokenSet{AccessToken: "at", RefreshToken: "rt", TokenType: "Bearer", ExpiresIn: 600, CLIClientSessionID: "cs_1", Scope: "recipe"}
	key := recipekey.File{TokenID: "abcdefgh23", PrivateKey: bytes.Repeat([]byte{5}, 32), Machine: bytes.Repeat([]byte{9}, 32)}
	enrolled, signIns, setups, saves := false, 0, 0, 0
	public := bytes.Repeat([]byte{4}, 32)
	steps := recipeEnrollSteps{
		loadConfig: func() (*config.Config, error) { return &config.Config{ServerURL: "https://api.example.test"}, nil },
		signIn: func(_ context.Context, cfg *config.Config, got clientapi.TokenSet) error {
			signIns++
			if got != session || cfg.ServerURL != "https://api.example.test" {
				t.Errorf("sign-in with another session or server %s", cfg.ServerURL)
			}
			return nil
		},
		saveKey: func(_ *config.Config, got recipekey.File) ([]byte, error) {
			saves++
			if got.TokenID != key.TokenID || !bytes.Equal(got.Machine, key.Machine) || !bytes.Equal(got.PrivateKey, key.PrivateKey) {
				t.Error("the key was not saved as root sent it")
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
		got, err := enroll(t.Context(), localapi.RecipeEnrollRequest{Session: session, RecipeKey: key})
		if err != nil || got.MachineID != "mach_1" || got.IdentityPublicKey != "pk" || got.TokenID != "abcdefgh23" || got.MachinePublicKey != base64.StdEncoding.EncodeToString(public) {
			t.Fatalf("enroll = %+v, %v", got, err)
		}
	}
	if signIns != 1 || setups != 1 || saves != 2 {
		t.Fatalf("sign-ins %d, setups %d, key saves %d; want 1, 1, 2", signIns, setups, saves)
	}
	if recipeEnrolling.Load() {
		t.Fatal("enrollment still marked running")
	}
	if _, err := enroll(t.Context(), localapi.RecipeEnrollRequest{Session: session}); err == nil {
		t.Fatal("a request without a recipe key was accepted")
	}
}
