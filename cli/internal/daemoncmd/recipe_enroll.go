package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipeenroll"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// recipeEnrollLimit bounds one recipe enrollment: the sign-in, then setup with its runtime download.
const recipeEnrollLimit = 10 * time.Minute

// recipeEnrollment runs one recipe enrollment at a time.
var recipeEnrollment sync.Mutex

// recipeEnrollSteps are the host child's recipe enrollment steps; tests replace them.
type recipeEnrollSteps struct {
	loadConfig func() (*config.Config, error)
	signIn     func(context.Context, *config.Config, recipe.Token) error
	saveKey    func(*config.Config, recipe.Token, []byte) ([]byte, error)
	setup      func(context.Context) error
	identity   func() (machineID, publicKey string, err error)
}

// hostChildRecipeEnroll is POST /v1/local/recipe/enroll in the host child (contract A7, decision D2): paperboatd,
// binding a recipe as root, hands over the token and the recipe machine key root generated; this login-user process
// signs in with the recipe session, stores that key as is, adds the machine (pb setup --enroll-only, a same-user child
// process) and answers who this machine is with the key's public half. A machine already added only stores the key
// and answers, so binding again does not enroll again.
func hostChildRecipeEnroll(steps recipeEnrollSteps) func(context.Context, localapi.RecipeEnrollRequest) (localapi.RecipeEnrollResult, error) {
	return func(ctx context.Context, request localapi.RecipeEnrollRequest) (localapi.RecipeEnrollResult, error) {
		token, err := recipe.ParseToken(request.Token)
		if err != nil {
			return localapi.RecipeEnrollResult{}, fmt.Errorf("read the recipe token: %w", err)
		}
		recipeEnrollment.Lock()
		defer recipeEnrollment.Unlock()
		recipeEnrolling.Store(true)
		defer recipeEnrolling.Store(false)
		ctx, cancel := context.WithTimeout(ctx, recipeEnrollLimit)
		defer cancel()
		cfg, err := steps.loadConfig()
		if err != nil {
			return localapi.RecipeEnrollResult{}, err
		}
		machineID, publicKey, err := steps.identity()
		enrolled := !errors.Is(err, os.ErrNotExist)
		if enrolled && err != nil {
			return localapi.RecipeEnrollResult{}, fmt.Errorf("read this machine's identity: %w", err)
		}
		if !enrolled {
			if err = steps.signIn(ctx, cfg, token); err != nil {
				return localapi.RecipeEnrollResult{}, err
			}
		}
		// Root's key is stored as is, on a machine already added too, so both copies always hold the same key.
		machinePublic, err := steps.saveKey(cfg, token, request.MachineKey)
		if err != nil {
			return localapi.RecipeEnrollResult{}, err
		}
		if !enrolled {
			if err = steps.setup(ctx); err != nil {
				return localapi.RecipeEnrollResult{}, err
			}
			if machineID, publicKey, err = steps.identity(); err != nil {
				return localapi.RecipeEnrollResult{}, fmt.Errorf("read this machine's identity: %w", err)
			}
		}
		return localapi.RecipeEnrollResult{MachineID: machineID, IdentityPublicKey: publicKey, TokenID: token.ID, MachinePublicKey: machinePublic}, nil
	}
}

// productionRecipeEnrollSteps signs in with the daemon's configuration and sets up with this executable.
func productionRecipeEnrollSteps(loadConfig func() (*config.Config, error), executable, runtimeRoot string, logs io.Writer) recipeEnrollSteps {
	return recipeEnrollSteps{
		loadConfig: func() (*config.Config, error) {
			cfg, err := loadConfig()
			if err != nil {
				return nil, err
			}
			if v := strings.TrimSpace(os.Getenv("PAPERBOAT_CONTROL_URL")); v != "" {
				if cfg.ServerURL, err = config.NormalizeServerURL(v); err != nil {
					return nil, err
				}
			}
			return cfg, nil
		},
		signIn: func(ctx context.Context, cfg *config.Config, token recipe.Token) error {
			// A service has no keyring session: the sign-in goes to the protected file store, as pb login does there.
			if !cfg.Auth.AllowFileFallback && !config.CredentialStoreAvailable() {
				cfg.Auth.AllowFileFallback = true
			}
			store, err := config.ProfileStoreFor(cfg)
			if err == nil {
				err = store.PrepareSignIn(cfg.ServerURL)
			}
			if err != nil {
				return err
			}
			host, _ := os.Hostname()
			if strings.TrimSpace(host) == "" {
				host = runtime.GOOS
			}
			_, err = recipeenroll.SignIn(ctx, cfg, store, token, "Recipe on "+host, nil)
			return err
		},
		saveKey: recipeenroll.SaveKey,
		setup: func(ctx context.Context) error {
			setup := exec.CommandContext(ctx, executable, "setup", "--enroll-only", "--state-root", runtimeRoot)
			setup.Stdout, setup.Stderr = logs, logs
			if err := setup.Run(); err != nil {
				return fmt.Errorf("add this machine (pb setup): %w", err)
			}
			return nil
		},
		identity: func() (string, string, error) {
			store, err := runtimeIdentityStore()
			if err != nil {
				return "", "", err
			}
			registration, err := store.Registration()
			if err != nil {
				return "", "", err
			}
			return registration.MachineID, registration.PublicIdentityKey, nil
		},
	}
}
