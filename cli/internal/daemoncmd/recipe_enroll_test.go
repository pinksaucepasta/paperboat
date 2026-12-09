package daemoncmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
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

// A pairing that fails after the sign-in (the key save or setup) signs that session out again with the
// configuration's file-fallback choice as it was; a failed sign-in leaves the store alone.
func TestHostChildRecipeEnrollSignsAFailedPairingOut(t *testing.T) {
	session := clientapi.TokenSet{AccessToken: "at", RefreshToken: "rt", TokenType: "Bearer", ExpiresIn: 600, CLIClientSessionID: "cs_1", Scope: "recipe"}
	key := recipekey.File{TokenID: "abcdefgh23", PrivateKey: bytes.Repeat([]byte{5}, 32), Machine: bytes.Repeat([]byte{9}, 32)}
	failure := errors.New("step failed")
	for _, failing := range []string{"signIn", "saveKey", "setup"} {
		signOuts := 0
		steps := recipeEnrollSteps{
			loadConfig: func() (*config.Config, error) { return &config.Config{ServerURL: "https://api.example.test"}, nil },
			signIn: func(_ context.Context, cfg *config.Config, _ clientapi.TokenSet) error {
				cfg.Auth.AllowFileFallback = true
				if failing == "signIn" {
					return failure
				}
				return nil
			},
			signOut: func(_ context.Context, cfg *config.Config) error {
				signOuts++
				if cfg.Auth.AllowFileFallback {
					t.Errorf("%s: signed out with the sign-in's file fallback still set", failing)
				}
				return nil
			},
			saveKey: func(*config.Config, recipekey.File) ([]byte, error) {
				if failing == "saveKey" {
					return nil, failure
				}
				return bytes.Repeat([]byte{4}, 32), nil
			},
			setup:    func(context.Context) error { return failure },
			identity: func() (string, string, error) { return "", "", os.ErrNotExist },
		}
		_, err := hostChildRecipeEnroll(steps)(t.Context(), localapi.RecipeEnrollRequest{Session: session, RecipeKey: key})
		want := 1
		if failing == "signIn" {
			want = 0
		}
		if !errors.Is(err, failure) || signOuts != want {
			t.Fatalf("%s failing: err=%v, sign-outs %d; want the step's error and %d", failing, err, signOuts, want)
		}
	}
}
