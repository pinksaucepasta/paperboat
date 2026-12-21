package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"golang.org/x/crypto/ssh"
)

func TestFreshenSSHHostKeys(t *testing.T) {
	public, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	withKeys := api.UserMachine{Alias: "m", SSHHostKeys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))}}
	parsed, err := managedssh.ParseHostPublicKeys(withKeys.SSHHostKeys)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := managedssh.FormatKnownHosts("m.example.test", 22, parsed)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name          string
		start         api.UserMachine
		refreshErr    error
		resolved      api.UserMachine
		wantRefreshes int
		wantResolves  int
		wantKeys      int
		wantNone      bool
		notInventory  bool
		fileHolds     bool // the daemon's known_hosts file already lists the machine's keys
	}{
		{name: "keys known: nothing is asked", start: withKeys, wantKeys: 1},
		{name: "machine added since the last refresh (from the server, keys known): the daemon refreshes its known hosts once", start: withKeys, notInventory: true, wantRefreshes: 1, wantKeys: 1},
		// G-47: just after a daemon restart its snapshot is not ready, so pb ssh resolves on the server; the file
		// OpenSSH reads still lists the machine, and waiting for the starting daemon's refresh cost 5 s of a 10 s budget.
		{name: "from the server, keys already in the daemon's known hosts: nothing is asked", start: withKeys, notInventory: true, fileHolds: true, wantKeys: 1},
		{name: "not in the inventory and no keys: one refresh, named", start: api.UserMachine{Alias: "m"}, notInventory: true, wantRefreshes: 1, wantNone: true},
		{name: "keys published since the last refresh: found by one refresh", start: api.UserMachine{Alias: "m"}, resolved: withKeys, wantRefreshes: 1, wantResolves: 1, wantKeys: 1},
		{name: "still none after the refresh: named", start: api.UserMachine{Alias: "m"}, resolved: api.UserMachine{Alias: "m"}, wantRefreshes: 1, wantResolves: 1, wantNone: true},
		{name: "refresh failed: not resolved again, named", start: api.UserMachine{Alias: "m"}, refreshErr: errors.New("daemon down"), resolved: withKeys, wantRefreshes: 1, wantNone: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refreshes, resolves := 0, 0
			runtime := t.TempDir()
			if tc.fileHolds {
				if err := os.WriteFile(filepath.Join(runtime, localdaemon.ManagedSSHKnownHostsFile), listed, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ctx := withSSHDependencies(t.Context(), func(d *sshDependencies) {
				d.refreshInventory = func(context.Context) error { refreshes++; return tc.refreshErr }
			})
			ctx = withHostDependencies(ctx, func(d *hostDependencies) {
				d.goos = "linux"
				d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{RuntimeRoot: runtime}, nil }
			})
			got, none := freshenSSHHostKeys(ctx, tc.start, []string{"m.example.test"}, 22, !tc.notInventory, func() (api.UserMachine, error) { resolves++; return tc.resolved, nil })
			if refreshes != tc.wantRefreshes || resolves != tc.wantResolves || len(got.SSHHostKeys) != tc.wantKeys || none != tc.wantNone {
				t.Fatalf("refreshes=%d resolves=%d keys=%d none=%v, want %d %d %d %v", refreshes, resolves, len(got.SSHHostKeys), none, tc.wantRefreshes, tc.wantResolves, tc.wantKeys, tc.wantNone)
			}
		})
	}
}

// A machine pb ssh resolves on the server carries the host keys the listing holds; without them the proxy read it
// as having none, waited for a daemon refresh and named keys that were published (G-47, just after a restart).
func TestSSHMachineFromTheServerCarriesItsListedHostKeys(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeAPIData(t, w, map[string]any{"items": []any{map[string]any{
			"id": "machine_1", "alias": "m", "state": "ready", "online": true, "installation_generation": 3,
			"ssh": map[string]any{"os_user": "pb", "port": 22, "target_generation": 3, "host_key_generation": 3, "host_keys": []string{"ssh-ed25519 AAAA"}},
		}}, "pagination": map[string]any{"limit": 200, "offset": 0, "total": 1, "next_offset": nil}})
	}))
	t.Cleanup(server.Close)
	machine, err := resolveSSHMachine(t.Context(), api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client()), "m")
	if err != nil || len(machine.SSHHostKeys) != 1 || machine.SSHHostKeys[0] != "ssh-ed25519 AAAA" {
		t.Fatalf("machine=%+v err=%v, want the listed host key", machine, err)
	}
}
