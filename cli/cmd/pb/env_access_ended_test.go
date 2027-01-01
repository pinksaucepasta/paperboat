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
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile/atomicfiletest"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/envhook"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/spf13/cobra"
)

// envTestRuntime answers the shell environment as the runtime does: values, or failure through the runtime's own
// writer. The errors are the ones the runtime's layer service holds for each control-plane answer
// (TestShellEnvironmentPassesTheServersFinalRefusalThrough proves that hop).
type envTestRuntime struct {
	failure error
	values  []string
	held    bool
	asked   []string // paths
}

// controlRefusal is the layer service's error for a control-plane refusal with this status and code.
func controlRefusal(status int, code string) error {
	return &envinject.DeliveryError{Cause: errors.Join(envinject.ErrNotReady, &api.APIError{Status: status, Code: code})}
}

// loggedInForEnvRun signs the test in (account usr_1, Personal workspace) and, unless rt is nil, starts a runtime
// the real client finds through its owner-only descriptor and control token. Both go in the machine state
// machineEnvTestEnv moved (statedir), where root and a login user read them: root reads no PAPERBOAT_CONFIG or
// PAPERBOAT_RUNTIME_STATE_ROOT.
func loggedInForEnvRun(t *testing.T, rt *envTestRuntime) {
	t.Helper()
	path, store := browserLoginFixture(t, "https://api.example.test")
	if err := store.Save(config.Profile{Issuer: "https://api.example.test", Account: config.Account{ID: "usr_1"}, CLIClientSessionID: "cls_1"}, config.Credential{AccessToken: "access", RefreshToken: "refresh"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAPERBOAT_WORKSPACE", "personal")
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", "")
	stateRoot := statedir.RuntimeDir()
	t.Setenv("PAPERBOAT_CONFIG", "")
	machineConfig, err := config.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(machineConfig), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(machineConfig, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	if rt == nil {
		return // the runtime is not running
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer local-token" {
			t.Errorf("runtime asked without its control token")
		}
		rt.asked = append(rt.asked, r.URL.Path)
		if rt.failure != nil {
			runtime.WriteShellEnvironmentFailure(w, rt.failure)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"values": rt.values, "held": rt.held}})
	}))
	t.Cleanup(server.Close)
	if err := os.MkdirAll(filepath.Join(stateRoot, "runtime"), 0o700); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"schema": "paperboat.worker-local/v1", "listen_address": strings.TrimPrefix(server.URL, "http://")})
	atomicfiletest.WriteOwnerOnly(t, filepath.Join(stateRoot, "runtime", "worker-local.json"), body)
	atomicfiletest.WriteOwnerOnly(t, filepath.Join(stateRoot, "runtime", "local-control-token"), []byte("local-token"))
}

type failingManager struct{}

func (failingManager) Set(context.Context, map[string]string) error {
	return errors.New("service manager refused")
}
func (failingManager) Unset(context.Context, []string) error {
	return errors.New("service manager refused")
}

// `pb env run` on a recipe machine through the real client and runtime answer: Paperboat's final refusal fails and the
// command does not start. Only the server's own answer about the recipe removes the local copy. An outage, a 5xx, a
// bare 401, a pending delivery, a stopped runtime or no login of its own (a container's root) still runs on the copy
// the daemon keeps.
func TestEnvRunFallsBackToTheRecipeCopyOnlyUntilPaperboatsFinalAnswer(t *testing.T) {
	grant := &sessionauth.CredentialFailure{Cause: fmt.Errorf("refresh Paperboat session: %w", &api.APIError{Status: http.StatusBadRequest, Code: "invalid_grant"})}
	bare401 := &api.APIError{Status: http.StatusUnauthorized, Code: "unauthenticated"}
	pending := &envTestRuntime{failure: &envinject.DeliveryError{Cause: envinject.ErrNotReady}}
	offline := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	const (
		user      = iota // the record is this user's own scope
		readOnly         // a plain user reading root's machine-wide copy: it cannot remove it
		userScope        // the daemon ran as this user: the copy is in its home
		managerFails
	)
	for _, tc := range []struct {
		name     string
		runtime  *envTestRuntime
		noLogin  bool
		vaultErr error // the recipe's vault fetch (recipeMachineEnvironment's answer)
		scope    int
		kind     string // "" = falls back to the copy; "recipe" = the recipe's own final answer
		wiped    bool   // the copy is removed
	}{
		// The local runtime's final refusal stops the command; it never removes the copy on its own (A).
		{name: "403 forbidden", runtime: &envTestRuntime{failure: controlRefusal(http.StatusForbidden, "forbidden")}, kind: envinject.AccessNoAccess},
		{name: "404 removed", runtime: &envTestRuntime{failure: controlRefusal(http.StatusNotFound, "not_found_or_forbidden")}, kind: envinject.AccessRemoved},
		{name: "invalid_grant", runtime: &envTestRuntime{failure: controlRefusal(http.StatusBadRequest, "invalid_grant")}, kind: envinject.AccessRevoked},
		{name: "final 401", runtime: &envTestRuntime{failure: &envinject.DeliveryError{Cause: fmt.Errorf("renew: %w", enrollment.ErrRenewalRefused)}}, kind: envinject.AccessUnauthorized},
		// The copy goes only on the server's own answer about the recipe: a removed machine's session is revoked.
		{name: "404 removed, recipe session revoked", runtime: &envTestRuntime{failure: controlRefusal(http.StatusNotFound, "not_found_or_forbidden")}, vaultErr: errors.Join(bare401, grant), kind: "recipe", wiped: true},
		{name: "removed, plain user", runtime: &envTestRuntime{failure: controlRefusal(http.StatusNotFound, "not_found_or_forbidden")}, vaultErr: grant, scope: readOnly, kind: "recipe"},
		{name: "removed, user scope", runtime: &envTestRuntime{failure: controlRefusal(http.StatusNotFound, "not_found_or_forbidden")}, vaultErr: grant, scope: userScope, kind: "recipe", wiped: true},
		{name: "removed, removal fails", runtime: &envTestRuntime{failure: controlRefusal(http.StatusNotFound, "not_found_or_forbidden")}, vaultErr: grant, scope: managerFails, kind: "recipe", wiped: true},
		{name: "pending, recipe revoked", runtime: pending, vaultErr: fmt.Errorf("read the recipe's vaults: %w", &api.APIError{Status: http.StatusNotFound, Code: "not_found"}), kind: "recipe", wiped: true},
		{name: "pending, bare 401 then invalid_grant", runtime: pending, vaultErr: errors.Join(bare401, grant), kind: "recipe", wiped: true},
		{name: "values, final answer behind a permission error", runtime: &envTestRuntime{values: []string{"OWN=1"}}, vaultErr: errors.Join(&fs.PathError{Op: "open", Path: "recipe-key.json", Err: fs.ErrPermission}, grant), kind: "recipe", wiped: true},
		// Not final (B, C): billing, SSO, a proxy's 403 and another 404 keep the copy.
		{name: "403 team_entitlement_required", runtime: &envTestRuntime{failure: controlRefusal(http.StatusForbidden, "team_entitlement_required")}},
		{name: "403 team_sso_required", runtime: &envTestRuntime{failure: controlRefusal(http.StatusForbidden, "team_sso_required")}},
		{name: "403 without a code", runtime: &envTestRuntime{failure: controlRefusal(http.StatusForbidden, "")}},
		{name: "404 other", runtime: &envTestRuntime{failure: controlRefusal(http.StatusNotFound, "not_found")}},
		{name: "500", runtime: &envTestRuntime{failure: controlRefusal(http.StatusInternalServerError, "internal_error")}},
		{name: "other 400", runtime: &envTestRuntime{failure: controlRefusal(http.StatusBadRequest, "validation_failed")}},
		{name: "outage", runtime: &envTestRuntime{failure: &envinject.DeliveryError{Cause: offline}}},
		{name: "503", runtime: &envTestRuntime{failure: controlRefusal(http.StatusServiceUnavailable, "authorization_unavailable")}},
		{name: "bare 401", runtime: &envTestRuntime{failure: controlRefusal(http.StatusUnauthorized, "machine_identity_invalid")}},
		{name: "pending", runtime: pending},
		{name: "pending, recipe server unreachable", runtime: pending, vaultErr: fmt.Errorf("read the recipe's vaults: %w", offline)},
		{name: "pending, bare 401 and its refresh 401", runtime: pending, vaultErr: errors.Join(bare401, &sessionauth.CredentialFailure{Cause: fmt.Errorf("refresh: %w", bare401)})},
		{name: "runtime down"},
		{name: "container root without a login", noLogin: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := machineEnvTestEnv(t)
			if tc.noLogin {
				home := t.TempDir()
				t.Setenv("PAPERBOAT_CONFIG", filepath.Join(home, "config.json"))
			} else {
				loggedInForEnvRun(t, tc.runtime)
			}
			noServiceManager(t)
			switch tc.scope {
			case readOnly:
				reader := env
				reader.UserHome = t.TempDir()
				envHookSystemEnv = func() systemenv.Env { return reader }
			case userScope:
				env.Home = t.TempDir()
				own := env
				envHookSystemEnv = func() systemenv.Env { return own }
			case managerFails:
				envHookSystemManager = func(systemenv.Env) systemenv.Manager { return failingManager{} }
			}
			if _, err := env.Install(map[string]string{"API_KEY": "recipe"}, nil); err != nil {
				t.Fatal(err)
			}
			oldVault := recipeVaultEnvironment
			t.Cleanup(func() { recipeVaultEnvironment = oldVault })
			recipeVaultEnvironment = func(context.Context, *cobra.Command) ([]string, error) { return nil, tc.vaultErr }

			root := newRootCommand()
			root.SetOut(&bytes.Buffer{})
			root.SetErr(&bytes.Buffer{})
			// Not on PATH: reaching it means the ENV loaded (or fell back) and pb went on to start the command.
			root.SetArgs([]string{"env", "run", "--", "pb-env-run-test-command-not-on-path"})
			err := root.Execute()
			started := err != nil && strings.Contains(err.Error(), "not found on PATH")
			if tc.kind == "" {
				if !started {
					t.Fatalf("err = %v; want the command started on the machine copy", err)
				}
				if got := strings.Join(env.Values(), ","); got != "API_KEY=recipe" {
					t.Fatalf("the copy changed after a non-final answer: %q", got)
				}
				return
			}
			if started || err == nil || !strings.Contains(err.Error(), "Paperboat ENV not loaded: access ended") || !strings.Contains(err.Error(), "did not run") || !envAccessEnded(err) {
				t.Fatalf("err = %v", err)
			}
			if tc.kind != "recipe" && !strings.Contains(err.Error(), (&envinject.AccessEndedError{Kind: tc.kind}).Error()) {
				t.Fatalf("err = %v, want kind %s", err, tc.kind)
			}
			if wiped := len(env.Values()) == 0; wiped != tc.wiped {
				t.Fatalf("copy wiped = %v after the final answer (scope %d): %v", wiped, tc.scope, env.Values())
			}
			if tc.scope == managerFails && !strings.Contains(err.Error(), "service manager refused") {
				t.Fatalf("the failed removal is not reported: %v", err)
			}
		})
	}
}

// The runtime's final-refusal code survives the trip to pb's client: each kind decodes to a typed AccessEndedError
// that the hook shows as one reason with no values; an unknown kind is still final; pending stays non-final.
func TestShellEnvironmentAccessEndedRoundTrip(t *testing.T) {
	record := envHookRecord{Schema: envHookSchema, AccountID: "usr_1", WorkspaceID: "personal"}
	for _, tc := range []struct {
		failure error
		kind    string
	}{
		{controlRefusal(http.StatusForbidden, "forbidden"), envinject.AccessNoAccess}, // says what gives access (below)
		{controlRefusal(http.StatusNotFound, "not_found_or_forbidden"), envinject.AccessRemoved},
		{controlRefusal(http.StatusForbidden, "team_entitlement_required"), ""},
		{controlRefusal(http.StatusBadRequest, "invalid_grant"), envinject.AccessRevoked},
		{&envinject.DeliveryError{Cause: enrollment.ErrRenewalRefused}, envinject.AccessUnauthorized},
		{&envinject.DeliveryError{Cause: envinject.ErrNotReady}, ""},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			runtime.WriteShellEnvironmentFailure(w, tc.failure)
		}))
		result := requestShellEnvironment(context.Background(), server.URL, "token", runtime.ShellEnvironmentPath, record)
		server.Close()
		var ended *envinject.AccessEndedError
		if final := errors.As(result.err, &ended); final != (tc.kind != "") || final && (ended.Kind != tc.kind || result.reason != (&envinject.AccessEndedError{Kind: tc.kind}).Error()) || len(result.values) != 0 || result.reason == "" {
			t.Fatalf("%v: result %+v", tc.failure, result)
		}
	}
	for _, want := range []string{"`env_read`", "On your own computer", "`pb team machine share`", "on a team's computer", "Ask a team admin"} {
		if text := (&envinject.AccessEndedError{Kind: envinject.AccessNoAccess}).Error(); !strings.Contains(text, want) || strings.Contains(text, envinject.AccessNoAccess) {
			t.Errorf("the refusal does not say %q: %s", want, text)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"environment_access_ended","kind":"$(evil)"}}`))
	}))
	defer server.Close()
	result := requestShellEnvironment(context.Background(), server.URL, "token", runtime.ShellEnvironmentPath, record)
	var ended *envinject.AccessEndedError
	if !errors.As(result.err, &ended) || ended.Kind != "refused" || strings.Contains(result.reason, "evil") {
		t.Fatalf("unknown kind: %+v", result)
	}
}

// The runtime's environment_offline notice reads as Paperboat being unreachable, not as an outdated pb.
func TestShellEnvironmentOfflineNotice(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runtime.WriteShellEnvironmentFailure(w, &envinject.DeliveryError{Cause: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused")}})
	}))
	defer server.Close()
	result := requestShellEnvironment(context.Background(), server.URL, "token", runtime.ShellEnvironmentPath, envHookRecord{Schema: envHookSchema, AccountID: "usr_1", WorkspaceID: "personal"})
	if result.err != nil || !strings.Contains(result.reason, "unreachable") || strings.Contains(result.reason, "update pb") {
		t.Fatalf("offline: %+v", result)
	}
}

// A typed nil *AccessEndedError in the tree is not a final answer and does not panic.
func TestEnvAccessEndedIgnoresATypedNilError(t *testing.T) {
	var ended *envinject.AccessEndedError
	if envAccessEnded(errors.Join(errors.New("offline"), ended)) {
		t.Fatal("a typed nil read as a final answer")
	}
}

// An offline `pb env run` on a recipe machine waits for at most one bounded recipe call: when this load's own recipe
// fetch already failed it is not asked again, and the re-check after a failed account load has its own short budget.
func TestEnvRunOfflineAsksTheRecipeOnce(t *testing.T) {
	offline := fmt.Errorf("read the recipe's vaults: %w", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")})
	for _, tc := range []struct {
		name    string
		runtime *envTestRuntime
		fetch   func(ctx context.Context) error
		calls   int
	}{
		{name: "this load's fetch already failed", runtime: &envTestRuntime{values: []string{"OWN=1"}}, fetch: func(context.Context) error { return offline }, calls: 1},
		{name: "re-check waits its own budget", runtime: &envTestRuntime{failure: &envinject.DeliveryError{Cause: envinject.ErrNotReady}}, fetch: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := machineEnvTestEnv(t)
			loggedInForEnvRun(t, tc.runtime)
			noServiceManager(t)
			if _, err := env.Install(map[string]string{"API_KEY": "recipe"}, nil); err != nil {
				t.Fatal(err)
			}
			calls := 0
			oldVault := recipeVaultEnvironment
			t.Cleanup(func() { recipeVaultEnvironment = oldVault })
			recipeVaultEnvironment = func(ctx context.Context, _ *cobra.Command) ([]string, error) {
				calls++
				return nil, tc.fetch(ctx)
			}
			root := newRootCommand()
			root.SetOut(&bytes.Buffer{})
			root.SetErr(&bytes.Buffer{})
			root.SetArgs([]string{"env", "run", "--", "pb-env-run-test-command-not-on-path"})
			start := time.Now()
			err := root.Execute()
			if err == nil || !strings.Contains(err.Error(), "not found on PATH") {
				t.Fatalf("err = %v; want the command started on the machine copy", err)
			}
			if elapsed := time.Since(start); calls != tc.calls || elapsed > recipeRecheckBudget+2*time.Second {
				t.Fatalf("recipe asked %d times, run took %v", calls, elapsed)
			}
		})
	}
}

// `pb env load` took the copy kept for shell startup, up to a minute old, so it loaded the old value right after
// `pb env set`. Its half of the hook line asks as pb env run does, and only the startup half takes the copy.
func TestEnvLoadAsksPaperboatAndShellStartupTakesTheCopy(t *testing.T) {
	machineEnvTestEnv(t)
	rt := &envTestRuntime{values: []string{"VALUE=one"}, held: true}
	loggedInForEnvRun(t, rt)
	emit := func(args ...string) (stdout, stderr string) {
		t.Helper()
		root := newRootCommand()
		var out, errOut bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&errOut)
		root.SetArgs(append([]string{"env", "hook", "--emit", "bash"}, args...))
		hook, _, err := root.Find([]string{"env", "hook"})
		if err != nil {
			t.Fatal(err)
		}
		path, err := envHookRecordPath(hook)
		if err != nil {
			t.Fatal(err)
		}
		record, _ := json.Marshal(envHookRecord{Schema: envHookSchema, ServerURL: "https://api.example.test", AccountID: "usr_1", WorkspaceID: "personal"})
		atomicfiletest.WriteOwnerOnly(t, path, record)
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		return out.String(), errOut.String()
	}
	if out, notice := emit("--load"); out != "export VALUE='one'\n" || notice != environmentHeldMessage+"\n" {
		t.Fatalf("load printed %q, %q", out, notice)
	}
	rt.held = false
	if out, notice := emit(); out != "export VALUE='one'\n" || notice != "" {
		t.Fatalf("shell startup printed %q, %q", out, notice)
	}
	if want := []string{runtime.ShellEnvironmentLaunchPath, runtime.ShellEnvironmentPath}; !slices.Equal(rt.asked, want) {
		t.Fatalf("asked %q, want %q", rt.asked, want)
	}
	for _, shell := range []string{"bash", "zsh", "fish", envhook.PowerShell} {
		startup, load, ok := strings.Cut(envHookLine(shell, "/opt/pb"), "pb()")
		if shell == "fish" || shell == envhook.PowerShell {
			startup, load, ok = strings.Cut(envHookLine(shell, "/opt/pb"), "function pb")
		}
		if !ok || strings.Contains(startup, "--load") || !strings.Contains(load, "--emit "+shell+" --load") {
			t.Fatalf("%s: startup %q, load %q", shell, startup, load)
		}
	}
}
