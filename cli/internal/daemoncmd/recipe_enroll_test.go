package daemoncmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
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
	cfg := recipeEnrollConfig(t)
	steps := recipeEnrollSteps{
		loadConfig: func() (*config.Config, error) { return cfg, nil },
		signIn: func(_ context.Context, cfg *config.Config, got clientapi.TokenSet) (func(context.Context) error, error) {
			signIns++
			if got != session || cfg.ServerURL != "https://api.example.test" {
				t.Errorf("sign-in with another session or server %s", cfg.ServerURL)
			}
			return func(context.Context) error { t.Error("a pairing that worked was undone"); return nil }, nil
		},
		saveKey: func(_ *config.Config, got recipekey.File) ([]byte, error) {
			saves++
			if got.TokenID != key.TokenID || !bytes.Equal(got.Machine, key.Machine) || !bytes.Equal(got.PrivateKey, key.PrivateKey) {
				t.Error("the key was not saved as root sent it")
			}
			return public, nil
		},
		setup: func(_ context.Context, name string) error {
			setups++
			if name != "web-1" {
				t.Errorf("setup named %q, want the pairing's --name", name)
			}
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
		checkSignIn: func(context.Context, *config.Config) error { return nil },
	}
	enroll := hostChildRecipeEnroll(steps)
	for range 2 {
		got, err := enroll(t.Context(), localapi.RecipeEnrollRequest{Session: session, RecipeKey: key, Name: "web-1"})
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

// L13: binding again on a machine whose sign-in the server rejects (removed since: recipe revoked, lifetime,
// offline) answers how to start over, as the server's refusal, and stores nothing; any other probe failure binds.
func TestRecipeEnrollRefusesRemovedMachine(t *testing.T) {
	key := recipekey.File{TokenID: "abcdefgh23", PrivateKey: bytes.Repeat([]byte{5}, 32), Machine: bytes.Repeat([]byte{9}, 32)}
	session := clientapi.TokenSet{AccessToken: "at", RefreshToken: "rt", TokenType: "Bearer", ExpiresIn: 600, CLIClientSessionID: "cs_1"}
	cfg := recipeEnrollConfig(t)
	probe, saves := api.ErrUnauthenticated, 0
	steps := recipeEnrollSteps{
		loadConfig: func() (*config.Config, error) { return cfg, nil },
		signIn: func(context.Context, *config.Config, clientapi.TokenSet) (func(context.Context) error, error) {
			t.Error("an added machine signed in again")
			return nil, errors.New("signed in")
		},
		saveKey: func(*config.Config, recipekey.File) ([]byte, error) {
			saves++
			return bytes.Repeat([]byte{4}, 32), nil
		},
		setup:       func(context.Context, string) error { t.Error("setup ran"); return nil },
		identity:    func() (string, string, error) { return "mach_1", "pk", nil },
		checkSignIn: func(context.Context, *config.Config) error { return probe },
	}
	_, err := hostChildRecipeEnroll(steps)(t.Context(), localapi.RecipeEnrollRequest{Session: session, RecipeKey: key})
	var notKept *recipeenv.NotKeptError
	if !errors.As(err, &notKept) || !notKept.Refused || notKept.Message != recipeMachineRemovedMessage || saves != 0 {
		t.Fatalf("err = %v, key saves %d; want the removed-machine refusal and no save", err, saves)
	}
	probe = errors.New("server unreachable")
	if _, err := hostChildRecipeEnroll(steps)(t.Context(), localapi.RecipeEnrollRequest{Session: session, RecipeKey: key}); err != nil || saves != 1 {
		t.Fatalf("an unreachable server refused the bind: %v, key saves %d", err, saves)
	}
}

// L14: the setup child gets the pairing's machine name as one argument, only when one was given.
func TestRecipeSetupArgs(t *testing.T) {
	if got := strings.Join(recipeSetupArgs("/state/runtime", ""), " "); got != "setup --enroll-only --state-root /state/runtime" {
		t.Fatalf("args = %q", got)
	}
	if got := strings.Join(recipeSetupArgs("/state/runtime", "web 1"), "|"); got != "setup|--enroll-only|--state-root|/state/runtime|--name=web 1" {
		t.Fatalf("args = %q", got)
	}
}

// recipeEnrollConfig is a configuration in its own directory, where the recipe key lives next to it.
func recipeEnrollConfig(t *testing.T) *config.Config {
	t.Helper()
	shorttemp.LocalRoot(t)
	cfg, err := config.Load(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerURL = "https://api.example.test"
	return cfg
}

// Only what reached nothing on the server is undone: a failed key save or the server's final refusal of setup put the
// previous sign-in and recipe key back and answer that the session was not kept (root revokes it; a refusal keeps the
// server's sentence). Any other setup failure keeps the recipe sign-in and root's key, since the server may have added
// the machine with it; a failed sign-in has nothing to undo (main's TestRecipePairUndoesItsSignInWhenSetupIsRefused,
// in the host child).
func TestHostChildRecipeEnrollUndoesOnlyWhatReachedNoServer(t *testing.T) {
	session := clientapi.TokenSet{AccessToken: "at", RefreshToken: "rt", TokenType: "Bearer", ExpiresIn: 600, CLIClientSessionID: "cs_1", Scope: "recipe"}
	key := recipekey.File{TokenID: "abcdefgh23", PrivateKey: bytes.Repeat([]byte{5}, 32), Machine: bytes.Repeat([]byte{9}, 32)}
	refusal := "This machine is already registered in Paperboat; a recipe install only adds new machines. Run `pb uninstall`, then the recipe install again."
	for _, test := range []struct {
		name        string
		failing     string
		existingKey bool
		undone      bool
		notKept     bool
	}{
		{"sign-in fails", "signIn", true, false, true},
		{"sign-in fails after it switched", "signInSwitched", true, true, true},
		{"key save fails", "saveKey", false, true, true},
		{"setup refused, no previous key", "refused", false, true, true},
		{"setup refused, previous key", "refused", true, true, true},
		{"setup fails otherwise", "setup", true, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			failure := errors.New("step failed")
			cfg := recipeEnrollConfig(t)
			keyPath := recipekey.Path(cfg.Path())
			if test.existingKey {
				if err := os.WriteFile(keyPath, []byte(`{"previous":"key"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			undos := 0
			steps := recipeEnrollSteps{
				loadConfig: func() (*config.Config, error) { return cfg, nil },
				signIn: func(context.Context, *config.Config, clientapi.TokenSet) (func(context.Context) error, error) {
					if test.failing == "signIn" {
						return nil, failure
					}
					undo := func(context.Context) error { undos++; return nil }
					if test.failing == "signInSwitched" {
						return undo, failure
					}
					return undo, nil
				},
				saveKey: func(cfg *config.Config, _ recipekey.File) ([]byte, error) {
					if test.failing == "saveKey" {
						return nil, failure
					}
					return bytes.Repeat([]byte{4}, 32), os.WriteFile(recipekey.Path(cfg.Path()), []byte(`{"root":"key"}`), 0o600)
				},
				setup: func(context.Context, string) error {
					if test.failing == "refused" {
						return &recipeenv.NotKeptError{Message: refusal, Refused: true}
					}
					return failure
				},
				identity: func() (string, string, error) { return "", "", os.ErrNotExist },
			}
			_, err := hostChildRecipeEnroll(steps)(t.Context(), localapi.RecipeEnrollRequest{Session: session, RecipeKey: key})
			var notKept *recipeenv.NotKeptError
			if err == nil || errors.As(err, &notKept) != test.notKept {
				t.Fatalf("err = %v, want not-kept %v", err, test.notKept)
			}
			if test.failing == "refused" && (!notKept.Refused || notKept.Message != refusal) {
				t.Fatalf("the refusal became %+v", notKept)
			}
			if test.failing != "refused" && !strings.Contains(err.Error(), "step failed") {
				t.Fatalf("the step's error was lost: %v", err)
			}
			if want := map[bool]int{true: 1, false: 0}[test.undone]; undos != want {
				t.Fatalf("undone %d times, want %d", undos, want)
			}
			saved, readErr := os.ReadFile(keyPath)
			switch {
			case !test.undone && test.failing == "setup":
				if string(saved) != `{"root":"key"}` {
					t.Fatalf("root's key was not kept: %q %v", saved, readErr)
				}
			case test.existingKey:
				if string(saved) != `{"previous":"key"}` {
					t.Fatalf("the previous recipe key was not put back: %q %v", saved, readErr)
				}
			case !errors.Is(readErr, os.ErrNotExist):
				t.Fatalf("root's key was left after the undo: %q %v", saved, readErr)
			}
			if recipeEnrolling.Load() {
				t.Fatal("enrollment still marked running")
			}
		})
	}
}

// A recipe key that exists but cannot be read stops the pairing before it signs in, so an undo never deletes it; root
// revokes the session nobody kept (main's TestRecipePairStopsOnAnUnreadableRecipeKey, in the host child).
func TestHostChildRecipeEnrollStopsOnAnUnreadableRecipeKey(t *testing.T) {
	cfg := recipeEnrollConfig(t)
	// A directory where the key file belongs: reading it fails with something other than not-exist.
	if err := os.MkdirAll(recipekey.Path(cfg.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	steps := recipeEnrollSteps{
		loadConfig: func() (*config.Config, error) { return cfg, nil },
		signIn: func(context.Context, *config.Config, clientapi.TokenSet) (func(context.Context) error, error) {
			t.Error("signed in before reading the recipe key")
			return func(context.Context) error { return nil }, nil
		},
		saveKey: func(*config.Config, recipekey.File) ([]byte, error) {
			t.Error("the key was saved")
			return nil, errors.New("saved")
		},
		setup:    func(context.Context, string) error { t.Error("setup ran"); return nil },
		identity: func() (string, string, error) { return "", "", os.ErrNotExist },
	}
	session := clientapi.TokenSet{AccessToken: "at", RefreshToken: "rt", TokenType: "Bearer", ExpiresIn: 600, CLIClientSessionID: "cs_1"}
	key := recipekey.File{TokenID: "abcdefgh23", PrivateKey: bytes.Repeat([]byte{5}, 32), Machine: bytes.Repeat([]byte{9}, 32)}
	_, err := hostChildRecipeEnroll(steps)(t.Context(), localapi.RecipeEnrollRequest{Session: session, RecipeKey: key})
	var notKept *recipeenv.NotKeptError
	if !errors.As(err, &notKept) || notKept.Refused || !strings.Contains(err.Error(), "read the recipe key") {
		t.Fatalf("err = %v", err)
	}
	if info, statErr := os.Stat(recipekey.Path(cfg.Path())); statErr != nil || !info.IsDir() {
		t.Fatalf("the unreadable key was touched: %v", statErr)
	}
}
