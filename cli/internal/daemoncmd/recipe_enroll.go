package daemoncmd

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipeenroll"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

// recipeEnrollLimit bounds one recipe enrollment: the sign-in, then setup with its runtime download.
const recipeEnrollLimit = 10 * time.Minute

// recipeEnrollment runs one recipe enrollment at a time; a second waits only as long as its own request may.
var recipeEnrollment = make(chan struct{}, 1)

// recipeEnrollSteps are the host child's recipe enrollment steps; tests replace them.
type recipeEnrollSteps struct {
	loadConfig func() (*config.Config, error)
	signIn     func(context.Context, *config.Config, clientapi.TokenSet) error
	saveKey    func(*config.Config, recipekey.File) ([]byte, error)
	setup      func(context.Context) error
	identity   func() (machineID, publicKey string, err error)
}

// hostChildRecipeEnroll is POST /v1/local/recipe/enroll in the host child (contract A7 as amended for P8, decision
// D2): paperboatd, binding a recipe as root, hands over the recipe session it started from the token and root's recipe
// key; this login-user process signs in with that session, stores the key as is, adds the machine (pb setup
// --enroll-only, a same-user child process) and answers who this machine is with the key's public half (base64). A
// machine already added only stores the key and answers, so binding again does not enroll again. The pbr_ token never
// reaches this process.
func hostChildRecipeEnroll(steps recipeEnrollSteps) func(context.Context, localapi.RecipeEnrollRequest) (localapi.RecipeEnrollResult, error) {
	return func(ctx context.Context, request localapi.RecipeEnrollRequest) (localapi.RecipeEnrollResult, error) {
		if request.RecipeKey.TokenID == "" || len(request.RecipeKey.PrivateKey) == 0 {
			return localapi.RecipeEnrollResult{}, errors.New("the recipe key is incomplete")
		}
		select {
		case recipeEnrollment <- struct{}{}:
			defer func() { <-recipeEnrollment }()
		case <-ctx.Done():
			return localapi.RecipeEnrollResult{}, errors.New("another recipe pairing is still running; try again when it ends")
		}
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
			// Until setup finished, the parts waiting for an enrolled machine keep waiting.
			recipeEnrolling.Store(true)
			defer recipeEnrolling.Store(false)
			if err = steps.signIn(ctx, cfg, request.Session); err != nil {
				return localapi.RecipeEnrollResult{}, err
			}
		}
		// Root's key is stored as is, on a machine already added too, so both copies always hold the same key.
		machinePublic, err := steps.saveKey(cfg, request.RecipeKey)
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
		return localapi.RecipeEnrollResult{MachineID: machineID, IdentityPublicKey: publicKey, TokenID: request.RecipeKey.TokenID, MachinePublicKey: base64.StdEncoding.EncodeToString(machinePublic)}, nil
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
		signIn: func(ctx context.Context, cfg *config.Config, session clientapi.TokenSet) error {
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
			return recipeenroll.CompleteSignIn(ctx, cfg, store, session, nil)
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
