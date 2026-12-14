//go:build darwin || linux

package daemoncmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// resolveWriteRefused is a stdout that cannot take the daemon's answer.
type resolveWriteRefused struct{}

func (resolveWriteRefused) Write([]byte) (int, error) { return 0, syscall.EIO }

// signInForResolveTest gives the default CLI config a signed-in profile for the account.
func signInForResolveTest(t *testing.T, accountID string) {
	t.Helper()
	shorttemp.LocalRoot(t)
	dir := shorttemp.Dir(t)
	configPath := filepath.Join(dir, "config.json")
	profileDir := filepath.Join(dir, "credentials")
	server := "https://control.example.test"
	configJSON := `{"server_url":"` + server + `","auth":{"allow_file_fallback":true,"profile_dir":"` + profileDir + `"}}`
	if err := os.WriteFile(configPath, []byte(configJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(config.EnvConfigPath, configPath)
	store := config.ProfileStore{Path: profileDir, Secrets: config.FileSecretStore{Dir: filepath.Join(profileDir, "secrets")}}
	expires := time.Now().Add(time.Hour)
	profile := config.Profile{Issuer: server, CLIClientSessionID: "cls_test", Account: config.Account{ID: accountID}, AccessExpiresAt: expires}
	if err := store.Save(profile, config.Credential{AccessToken: "token", RefreshToken: "refresh", ExpiresAt: expires}); err != nil {
		t.Fatal(err)
	}
}

// Restored from main 15fc66e584 (cli/internal/daemoncmd/service_readiness_unix_test.go): `pb resolve` must fail,
// with the write error kept, when the daemon's real answer cannot reach stdout (a full disk or closed pipe used to
// print nothing and exit 0), and the next resolve works. Guard: rpc_commands.go, the Flush result in rpcResolveCommand
// goes through coordinatorFailure; dropping it makes the first Execute return nil.
func TestResolveCommandOutputFailureAndRecovery(t *testing.T) {
	socket := filepath.Join(shorttemp.Dir(t), "rpc.sock")
	t.Setenv("PAPERBOAT_DAEMON_SOCK", socket)
	signInForResolveTest(t, "user_test")
	listener, err := daemonrpc.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	backend := daemonrpc.NewLiveDaemonBackend("test")
	backend.SetAccount("user_test", "tester@example.test")
	backend.ApplyPeerUpdates([]*daemonrpc.PeerUpdate{{PeerId: "machine", Alias: "office", Approved: true, Online: true, AssignedIp: "127.100.1.2"}}, 1, nil)
	server := daemonrpc.NewServer(backend)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); <-done })

	command := ResolveCommand()
	command.SetContext(t.Context())
	command.SetArgs([]string{"office"})
	command.SetOut(resolveWriteRefused{})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); !errors.Is(err, syscall.EIO) {
		t.Fatalf("resolve lost the stdout failure: %v", err)
	}

	var output bytes.Buffer
	command = ResolveCommand()
	command.SetContext(t.Context())
	command.SetArgs([]string{"office"})
	command.SetOut(&output)
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err != nil || !strings.Contains(output.String(), "127.100.1.2") {
		t.Fatalf("a fresh resolve did not recover: err=%v output=%q", err, output.String())
	}
}
