package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/spf13/cobra"
)

func machineEnvTestEnv(t *testing.T) systemenv.Env {
	t.Helper()
	root := t.TempDir()
	env := systemenv.Env{GOOS: "linux", Root: root, Getenv: func(string) string { return "" }, Exists: func(path string) bool { _, err := os.Stat(path); return err == nil }}
	old := envHookSystemEnv
	envHookSystemEnv = func() systemenv.Env { return env }
	t.Cleanup(func() { envHookSystemEnv = old })
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(root, "state"), filepath.Join(root, "run")))
	return env
}

// P8 #6: uninstall takes the root recipe binding and paperboatd's applied record with the machine-wide ENV, so
// nothing re-applies the vault values after a later uninstall step fails.
func TestRemoveRecipeEnvDropsTheRootBinding(t *testing.T) {
	env := machineEnvTestEnv(t)
	noServiceManager(t)
	t.Setenv("SUDO_USER", "")
	for _, path := range []string{statedir.RecipeBindingFile(), statedir.SystemEnvAppliedFile()} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.Install(map[string]string{"A": "1"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := removeRecipeEnv(""); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{statedir.RecipeBindingFile(), statedir.SystemEnvAppliedFile()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s left after uninstall: %v", path, err)
		}
	}
	if left := env.Leftovers(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// Question 1: a user with their own hook who cannot read the recipe key keeps their own values and
// gets the recipe's from the machine-wide record; before it exists, their own values still load.
func TestRecipeValuesFallBackToMachineRecordWhenKeyUnreadable(t *testing.T) {
	env := machineEnvTestEnv(t)
	oldVault := recipeVaultEnvironment
	t.Cleanup(func() { recipeVaultEnvironment = oldVault })
	recipeVaultEnvironment = func(context.Context, *cobra.Command) ([]string, error) {
		return nil, &fs.PathError{Op: "open", Path: "/root/.config/paperboat/recipe-key.json", Err: fs.ErrPermission}
	}
	own := []string{"OWN=1", "API_KEY=mine"}
	if got, err := withRecipeVaultValues(context.Background(), nil, own); err != nil || strings.Join(got, ",") != "OWN=1,API_KEY=mine" {
		t.Fatalf("no machine record: %v %v (the key error must not break the hook)", got, err)
	}
	if _, err := env.Install(map[string]string{"API_KEY": "recipe", "DB_URL": "x"}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := withRecipeVaultValues(context.Background(), nil, own)
	if err != nil || strings.Join(got, ",") != "OWN=1,API_KEY=mine,DB_URL=x" {
		t.Fatalf("with record: %v %v (own values win, the recipe adds the rest)", got, err)
	}
}

// Question 2: a machine not paired from a recipe has no machine-wide record, so the hook and pb
// exec/ssh add nothing.
func TestNonRecipeMachineAddsNothing(t *testing.T) {
	env := machineEnvTestEnv(t)
	if v := env.Values(); len(v) != 0 {
		t.Fatalf("values %v", v)
	}
	oldVault := recipeVaultEnvironment
	t.Cleanup(func() { recipeVaultEnvironment = oldVault })
	recipeVaultEnvironment = func(context.Context, *cobra.Command) ([]string, error) { return nil, nil }
	if got, err := withRecipeVaultValues(context.Background(), nil, []string{"OWN=1"}); err != nil || strings.Join(got, ",") != "OWN=1" {
		t.Fatalf("got %v %v", got, err)
	}
	if left := env.Leftovers(); len(left) != 0 {
		t.Fatalf("files %v", left)
	}
}

func TestRecipeWantsMachineEnv(t *testing.T) {
	for _, tc := range []struct {
		spec string
		want bool
	}{
		{`{"env":{"vaults":["ci"]}}`, true}, // shell defaults to true
		{`{"env":{"vaults":["ci"],"shell":true}}`, true},
		{`{"env":{"vaults":["ci"],"shell":false}}`, false},
		{`{}`, false},
	} {
		if got := recipeWantsMachineEnv(json.RawMessage(tc.spec)); got != tc.want {
			t.Fatalf("%s: %v", tc.spec, got)
		}
	}
}

// `pb daemon --foreground &` then `pb env run -- npm start`: env run waits for the daemon to write the
// values, shows progress, and gives up after its budget.
func TestEnvRunWaitsForMachineRecipeValues(t *testing.T) {
	env := machineEnvTestEnv(t)
	go func() {
		time.Sleep(300 * time.Millisecond)
		_, _ = env.Install(map[string]string{"API_KEY": "late"}, nil)
	}()
	var progress bytes.Buffer
	got := waitMachineRecipeValues(context.Background(), env, 5*time.Second, 50*time.Millisecond, &progress)
	if strings.Join(got, ",") != "API_KEY=late" || !strings.Contains(progress.String(), "Waiting for the Paperboat daemon") {
		t.Fatalf("got %v, progress %q", got, progress.String())
	}

	empty := machineEnvTestEnv(t)
	progress.Reset()
	start := time.Now()
	if got := waitMachineRecipeValues(context.Background(), empty, 200*time.Millisecond, 50*time.Millisecond, &progress); len(got) != 0 || time.Since(start) > 3*time.Second || !strings.Contains(progress.String(), "not ready") {
		t.Fatalf("budget: %v %q", got, progress.String())
	}
	// A recipe that declines records it: no wait at all.
	if _, err := empty.Decline(nil); err != nil {
		t.Fatal(err)
	}
	progress.Reset()
	if got := waitMachineRecipeValues(context.Background(), empty, 5*time.Second, 50*time.Millisecond, &progress); len(got) != 0 || progress.Len() != 0 {
		t.Fatalf("declined: %v %q", got, progress.String())
	}
	if _, err := os.Stat(filepath.Join(empty.Root, "etc/profile.d/paperboat-env.sh")); !os.IsNotExist(err) {
		t.Fatalf("declined wrote exports: %v", err)
	}
}

// Uninstall by root removes the machine-wide ENV and the copy this user installed before it.
func TestRemoveRecipeEnvRemovesBothScopes(t *testing.T) {
	env := machineEnvTestEnv(t)
	noServiceManager(t)
	t.Setenv("SUDO_USER", "") // the runner's own sudo user is not this test's
	user := env
	user.Home = filepath.Join(env.Root, "home")
	if _, err := user.Install(map[string]string{"A": "1"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Install(map[string]string{"A": "1"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := removeRecipeEnv(user.Home); err != nil {
		t.Fatal(err)
	}
	if left := append(env.Leftovers(), user.Leftovers()...); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// A failed machine-wide install says administrator rights are missing; a user's says what to fix.
func TestInstallFixNamesAdministrator(t *testing.T) {
	env := machineEnvTestEnv(t)
	if fix := installFix(env); !strings.Contains(fix, "administrator") {
		t.Fatalf("machine scope: %q", fix)
	}
	env.Home = "/home/u"
	if fix := installFix(env); !strings.Contains(fix, "writable") {
		t.Fatalf("user scope: %q", fix)
	}
}

// `sudo pb uninstall`: HOME is root's, so the sudo user's own copy is found by name; an unknown name
// touches nothing outside the machine scope.
func TestRemoveRecipeEnvSudoUser(t *testing.T) {
	env := machineEnvTestEnv(t)
	noServiceManager(t)
	own := env
	own.Home = filepath.Join(env.Root, "home", "u")
	if _, err := own.Install(map[string]string{"A": "1"}, nil); err != nil {
		t.Fatal(err)
	}
	old := lookupUser
	t.Cleanup(func() { lookupUser = old })
	lookupUser = func(name string) (*user.User, error) {
		if name != "u" {
			return nil, user.UnknownUserError(name)
		}
		return &user.User{HomeDir: own.Home}, nil
	}
	t.Setenv("SUDO_USER", "bogus")
	if err := removeRecipeEnv(filepath.Join(env.Root, "root")); err != nil || len(own.Leftovers()) == 0 {
		t.Fatalf("unknown sudo user removed the user's copy: %v %v", err, own.Leftovers())
	}
	t.Setenv("SUDO_USER", "u")
	if err := removeRecipeEnv(filepath.Join(env.Root, "root")); err != nil || len(own.Leftovers()) != 0 {
		t.Fatalf("sudo user's copy left: %v %v", err, own.Leftovers())
	}
}

// A plain user installed their own copy, then root installed machine-wide: the user's daemon never
// writes /etc and removes its own copy, so its shells read root's values.
func TestUserHookDefersToMachineInstall(t *testing.T) {
	env := machineEnvTestEnv(t)
	noServiceManager(t)
	own := env
	own.Home = filepath.Join(env.Root, "home")
	account := filepath.Join(own.Home, ".config", "paperboat", "env-hook.json") // `pb env hook`'s own record
	if err := os.MkdirAll(filepath.Dir(account), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(account, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := own.Install(map[string]string{"A": "stale"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Install(map[string]string{"A": "root"}, nil); err != nil {
		t.Fatal(err)
	}
	reader := env
	reader.UserHome = own.Home
	envHookSystemEnv = func() systemenv.Env { return reader }
	command := &cobra.Command{}
	var out bytes.Buffer
	command.SetOut(&out)
	if err := runSystemEnvironmentHook(command, true); err != nil {
		t.Fatal(err)
	}
	if left := own.Leftovers(); len(left) != 0 {
		t.Fatalf("user's own copy still shadows root's: %v", left)
	}
	if data, err := os.ReadFile(account); err != nil || string(data) != "{}" {
		t.Fatalf("the account hook's record was touched: %q %v", data, err)
	}
	if got := reader.Values(); len(got) != 1 || got[0] != "A=root" {
		t.Fatalf("values = %v", got)
	}
}

// noServiceManager keeps a test off the host's real service manager (the Windows registry).
func noServiceManager(t *testing.T) {
	old := envHookSystemManager
	envHookSystemManager = func(systemenv.Env) systemenv.Manager { return nil }
	t.Cleanup(func() { envHookSystemManager = old })
}

// L9 P8: only paperboatd writes the machine scope (from root's recipe binding). A root `pb env hook
// --install --system` (the host child when the login user is root, or sudo) reads no recipe key and
// writes nothing machine-wide.
func TestRootInstallLeavesMachineScopeToService(t *testing.T) {
	env := machineEnvTestEnv(t)
	noServiceManager(t)
	command := &cobra.Command{}
	var out bytes.Buffer
	command.SetOut(&out)
	if err := runSystemEnvironmentHook(command, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Paperboat service") {
		t.Fatalf("output = %q", out.String())
	}
	if left := env.Leftovers(); len(left) != 0 {
		t.Fatalf("root install wrote machine-wide files: %v", left)
	}
}

// pb says which scope the recipe ENV has and what it reaches (P-06): a user-scope install names what
// it does not reach and how to get machine-wide; a machine-wide one does not.
func TestRecipeEnvStatusNamesItsScope(t *testing.T) {
	env := machineEnvTestEnv(t)
	noServiceManager(t)
	if _, err := env.Install(map[string]string{"A": "1"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := systemEnvironmentHookStatus(env); !strings.HasPrefix(got, "Machine-wide recipe ENV: 1 values") || strings.Contains(got, "sudo") {
		t.Fatalf("machine scope: %q", got)
	}
	user := machineEnvTestEnv(t)
	user.Home = filepath.Join(user.Root, "home")
	if _, err := user.Install(map[string]string{"A": "1"}, nil); err != nil {
		t.Fatal(err)
	}
	got := systemEnvironmentHookStatus(user)
	if !strings.HasPrefix(got, "Recipe ENV for this user only: 1 values") || !strings.Contains(got, "not services or other users") || strings.Contains(got, "Running services") || !strings.Contains(got, "machine-wide install") {
		t.Fatalf("user scope: %q", got)
	}
}

// `pb env hook --install --system` removes the recipe ENV when the server says, finally, that this
// machine may no longer read the recipe (P-21: `pb daemon --foreground` containers have only this
// refresh); an outage keeps it.
func TestSystemHookRemovesTheEnvOnTheServersFinalAnswer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		removed bool
	}{
		{"revoked", &sessionauth.CredentialFailure{Cause: &api.APIError{Status: http.StatusBadRequest, Code: "invalid_grant"}}, true},
		{"outage", &api.APIError{Status: http.StatusServiceUnavailable}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// L9 P8: the machine scope is paperboatd's (recipeenv); pb's own refresh keeps the user scope.
			env := machineEnvTestEnv(t)
			env.Home = filepath.Join(env.Root, "home")
			envHookSystemEnv = func() systemenv.Env { return env }
			noServiceManager(t)
			if _, err := env.Install(map[string]string{"A": "secret"}, nil); err != nil {
				t.Fatal(err)
			}
			old := readRecipeMachineEnvironment
			readRecipeMachineEnvironment = func(context.Context, *cobra.Command) (map[string]string, json.RawMessage, bool, error) {
				return nil, nil, true, tc.err
			}
			t.Cleanup(func() { readRecipeMachineEnvironment = old })
			command := &cobra.Command{}
			command.SetOut(&bytes.Buffer{})
			if err := runSystemEnvironmentHook(command, true); err == nil {
				t.Fatal("the failure was not reported")
			}
			if got := len(env.Values()) == 0; got != tc.removed {
				t.Fatalf("values after %s: %v", tc.name, env.Values())
			}
		})
	}
}

// `pb env run` on a recipe machine (P-21): the server's final refusal of the recipe vault fetch stops it
// (the command does not run on the local copy, and the copy goes where the daemon would remove it); an
// outage or a container root without a login of its own still runs on the copy the daemon keeps.
func TestEnvRunUsesTheRecipeCopyOnlyUntilTheServersFinalAnswer(t *testing.T) {
	grant := &sessionauth.CredentialFailure{Cause: &api.APIError{Status: http.StatusBadRequest, Code: "invalid_grant"}}
	// The fetch error as recipeMachineEnvironment returns it, through the hook load pb env run uses.
	vaultFetch := func(cause error) func(*cobra.Command) ([]string, error) {
		return func(command *cobra.Command) ([]string, error) {
			old := recipeVaultEnvironment
			defer func() { recipeVaultEnvironment = old }()
			recipeVaultEnvironment = func(context.Context, *cobra.Command) ([]string, error) {
				return nil, fmt.Errorf("read the recipe's vaults: %w", friendlyCommandError(cause))
			}
			return accountValuesForRun(withRecipeVaults(context.Background(), command, envHookResult{values: []string{"OWN=1"}}))
		}
	}
	noLogin := func(*cobra.Command) ([]string, error) {
		return nil, envCommandError(nil, "Paperboat ENV not loaded: log in first with `pb login`; the command did not run.")
	}
	for _, tc := range []struct {
		name     string
		load     func(*cobra.Command) ([]string, error)
		readOnly bool // a plain user reading root's machine-wide copy: it cannot remove it
		final    bool
	}{
		{"revoked session", vaultFetch(errors.Join(api.ErrUnauthenticated, grant)), false, true},
		{"revoked recipe", vaultFetch(&api.APIError{Status: http.StatusNotFound, Code: "not_found"}), false, true},
		{"revoked, plain user", vaultFetch(grant), true, true},
		{"offline", vaultFetch(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}), false, false},
		{"server outage", vaultFetch(&api.APIError{Status: http.StatusServiceUnavailable}), false, false},
		{"bare 401", vaultFetch(api.ErrUnauthenticated), false, false},
		{"container root without a login", noLogin, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("PAPERBOAT_CONFIG", filepath.Join(home, "config.json"))
			env := machineEnvTestEnv(t)
			noServiceManager(t)
			if _, err := env.Install(map[string]string{"API_KEY": "recipe"}, nil); err != nil {
				t.Fatal(err)
			}
			if tc.readOnly {
				reader := env
				reader.UserHome = home
				envHookSystemEnv = func() systemenv.Env { return reader }
			}
			old := loadAccountEnvironment
			loadAccountEnvironment = tc.load
			t.Cleanup(func() { loadAccountEnvironment = old })
			if !tc.final {
				command, _ := runTestCommand()
				got, err := loadEnvironmentForRun(command)
				if err != nil || strings.Join(got, ",") != "API_KEY=recipe" {
					t.Fatalf("got %v, %v; want the machine copy", got, err)
				}
				return
			}
			marker := filepath.Join(home, "ran")
			root := newRootCommand()
			root.SetOut(&bytes.Buffer{})
			root.SetErr(&bytes.Buffer{})
			root.SetArgs([]string{"env", "run", "--", "touch", marker})
			err := root.Execute()
			if err == nil || !strings.Contains(err.Error(), "recipe access ended") || !strings.Contains(err.Error(), "did not run") || !sessionauth.RecipeAccessEnded(err) {
				t.Fatalf("err = %v", err)
			}
			if _, statErr := os.Stat(marker); statErr == nil {
				t.Fatal("the command ran on the local copy after the server's final answer")
			}
			if kept := len(env.Values()) > 0; kept != tc.readOnly {
				t.Fatalf("values after the final answer: %v (plain user %v)", env.Values(), tc.readOnly)
			}
		})
	}
}
