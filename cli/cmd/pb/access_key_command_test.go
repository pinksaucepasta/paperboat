package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/spf13/cobra"
)

func TestTunnelAccessKeyCommands(t *testing.T) {
	const at = "2026-12-23T09:00:00Z"
	secret := "pbk_" + strings.Repeat("a", 43)
	tunnel := validCommandTunnel()
	tunnel.ID, tunnel.StableEndpoint = "tun_1", "https://web.example.test"
	var writes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		answer := func(value any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": value}) }
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/tunnels/tun_1":
			w.Header().Set("ETag", tunnel.ETag)
			answer(tunnel)
		case "GET /v1/tunnels/tun_1/access-keys":
			answer(map[string]any{"items": []map[string]any{{"id": "accesskey_1", "name": "deploy hook", "created_at": at}, {"id": "accesskey_2", "name": "old", "created_at": at, "last_used_at": at, "stopped": true}}})
		case "POST /v1/tunnels/tun_1/access-keys":
			var in struct{ Name string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			writes = append(writes, "create "+in.Name)
			w.WriteHeader(http.StatusCreated)
			answer(map[string]any{"id": "accesskey_3", "name": in.Name, "created_at": at, "secret": secret})
		case "DELETE /v1/tunnels/tun_1/access-keys/accesskey_1":
			writes = append(writes, "delete")
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	ctx := withTunnelDependencies(t.Context(), func(deps *tunnelDependencies) {
		deps.client = func(*cobra.Command) (*api.Client, error) {
			return api.New(server.URL, config.Credential{AccessToken: "client-session"}, server.Client()), nil
		}
		deps.resolve = func(context.Context, *api.Client, string) (string, error) { return "tun_1", nil }
	})
	run := func(args ...string) (string, error) {
		command := accessKeyCommand("tunnel")
		var out bytes.Buffer
		command.SetOut(&out)
		command.SetErr(&out)
		command.SetIn(strings.NewReader(""))
		command.SetArgs(args)
		command.SetContext(ctx)
		err := command.Execute()
		return out.String(), err
	}
	if out, err := run("list", "web"); err != nil || !strings.Contains(out, "deploy hook\tnever used") || !strings.Contains(out, "old\tstopped") {
		t.Fatalf("list: %q %v", out, err)
	}
	link := "https://web.example.test/?paperboat-access-token=" + secret
	if out, err := run("create", "web", "ci / nightly"); err != nil || !strings.Contains(out, "curl -H 'Paperboat-Access-Token: "+secret+"' https://web.example.test\n") || !strings.Contains(out, link) || strings.Join(writes, ",") != "create ci / nightly" {
		t.Fatalf("create: %q %v %v", out, err, writes)
	}
	var created struct {
		Secret     string
		WebhookURL string `json:"webhook_url"`
	}
	if out, err := run("create", "web", "again", "--json"); err != nil || json.Unmarshal([]byte(out), &created) != nil || created.Secret != secret || created.WebhookURL != link {
		t.Fatalf("create --json: %q %v", out, err)
	}
	writes = nil
	if _, err := run("delete", "web", "nope", "--yes"); err == nil || len(writes) != 0 {
		t.Fatalf("deleted a key that does not exist: %v %v", err, writes)
	}
	if _, err := run("delete", "web", "deploy hook"); err == nil || len(writes) != 0 {
		t.Fatalf("deleted without asking: %v %v", err, writes)
	}
	if out, err := run("delete", "web", "deploy hook", "--yes"); err != nil || strings.Join(writes, ",") != "delete" {
		t.Fatalf("delete: %q %v %v", out, err, writes)
	}
}
