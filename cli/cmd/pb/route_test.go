package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/spf13/cobra"
)

// Every server call that builds its own client in cmd/pb (sign-in, the update-policy check, the client-caps
// refresh) sends Paperboat-Route when PAPERBOAT_ROUTE is set and none when it is not.
func TestOwnClientsSendTheRouteHeader(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get(httptransport.RouteHeader))
		http.NotFound(w, r)
	}))
	defer server.Close()
	updatePolicyClient := func() *http.Client {
		var client *http.Client
		ctx := withUpdatePolicyDependencies(t.Context(), func(d *updatePolicyDependencies) {
			d.distribution = "official"
			d.cachePath = func(string, string) string { return filepath.Join(t.TempDir(), "policy.json") }
			d.version = func() string { return "2026.10.08.1" }
			d.fetch = func(_ context.Context, _ string, c *http.Client) (api.UpdatePolicy, error) {
				client = c
				return api.UpdatePolicy{}, nil
			}
		})
		command := &cobra.Command{Use: "pb"}
		command.SetContext(ctx)
		command.Flags().String("config", filepath.Join(t.TempDir(), "config.json"), "")
		command.Flags().String("server", "https://example.invalid", "")
		command.Flags().Bool("json", false, "")
		command.SetErr(&bytes.Buffer{})
		if err := checkCLIUpdatePolicy(command); err != nil || client == nil {
			t.Fatalf("update policy check: client %v, %v", client, err)
		}
		return client
	}
	get := func(client *http.Client) error {
		response, err := client.Get(server.URL)
		if err == nil {
			response.Body.Close()
		}
		return err
	}
	calls := map[string]func() error{
		"sign-in":       func() error { return get(newLoginHTTPClient()) },
		"update policy": func() error { return get(updatePolicyClient()) },
		"client caps": func() error {
			_ = refreshClientCaps(t.Context(), server.URL, filepath.Join(t.TempDir(), "caps.json"))
			return nil
		},
	}
	for name, call := range calls {
		for _, want := range []string{"", "next"} {
			t.Setenv(httptransport.RouteEnv, want)
			before := len(seen)
			if err := call(); err != nil || len(seen) != before+1 || seen[before] != want {
				t.Fatalf("%s with %s=%q: seen %v, %v", name, httptransport.RouteEnv, want, seen[before:], err)
			}
		}
	}
}

// `pb config set route next` stores it, `default` clears it, a malformed name is refused with nothing stored, and
// `pb status` says so when a route is in force.
func TestConfigSetRouteAndStatusLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	var told []string // what the Paperboat service was asked to store
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		if request.Op != adminapi.OpSetRoute {
			t.Fatalf("unexpected admin operation %q", request.Op)
		}
		told = append(told, string(request.Args))
		return adminapi.Response{}, nil
	}
	set := func(value string) error {
		root := newRootCommand()
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		root.SetArgs([]string{"--config", path, "config", "set", "route", value})
		return root.ExecuteContext(t.Context())
	}
	stored := func() string {
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Route
	}
	if err := set("next"); err != nil || stored() != "next" {
		t.Fatalf("set next: stored %q, %v", stored(), err)
	}
	if err := set("Next!"); err == nil || stored() != "next" {
		t.Fatalf("a malformed route was accepted: stored %q, %v", stored(), err)
	}
	if err := set("default"); err != nil || stored() != "" {
		t.Fatalf("default: stored %q, %v", stored(), err)
	}
	if len(told) != 2 || told[0] != `{"route":"next"}` || told[1] != `{"route":""}` {
		t.Fatalf("the service was told %v, want next then cleared (and nothing for the refused name)", told)
	}
	adminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{}, adminapi.ErrUnavailable
	}
	if err := set("next"); err == nil || !strings.Contains(err.Error(), "run this command again") || stored() != "next" {
		t.Fatalf("a service that is not running: stored %q, error %v", stored(), err)
	}

	t.Setenv(httptransport.RouteEnv, "")
	persisted := ""
	httptransport.SetRouteSource(func() string { return persisted })
	t.Cleanup(func() { httptransport.SetRouteSource(func() string { return "" }) })
	if line := routeLine(); line != "" {
		t.Fatalf("no route: line %q", line)
	}
	persisted = "next"
	if line := routeLine(); !strings.HasPrefix(line, "Route: next (pb config set route") {
		t.Fatalf("persisted route: line %q", line)
	}
	t.Setenv(httptransport.RouteEnv, "canary")
	if line := routeLine(); line != "Route: canary (set by PAPERBOAT_ROUTE)" {
		t.Fatalf("environment route: line %q", line)
	}
	var out bytes.Buffer
	if err := writeStatusJSON(&out, localapi.Snapshot{Schema: localapi.SnapshotSchemaV1}, nil); err != nil || !strings.Contains(out.String(), `"route":"canary"`) {
		t.Fatalf("status json: %s, %v", out.String(), err)
	}
}

// A root process takes the persisted route from root/route and never reads the login user's config (paperboatd never
// reads user/); every other process reads the config.
func TestRouteSourceByPrivilege(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	t.Setenv(config.EnvConfigPath, "")
	if err := os.MkdirAll(statedir.ConfigDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(statedir.ConfigDir(), "config.json"), []byte(`{"route":"next"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := routeSource(true)(); got != "" {
		t.Fatalf("root with no root/route read %q (the user's config?)", got)
	}
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statedir.RouteFile(), []byte("canary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := routeSource(true)(); got != "canary" {
		t.Fatalf("root route %q, want canary", got)
	}
	if got := routeSource(false)(); got != "next" {
		t.Fatalf("login user route %q, want the config's next", got)
	}
}
