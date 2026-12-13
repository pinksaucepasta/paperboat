package daemoncmd

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipeenroll"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

// recipeEnrollment runs one recipe enrollment at a time; a second waits only as long as its own request may.
var recipeEnrollment = make(chan struct{}, 1)

// recipeEnrollSteps are the host child's recipe enrollment steps; tests replace them.
type recipeEnrollSteps struct {
	loadConfig func() (*config.Config, error)
	// signIn makes the recipe session this computer's sign-in; undo puts back the sign-in it replaced and revokes it.
	// A failure after the sign-in switched returns undo with the error.
	signIn  func(context.Context, *config.Config, clientapi.TokenSet) (undo func(context.Context) error, err error)
	saveKey func(*config.Config, recipekey.File) ([]byte, error)
	// setup adds this machine named name (empty: the host name).
	setup    func(ctx context.Context, name string) error
	identity func() (machineID, publicKey string, err error)
	// checkSignIn asks the server about this machine's sign-in (/v1/me); api.ErrUnauthenticated means it was rejected.
	checkSignIn func(context.Context, *config.Config) error
}

// recipeMachineRemovedMessage is pb pair's answer for a machine whose sign-in the server rejects: it was removed.
const recipeMachineRemovedMessage = "This machine was removed from Paperboat (its recipe was revoked, or machine_lifetime or remove_after_offline removed it). Run `pb uninstall`, then the recipe install again."

// hostChildRecipeEnroll is POST /v1/local/recipe/enroll in the host child (contract A7 as amended for P8, decision
// D2): paperboatd, binding a recipe as root, hands over the recipe session it started from the token and root's recipe
// key; this login-user process signs in with that session, stores the key as is, adds the machine (pb setup
// --enroll-only, a same-user child process) and answers who this machine is with the key's public half (base64). A
// machine already added only stores the key and answers, so binding again does not enroll again. The pbr_ token never
// reaches this process. A failure that leaves the session unkept is a recipeenv.NotKeptError, so root revokes it.
func hostChildRecipeEnroll(steps recipeEnrollSteps) func(context.Context, localapi.RecipeEnrollRequest) (localapi.RecipeEnrollResult, error) {
	return func(ctx context.Context, request localapi.RecipeEnrollRequest) (_ localapi.RecipeEnrollResult, resultErr error) {
		kept := false
		defer func() {
			if resultErr != nil && !kept && !errors.As(resultErr, new(*recipeenv.NotKeptError)) {
				resultErr = &recipeenv.NotKeptError{Message: resultErr.Error()}
			}
		}()
		if request.RecipeKey.TokenID == "" || len(request.RecipeKey.PrivateKey) == 0 {
			return localapi.RecipeEnrollResult{}, errors.New("the recipe key is incomplete")
		}
		select {
		case recipeEnrollment <- struct{}{}:
			defer func() { <-recipeEnrollment }()
		case <-ctx.Done():
			return localapi.RecipeEnrollResult{}, errors.New("another recipe pairing is still running; try again when it ends")
		}
		ctx, cancel := context.WithTimeout(ctx, adminapi.RecipeEnrollLimit)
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
		var machinePublic []byte
		if enrolled {
			// A machine removed since (recipe revoked, lifetime, offline) is not added again: say how to start over.
			// Only a rejected sign-in counts; the credential source refreshes an expired access token first.
			if err := steps.checkSignIn(ctx, cfg); errors.Is(err, api.ErrUnauthenticated) {
				return localapi.RecipeEnrollResult{}, &recipeenv.NotKeptError{Message: recipeMachineRemovedMessage, Refused: true}
			}
			// Root's key is stored as is on a machine already added too, so both copies always hold the same key.
			if machinePublic, err = steps.saveKey(cfg, request.RecipeKey); err != nil {
				return localapi.RecipeEnrollResult{}, err
			}
		} else {
			if machinePublic, kept, err = recipeEnrollNew(ctx, steps, cfg, request); err != nil {
				return localapi.RecipeEnrollResult{}, err
			}
			if machineID, publicKey, err = steps.identity(); err != nil {
				return localapi.RecipeEnrollResult{}, fmt.Errorf("read this machine's identity: %w", err)
			}
		}
		return localapi.RecipeEnrollResult{MachineID: machineID, IdentityPublicKey: publicKey, TokenID: request.RecipeKey.TokenID, MachinePublicKey: base64.StdEncoding.EncodeToString(machinePublic)}, nil
	}
}

// recipeEnrollNew signs in with the recipe session, stores root's recipe key and adds this machine. A failure before
// setup ran, or the server's final refusal of setup, reached nothing on the server: the previous sign-in and recipe
// key go back and kept is false. After any other setup failure the recipe sign-in stays (kept), since the server may
// have added the machine with it and the next pairing resumes from there.
func recipeEnrollNew(ctx context.Context, steps recipeEnrollSteps, cfg *config.Config, request localapi.RecipeEnrollRequest) (machinePublic []byte, kept bool, err error) {
	// A key that exists but cannot be read stops here, before anything changed, so an undo never deletes a file it
	// could not read.
	keyPath, err := filepath.Abs(recipekey.Path(cfg.Path()))
	if err != nil {
		return nil, false, err
	}
	previousKey, err := recipekey.ReadFile(keyPath)
	hadKey := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("read the recipe key: %w", err)
	}
	// Until setup finished, the parts waiting for an enrolled machine keep waiting.
	recipeEnrolling.Store(true)
	defer recipeEnrolling.Store(false)
	undo, err := steps.signIn(ctx, cfg, request.Session)
	if undo == nil {
		return nil, false, err
	}
	defer func() {
		if err != nil && !kept {
			err = errors.Join(err, undoRecipeEnroll(ctx, undo, keyPath, previousKey, hadKey))
		}
	}()
	if err != nil {
		return nil, false, err
	}
	if machinePublic, err = steps.saveKey(cfg, request.RecipeKey); err != nil {
		return nil, false, err
	}
	if err = steps.setup(ctx, request.Name); err != nil {
		return nil, !errors.As(err, new(*recipeenv.NotKeptError)), err
	}
	return machinePublic, true, nil
}

// undoRecipeEnroll puts back the sign-in and the recipe key a refused pairing replaced (0600, written whole).
func undoRecipeEnroll(ctx context.Context, undo func(context.Context) error, keyPath string, previousKey []byte, hadKey bool) error {
	err := undo(ctx)
	if hadKey {
		err = errors.Join(err, atomicfile.Write(keyPath, previousKey, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1}))
	} else if removeErr := os.Remove(keyPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		err = errors.Join(err, removeErr)
	}
	if err != nil {
		return fmt.Errorf("undo the recipe sign-in: %w", err)
	}
	return nil
}

// recipeSetupArgs are pb setup's arguments for a recipe enrollment into runtimeRoot, named name when one was given.
func recipeSetupArgs(runtimeRoot, name string) []string {
	args := []string{"setup", "--enroll-only", "--state-root", runtimeRoot}
	if name != "" {
		args = append(args, "--name="+name)
	}
	return args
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
		signIn: func(ctx context.Context, cfg *config.Config, session clientapi.TokenSet) (func(context.Context) error, error) {
			// A service has no keyring session: the sign-in goes to the protected file store, as pb login does there.
			allowFileFallback := cfg.Auth.AllowFileFallback
			if !cfg.Auth.AllowFileFallback && !config.CredentialStoreAvailable() {
				cfg.Auth.AllowFileFallback = true
			}
			store, err := config.ProfileStoreFor(cfg)
			if err == nil {
				err = store.PrepareSignIn(cfg.ServerURL)
			}
			if err != nil {
				return nil, err
			}
			signIn, err := recipeenroll.CompleteSignIn(ctx, cfg, store, session, nil)
			if signIn == nil {
				return nil, err
			}
			return func(ctx context.Context) error {
				err := signIn.Undo(ctx, nil)
				cfg.Auth.AllowFileFallback = allowFileFallback
				if saveErr := cfg.Save(); saveErr != nil {
					err = errors.Join(err, fmt.Errorf("save the configuration: %w", saveErr))
				}
				return err
			}, err
		},
		saveKey: recipeenroll.SaveKey,
		setup: func(ctx context.Context, name string) error {
			setup := exec.CommandContext(ctx, executable, recipeSetupArgs(runtimeRoot, name)...)
			processlaunch.ConfigureBackground(setup)
			// The server's refusal comes back as recipeenroll's exit code and last stdout line.
			var output recipeenroll.SetupOutput
			setup.Stdout, setup.Stderr = io.MultiWriter(logs, &output), logs
			err := setup.Run()
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == recipeenroll.SetupRefusedExit {
				return &recipeenv.NotKeptError{Message: output.Refusal(), Refused: true}
			}
			if err != nil {
				return fmt.Errorf("add this machine (pb setup): %w", err)
			}
			return nil
		},
		checkSignIn: func(ctx context.Context, cfg *config.Config) error {
			source, err := auth.NewSource(cfg)
			if err != nil {
				return err
			}
			credential, err := source.Credential()
			if err != nil {
				return err
			}
			client := api.New(cfg.ServerURL, credential, nil)
			client.SetCredentialSource(source)
			_, err = client.Me(ctx)
			return err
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
