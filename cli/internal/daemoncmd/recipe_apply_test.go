package daemoncmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// A recipe's sections are applied with pb's own commands, once: re-applying the same revision runs
// nothing, a removed tunnel is deleted, and a confirmation is answered with --yes (F26-05, P-20).
func TestRecipeApplyEnsuresSectionsWithPBCommands(t *testing.T) {
	var ran []string
	run := func(_ context.Context, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		ran = append(ran, line)
		switch {
		case args[0] == "tunnel" && args[1] == "create":
			// pb tunnel create --json prints the resource under "tunnel" (F26-05 device check, a test Mac).
			return []byte(`{"schema":"paperboat.tunnel/v1","kind":"tunnel_create","tunnel":{"kind":"tunnel","id":"tunnel_1","name":"` + args[2] + `"}}`), nil
		case args[0] == "config" && !strings.Contains(line, "--yes"):
			// pb's own answer without --yes (cli/cmd/pb/confirmation.go confirmationRequired; P-20).
			return []byte(`{"schema_version":"1.0","ok":false,"error":{"code":"confirmation_required","category":"user_action","message":"This changes resources and needs confirmation; run it again with --yes.","retryable":true,"state_changed":false,"recovery":"add --yes"}}`), errors.New("exit status 2")
		}
		return []byte(`{"ok":true,"data":{}}`), nil
	}
	source := filepath.Join(t.TempDir(), "paperboat", "config-sync.jsonc")
	a := &recipeApplier{statePath: filepath.Join(t.TempDir(), "recipe-apply.json"), machine: func() string { return "runner-7" }, machineSource: source, run: run,
		linkTunnel: func(context.Context, string, string) error { return nil }}
	r := recipe.Recipe{Tunnels: []recipe.Tunnel{{Target: "8123", Access: "private", TTL: "7d", HostHeader: "app.example.test"}},
		Config: &recipe.Config{Repository: "dotfiles"}, Env: &recipe.Env{Vaults: []string{"canary-env"}, Shell: true}}
	sections, err := a.apply(context.Background(), 1, r)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"tunnel create runner-7 --json --port 8123 --private --host-header app.example.test --ttl 168h0m0s",
		"config sync apply --repository dotfiles --json", "config sync apply --repository dotfiles --json --yes", "env hook --install --system"}
	if strings.Join(ran, "\n") != strings.Join(want, "\n") {
		t.Fatalf("ran:\n%s", strings.Join(ran, "\n"))
	}
	for _, s := range []string{"tunnel", "config", "env"} {
		if v, ok := sections[s].(map[string]any); !ok || v["ok"] != true {
			t.Fatalf("section %s = %v", s, sections[s])
		}
	}

	// The recipe's "config" pulls only: the machine file is created so (PLAN F26), and a user's file stays.
	if data, err := os.ReadFile(source); err != nil || !strings.Contains(string(data), `"mode": "pull_only"`) {
		t.Fatalf("machine source %q %v", data, err)
	}
	if err := os.WriteFile(source, []byte("{\"mode\": \"push_only\"}\n"), 0o600); err != nil || ensureRecipeSource(source, recipe.Config{OnConflict: "repository_wins"}) != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(source); string(data) != "{\"mode\": \"push_only\"}\n" {
		t.Fatalf("an existing machine file was replaced: %q", data)
	}

	ran = nil
	// Only the machine-wide ENV is rewritten (vault values change without a new revision).
	if _, err := a.apply(context.Background(), 1, r); err != nil || strings.Join(ran, "\n") != "env hook --install --system" {
		t.Fatalf("re-apply ran %v (%v)", ran, err)
	}

	ran = nil
	r.Tunnels = nil
	if _, err := a.apply(context.Background(), 2, r); err != nil || strings.Join(ran, "\n") != "tunnel delete runner-7 --json\nenv hook --install --system" {
		t.Fatalf("removed tunnel: ran %v (%v)", ran, err)
	}
}

// A changed list of people is the same tunnel, which the server is told about until it answers; a changed address name is
// another one, made when the old one is gone.
func TestRecipeApplyKeepsATunnelWhosePeopleChange(t *testing.T) {
	var ran, linked []string
	refuse := errors.New("not now")
	a := &recipeApplier{statePath: filepath.Join(t.TempDir(), "s.json"), machine: func() string { return "runner-7" },
		run: func(_ context.Context, args ...string) ([]byte, error) {
			if args[0] == "tunnel" {
				ran = append(ran, strings.Join(args, " "))
			}
			return []byte(`{"tunnel":{"id":"tunnel_1","name":"runner-7"}}`), nil
		},
		linkTunnel: func(_ context.Context, id, entry string) error {
			linked = append(linked, id+" "+entry)
			return refuse
		}}
	tunnel := recipe.Tunnel{Target: "3000", Access: "private", Allow: []string{"ana@example.test"}, Subdomain: "my-shop"}
	apply := func() error {
		_, err := a.apply(context.Background(), 1, recipe.Recipe{Tunnels: []recipe.Tunnel{tunnel}})
		return err
	}
	if err := apply(); !errors.Is(err, refuse) {
		t.Fatalf("an unanswered server is no success: %v", err)
	}
	refuse = nil
	tunnel.Allow = []string{"ben@example.test"}
	if err := errors.Join(apply(), apply()); err != nil {
		t.Fatal(err)
	}
	if want := "tunnel create runner-7 --json --port 3000 --private --subdomain my-shop"; strings.Join(ran, "\n") != want {
		t.Fatalf("ran:\n%s", strings.Join(ran, "\n"))
	}
	if want := "tunnel_1 " + tunnel.Key(); len(linked) != 2 || linked[0] != want || linked[1] != want {
		t.Fatalf("told the server %v", linked)
	}
	ran, tunnel.Subdomain = nil, "shop-2"
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	if want := "tunnel delete runner-7 --json\ntunnel create runner-7 --json --port 3000 --private --subdomain shop-2"; strings.Join(ran, "\n") != want {
		t.Fatalf("ran:\n%s", strings.Join(ran, "\n"))
	}
}

// Without "config" the machine stops syncing what the recipe started, and only that; a new conflict rule is applied again.
func TestRecipeApplyFollowsItsConfig(t *testing.T) {
	for name, tc := range map[string]struct{ now, own, want string }{
		"still the recipe's":          {"cfgrepo_1", "", "config unassign m_1 --json"},
		"another one chosen since":    {"cfgrepo_2", "", ""},
		"already stopped by somebody": {"", "", ""},
		"somebody's own settings now": {"cfgrepo_1", `{"mode": "bidirectional"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var ran []string
			source, broken := filepath.Join(t.TempDir(), "config-sync.jsonc"), false
			a := &recipeApplier{statePath: filepath.Join(t.TempDir(), "s.json"), machineID: "m_1", machine: func() string { return "runner-7" }, machineSource: source,
				run: func(_ context.Context, args ...string) ([]byte, error) {
					if args[0] == "config" {
						ran = append(ran, strings.Join(args, " "))
						if broken {
							return nil, errors.New("offline")
						}
					}
					return []byte(`{"ok":true,"data":{"pull_repository_id":"cfgrepo_1"}}`), nil
				},
				configRepository: func(context.Context) (string, error) { return tc.now, nil }}
			apply := func(config *recipe.Config) {
				t.Helper()
				if _, err := a.apply(context.Background(), 1, recipe.Recipe{Config: config}); err != nil {
					t.Fatal(err)
				}
			}
			apply(&recipe.Config{Repository: "dotfiles"})
			broken = true // the rule is written, its apply fails, and the recipe takes it back
			if _, err := a.apply(context.Background(), 1, recipe.Recipe{Config: &recipe.Config{Repository: "dotfiles", OnConflict: "repository_wins"}}); err == nil {
				t.Fatal("a failed apply counts as done")
			}
			broken = false
			apply(&recipe.Config{Repository: "dotfiles"})
			if data, _ := os.ReadFile(source); len(ran) != 3 || strings.Contains(string(data), "repository_wins") {
				t.Fatalf("ran %v, file %s", ran, data)
			}
			apply(&recipe.Config{Repository: "dotfiles", OnConflict: "repository_wins"})
			if data, _ := os.ReadFile(source); len(ran) != 4 || !strings.Contains(string(data), `"on_conflict": "repository_wins"`) {
				t.Fatalf("ran %v, file %s", ran, data)
			}
			if tc.own != "" {
				if err := os.WriteFile(source, []byte(tc.own), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ran = nil
			apply(nil)
			apply(nil)
			if strings.Join(ran, "\n") != tc.want {
				t.Fatalf("ran %v, want %q", ran, tc.want)
			}
			apply(&recipe.Config{Repository: "dotfiles"}) // back without the rule: the old one does not stay
			if data, _ := os.ReadFile(source); strings.Contains(string(data), "repository_wins") || tc.own != "" && string(data) != tc.own {
				t.Fatalf("file %s", data)
			}
		})
	}
}

// The recipe's services are published from the joining machine and its exit-node offer follows the
// recipe; both are ensured once, undone when the recipe drops them, and decoded from the recipe JSON.
func TestRecipeApplyPublishesServicesAndOffersExitNode(t *testing.T) {
	var ran []string
	run := func(_ context.Context, args ...string) ([]byte, error) {
		ran = append(ran, strings.Join(args, " "))
		if args[0] == "service" && args[1] == "publish" {
			return []byte(`{"id":"svc_` + args[6] + `","name":"` + args[6] + `"}`), nil
		}
		return []byte(`{"ok":true,"data":{}}`), nil
	}
	a := &recipeApplier{statePath: filepath.Join(t.TempDir(), "recipe-apply.json"), machine: func() string { return "runner-7" }, run: run}
	var r recipe.Recipe
	if err := json.Unmarshal([]byte(`{"services":[{"target":"192.168.1.20","name":"nas","ports":[22,80]},{"target":"3000","name":"app"}],"exit_node":true}`), &r); err != nil {
		t.Fatal(err)
	}
	sections, err := a.apply(context.Background(), 1, r)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"service", "exit_node"} {
		if v, ok := sections[s].(map[string]any); !ok || v["ok"] != true {
			t.Fatalf("section %s = %v", s, sections[s])
		}
	}
	sort.Strings(ran[:2]) // services come from a map: their order is not promised
	want := "service publish runner-7 192.168.1.20 --json --name nas --ports 22,80\nservice publish runner-7 3000 --json --name app\nexit offer runner-7 --json\nenv hook --install --system"
	if strings.Join(ran, "\n") != want {
		t.Fatalf("ran:\n%s", strings.Join(ran, "\n"))
	}

	ran = nil
	if _, err := a.apply(context.Background(), 1, r); err != nil || len(ran) != 1 || ran[0] != "env hook --install --system" {
		t.Fatalf("re-apply ran %v (%v)", ran, err)
	}

	ran = nil
	r.Services, r.ExitNode = r.Services[:1], false
	if _, err := a.apply(context.Background(), 2, r); err != nil || strings.Join(ran, "\n") != "service unpublish app.runner-7 --json\nexit stop runner-7 --json\nenv hook --install --system" {
		t.Fatalf("dropped blocks: ran %v (%v)", ran, err)
	}
}

// A failing section is reported with pb's reason and fails the step, so it is retried.
func TestRecipeApplyReportsAFailedSection(t *testing.T) {
	run := func(_ context.Context, args ...string) ([]byte, error) {
		return []byte(`{"ok":false,"error":{"message":"tunnel limit reached"}}`), recipeCommandError(args, []byte(`{"ok":false,"error":{"message":"tunnel limit reached"}}`), nil, errors.New("exit status 3"))
	}
	a := &recipeApplier{statePath: filepath.Join(t.TempDir(), "s.json"), run: run}
	sections, err := a.apply(context.Background(), 1, recipe.Recipe{Tunnels: []recipe.Tunnel{{Name: "web", Target: "3000", TTL: "1h"}}})
	v, _ := sections["tunnel"].(map[string]any)
	if err == nil || v["error"] != "pb tunnel create web: tunnel limit reached" {
		t.Fatalf("err=%v sections=%v", err, sections)
	}
	if again, _ := a.apply(context.Background(), 1, recipe.Recipe{Tunnels: []recipe.Tunnel{{Name: "web", Target: "3000", TTL: "1h"}}}); again["tunnel"] == nil {
		t.Fatal("a failed tunnel is tried again")
	}
}

// Tunnels the recipe gives no name are named after the machine, so several also need their port.
func TestRecipeTunnelNamesDoNotCollide(t *testing.T) {
	specs := tunnelSpecs([]recipe.Tunnel{{Target: "3000"}, {Target: "8080"}, {Target: "9000", Name: "dash"}}, "runner-7")
	names := map[string]bool{}
	for _, args := range specs {
		names[args[2]] = true
	}
	if len(names) != 3 || !names["runner-7-3000"] || !names["runner-7-8080"] || !names["dash"] {
		t.Fatalf("names %v", names)
	}
}

// Addresses count like ports: two devices with the same port, a port and a socket all get a name of their own, the same
// in any order.
func TestRecipeTunnelNamesOfAddresses(t *testing.T) {
	tunnels := []recipe.Tunnel{{Target: "192.168.1.10:8080"}, {Target: "https://192.168.1.11:8080"}, {Target: "http://nas.example.test:80"}, {Target: "unix:///run/a.sock"}, {Target: "unix:///run/b.sock"}, {Target: "3000", Name: "runner-7-80"}}
	machine := "runner-7"
	names := recipeTunnelNames(tunnels, machine)
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] || !strings.HasPrefix(name, machine) {
			t.Fatalf("names %v", names)
		}
		seen[name] = true
	}
	slices.Reverse(tunnels)
	again := recipeTunnelNames(tunnels, machine)
	slices.Reverse(again)
	if !slices.Equal(names, again) {
		t.Fatalf("the order changes the names: %v, %v", names, again)
	}
	if long := recipeTunnelNames(tunnels, strings.Repeat("m", 63)); len(long[1]) != 63 {
		t.Fatalf("name %q", long[1])
	}
}

// Who can open a recipe's tunnel is one flag of pb tunnel create; left out, no flag, so the policy's default_access decides.
func TestRecipeTunnelAccess(t *testing.T) {
	for access, want := range map[string]string{"": "", "public": " --public", "team": " --team", "private": " --private"} {
		for _, args := range tunnelSpecs([]recipe.Tunnel{{Target: "192.168.1.10:8080", Access: access}}, "runner-7") {
			if got := strings.Join(args, " "); got != "tunnel create runner-7 --json --from http://192.168.1.10:8080"+want {
				t.Errorf("access %q runs %q", access, got)
			}
		}
	}
}

// After a rotate the running machine takes the recipe's new key sealed to it and keeps reporting its
// own public key, so a later rotate can reach it too (F26: rotate keeps machines working).
func TestRecipeStateTakesARotatedKey(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.json")
	old, _ := recipe.NewToken("")
	f, _ := recipekey.New(old)
	if err := recipekey.Save(config, f); err != nil {
		t.Fatal(err)
	}
	next, _ := recipe.NewToken(old.ID)
	public, _ := f.MachinePublic()
	sealed, _ := recipe.SealRecipeKey(public, old.ID, next.PrivateKey())
	a := &recipeApplier{statePath: filepath.Join(dir, "s.json"), run: func(context.Context, ...string) ([]byte, error) { return nil, nil }}
	var reported []byte
	report := func(_ context.Context, _ int64, _ map[string]any, key []byte) error { reported = key; return nil }
	state := api.RecipeMachineState{Revision: 2, Recipe: []byte(`{"expires":"90d"}`), MachineKey: sealed}
	if err := applyRecipeState(context.Background(), a, config, state, report); err != nil {
		t.Fatal(err)
	}
	saved, _, _ := recipekey.Load(config)
	if !bytes.Equal(saved.PrivateKey, next.PrivateKey()) || !bytes.Equal(reported, public) {
		t.Fatal("the rotated key was not taken or the machine key not reported")
	}
	if err := applyRecipeState(context.Background(), a, filepath.Join(t.TempDir(), "none.json"), state, report); err == nil {
		t.Fatal("a machine without a recipe key file applied a recipe")
	}
}

func TestRecipeStepErrorNamesARejectedRecipeSession(t *testing.T) {
	err := recipeStepError(&api.APIError{Status: http.StatusUnauthorized, Code: "unauthenticated"})
	if !strings.Contains(err.Error(), "recipe session") || strings.Contains(err.Error(), "pb login") && !strings.Contains(err.Error(), "recipe install") || !errors.Is(err, api.ErrUnauthenticated) {
		t.Fatalf("err = %v", err)
	}
	if other := errors.New("x"); recipeStepError(other) != other {
		t.Fatal("other errors pass through")
	}
}

// A recipe tunnel is named like the machine (from the inventory cache), not like its hostname.
func TestRecipeMachineNameComesFromTheInventory(t *testing.T) {
	dir := t.TempDir()
	cache := `[{"id":"machine_2","alias":"other"},{"id":"machine_1","alias":"rcp-mu"}]`
	if err := os.WriteFile(filepath.Join(dir, localdaemon.InventoryCacheFile), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := recipeMachineName(dir, "machine_1"); got != "rcp-mu" {
		t.Fatalf("name = %q", got)
	}
	host, _ := os.Hostname()
	if got := recipeMachineName(t.TempDir(), "machine_1"); got != strings.ToLower(strings.Split(host, ".")[0]) {
		t.Fatalf("fallback = %q", got)
	}
}

// A machine the server no longer accepts (removed, recipe revoked or rotated without it) loses the
// recipe's vault ENV at once: `pb env run` reads the local copy without asking the server (P-21).
// Only the server's final answers count; a transient failure keeps the values, so an outage or a server
// swap never wipes them.
func TestRecipeRefreshRemovesTheEnvOfARejectedMachine(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fetched error
		removed bool
	}{
		{"signed-out", &sessionauth.SignedOutError{Cause: &sessionauth.CredentialFailure{Cause: &api.APIError{Status: http.StatusBadRequest, Code: "invalid_grant"}}}, true},
		{"revoked", &api.APIError{Status: http.StatusNotFound, Code: "not_found"}, true},
		// A bare 401 or an unconfirmed refused refresh is also what a server swap answers: keep the values.
		{"bare-401", &api.APIError{Status: http.StatusUnauthorized, Code: "unauthenticated"}, false},
		{"refresh-refused", &sessionauth.CredentialFailure{Cause: fmt.Errorf("refresh Paperboat session: %w", &api.APIError{Status: http.StatusUnauthorized, Code: "unauthenticated"})}, false},
		{"proxy-404", &api.APIError{Status: http.StatusNotFound}, false},
		{"outage", &api.APIError{Status: http.StatusServiceUnavailable, Code: "unavailable"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			removed := 0
			a := &recipeApplier{statePath: filepath.Join(t.TempDir(), "s.json"), run: func(context.Context, ...string) ([]byte, error) { return nil, nil },
				removeEnv: func() error { removed++; return nil }}
			if err := a.save(recipeApplyState{SystemHook: true}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			fetch := func(context.Context) (api.RecipeMachineState, error) {
				cancel()
				return api.RecipeMachineState{}, tc.fetched
			}
			report := func(context.Context, int64, map[string]any, []byte) error { return nil }
			refreshRecipe(ctx, health.New("test", nil, nil), a, filepath.Join(t.TempDir(), "config.json"), fetch, report, nil)
			if got := removed == 1; got != tc.removed || a.load().SystemHook == tc.removed {
				t.Fatalf("removeEnv ran %d times, SystemHook %v", removed, a.load().SystemHook)
			}
		})
	}
}
