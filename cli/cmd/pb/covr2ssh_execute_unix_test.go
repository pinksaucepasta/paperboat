//go:build !windows

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
)

const covR2SSHIncludeLine = "Include ~/.ssh/paperboat_config # paperboat-managed-ssh-include-v1\n"
const covR2SSHFragment = "Match host *.example.test\n  ProxyCommand pb __ssh-proxy\n"

type covR2SSHFakeSSHResult struct {
	args             []string
	target           string
	certificateReady string
	base             string
}

// covR2SSHInstallFakeSSH puts a recording `ssh` first in PATH and returns the
// file it writes argv and the env entries executeManagedSSH added on each run.
// The executor resolves "ssh" through PATH and runs exactly the environment
// it is handed, so the script uses only shell builtins.
func covR2SSHInstallFakeSSH(t *testing.T, exitCode int) string {
	t.Helper()
	dir := t.TempDir()
	result := filepath.Join(dir, "covr2ssh-result")
	script := "#!/bin/sh\n" +
		"{\n" +
		"for a in \"$@\"; do printf 'ARG:%s\\n' \"$a\"; done\n" +
		"printf 'TARGET:%s\\n' \"${PAPERBOAT_SSH_TARGET-}\"\n" +
		"printf 'CERTREADY:%s\\n' \"${PAPERBOAT_SSH_CERTIFICATE_READY_covr2ssh_machine-}\"\n" +
		"printf 'BASE:%s\\n' \"${COVR2SSH_BASE-}\"\n" +
		"} > '" + result + "'\n" +
		"exit " + strconv.Itoa(exitCode) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return result
}

func covR2SSHReadFakeSSHResult(t *testing.T, path string) covR2SSHFakeSSHResult {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var result covR2SSHFakeSSHResult
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "ARG:"):
			result.args = append(result.args, strings.TrimPrefix(line, "ARG:"))
		case strings.HasPrefix(line, "TARGET:"):
			result.target = strings.TrimPrefix(line, "TARGET:")
		case strings.HasPrefix(line, "CERTREADY:"):
			result.certificateReady = strings.TrimPrefix(line, "CERTREADY:")
		case strings.HasPrefix(line, "BASE:"):
			result.base = strings.TrimPrefix(line, "BASE:")
		}
	}
	return result
}

func covR2SSHAssertSSHNotRun(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ssh ran (result stat err=%v): executeManagedSSH must stop before OpenSSH here", err)
	}
}

// covR2SSHWriteSSHHome installs a .ssh directory under a temp HOME. An empty
// configText or fragment leaves that file absent.
func covR2SSHWriteSSHHome(t *testing.T, configText, fragment string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	sshDir := filepath.Join(home, ".ssh")
	if err := os.Mkdir(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for file, text := range map[string]string{"config": configText, "paperboat_config": fragment} {
		if text != "" {
			if err := os.WriteFile(filepath.Join(sshDir, file), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return home
}

func covR2SSHContext(t *testing.T, configPath string) *command.Context {
	t.Helper()
	set := flag.NewFlagSet("covr2ssh", flag.ContinueOnError)
	set.String("config", configPath, "")
	set.String("server", "", "")
	ctx := command.NewContext(set, strings.NewReader(""))
	ctx.Context = t.Context()
	return ctx
}

func covR2SSHCobraCommand(t *testing.T) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	return cmd
}

// covR2SSHRejectingServer answers every request 500 and counts calls: a test
// that must never reach the server fails on the count, never on real network.
func covR2SSHRejectingServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "covr2ssh_unexpected", "message": "unexpected call"}})
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

func covR2SSHMachine() api.UserMachine {
	return api.UserMachine{
		ID:                     "covr2ssh-machine-id",
		EnvironmentID:          "covr2ssh-environment-id",
		Alias:                  "covr2ssh-machine",
		State:                  "ready",
		WorkspaceRoot:          "/covr2ssh-workspace",
		Platform:               "linux",
		InstallationGeneration: 7,
		SSHUser:                "covr2ssh-os-user",
		SSHPort:                2222,
		SSHHostKeys:            []string{"ssh-ed25519 AAAACovR2SSH"},
	}
}

func covR2SSHTarget() api.ManagedSSHTarget {
	return api.ManagedSSHTarget{MachineID: "covr2ssh-machine-id", MachineGeneration: 7, OSUser: "covr2ssh-os-user", Port: 2222}
}

// Without the managed fragment applied, OpenSSH would connect to whatever
// answers the machine's name instead of Paperboat's proxy: the guard must
// refuse before ssh is started.
func TestCovR2SSHExecuteManagedSSHRefusesWithoutManagedConfiguration(t *testing.T) {
	covR2SSHWriteSSHHome(t, "Host x\n", covR2SSHFragment)
	result := covR2SSHInstallFakeSSH(t, 0)
	destination := managedssh.Destination{AliasDomain: "machines.example.test", Alias: "covr2ssh-machine", Host: "covr2ssh-machine.machines.example.test", Port: 22, User: "covr2ssh-other-user"}

	err := executeManagedSSH(covR2SSHCobraCommand(t), covR2SSHContext(t, ""), nil, covR2SSHMachine(), covR2SSHTarget(), destination, []string{"covr2ssh-remote-command"}, true, []string{"COVR2SSH_BASE=covr2ssh-base-value"})

	var refused commandPreparationFailure
	if !errors.As(err, &refused) || refused.step != prepareSSHConfiguration {
		t.Fatalf("err=%v, want a prepareSSHConfiguration refusal", err)
	}
	covR2SSHAssertSSHNotRun(t, result)
}

// A managed (own-user) destination whose certificate cannot be made ready
// must abort before ssh: OpenSSH would otherwise start with a stale or
// missing certificate and fail with a worse error downstream.
func TestCovR2SSHExecuteManagedSSHAbortsWhenCertificateCannotBeEnsured(t *testing.T) {
	covR2SSHWriteSSHHome(t, covR2SSHIncludeLine, covR2SSHFragment) // no managed identity public key
	result := covR2SSHInstallFakeSSH(t, 0)
	server, calls := covR2SSHRejectingServer(t)
	client := api.New(server.URL, config.Credential{AccessToken: "covr2ssh-token"}, server.Client())
	destination := managedssh.Destination{AliasDomain: "machines.example.test", Alias: "covr2ssh-machine", Host: "covr2ssh-machine.machines.example.test", Port: 2222, User: "covr2ssh-os-user", Managed: true}

	err := executeManagedSSH(covR2SSHCobraCommand(t), covR2SSHContext(t, ""), client, covR2SSHMachine(), covR2SSHTarget(), destination, nil, false, []string{"COVR2SSH_BASE=covr2ssh-base-value"})

	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "managed SSH public key") {
		t.Fatalf("err=%v, want the missing managed public key failure", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("server calls = %d, want 0 (the key read fails before any request)", calls.Load())
	}
	covR2SSHAssertSSHNotRun(t, result)
}

// Unmanaged destination resolved from the daemon snapshot (no client): ssh
// runs with the plain destination arguments, the caller's environment, and
// the parent-target entry the proxy helpers read — but no certificate-ready
// marker, since no certificate was ensured for another user.
func TestCovR2SSHExecuteManagedSSHUnmanagedRunsSSHWithParentTarget(t *testing.T) {
	covR2SSHWriteSSHHome(t, covR2SSHIncludeLine, covR2SSHFragment)
	result := covR2SSHInstallFakeSSH(t, 0)
	destination := managedssh.Destination{AliasDomain: "machines.example.test", Alias: "covr2ssh-machine", Host: "covr2ssh-machine.machines.example.test", Port: 22, User: "covr2ssh-other-user"}

	err := executeManagedSSH(covR2SSHCobraCommand(t), covR2SSHContext(t, ""), nil, covR2SSHMachine(), covR2SSHTarget(), destination, []string{"covr2ssh-remote-command"}, true, []string{"COVR2SSH_BASE=covr2ssh-base-value"})
	if err != nil {
		t.Fatalf("err=%v, want nil (fake ssh exits 0)", err)
	}

	got := covR2SSHReadFakeSSHResult(t, result)
	wantArgs := []string{"covr2ssh-other-user@covr2ssh-machine.machines.example.test", "covr2ssh-remote-command"}
	if !reflect.DeepEqual(got.args, wantArgs) {
		t.Fatalf("ssh argv = %q, want %q", got.args, wantArgs)
	}
	if got.base != "covr2ssh-base-value" {
		t.Fatalf("base env = %q, want the caller's entry passed through", got.base)
	}
	if got.certificateReady != "" {
		t.Fatalf("certificate-ready env = %q, want unset for an unmanaged destination", got.certificateReady)
	}
	var parent sshParentTarget
	if err := json.Unmarshal([]byte(got.target), &parent); err != nil {
		t.Fatalf("parent target env = %q, want JSON: %v", got.target, err)
	}
	wantParent := sshParentTarget{
		Host:          "covr2ssh-machine.machines.example.test",
		Domain:        "machines.example.test",
		MachineID:     "covr2ssh-machine-id",
		EnvironmentID: "covr2ssh-environment-id",
		WorkspaceRoot: "/covr2ssh-workspace",
		Alias:         "covr2ssh-machine",
		Platform:      "linux",
		Generation:    7,
		SSHUser:       "covr2ssh-os-user",
		SSHPort:       2222,
		SSHHostKeys:   []string{"ssh-ed25519 AAAACovR2SSH"},
	}
	if !reflect.DeepEqual(parent, wantParent) {
		t.Fatalf("parent target = %+v, want %+v", parent, wantParent)
	}
}

// Managed destination with a still-valid certificate on file: no issue
// request is made, ssh runs with the managed-key arguments and port, the
// certificate-ready marker tells OpenSSH to skip its own certificate helper,
// no parent target is passed (a client was present), excluded passthrough
// stays excluded, and ssh's exit status propagates typed.
func TestCovR2SSHExecuteManagedSSHRunsSSHWithCertificateReadyEnv(t *testing.T) {
	home := covR2SSHWriteSSHHome(t, covR2SSHIncludeLine, covR2SSHFragment)
	result := covR2SSHInstallFakeSSH(t, 37)
	server, calls := covR2SSHRejectingServer(t)
	client := api.New(server.URL, config.Credential{AccessToken: "covr2ssh-token"}, server.Client())

	_, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := ssh.NewSignerFromKey(caKey)
	if err != nil {
		t.Fatal(err)
	}
	_, clientKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientSigner, err := ssh.NewSignerFromKey(clientKey)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	certificate := &ssh.Certificate{
		Key:             clientSigner.PublicKey(),
		CertType:        ssh.UserCert,
		KeyId:           "paperboat:covr2ssh-user:cls_test:covr2ssh-machine-id",
		ValidPrincipals: []string{"covr2ssh-os-user", "pb:covr2ssh-machine-id"},
		ValidAfter:      uint64(now.Add(-time.Minute).Unix()),
		ValidBefore:     uint64(now.Add(12 * time.Hour).Unix()),
		Permissions:     ssh.Permissions{CriticalOptions: map[string]string{"source-address": wire.CertificateSourceAddress}, Extensions: map[string]string{"permit-pty": ""}},
	}
	if err := certificate.SignCert(rand.Reader, ca); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedssh.ManagedIdentityPublicKeyPath(home), ssh.MarshalAuthorizedKey(clientSigner.PublicKey()), 0o600); err != nil {
		t.Fatal(err)
	}
	certPath := managedssh.ManagedCertificatePath(home, "covr2ssh-machine")
	if err := os.MkdirAll(filepath.Dir(certPath), 0o700); err != nil {
		t.Fatal(err)
	}
	certText := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(certificate))) + "\n"
	if err := os.WriteFile(certPath, []byte(certText), 0o600); err != nil {
		t.Fatal(err)
	}

	root := commandRuntimeTestRoot(t)
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, server.URL)
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", filepath.Join(root, "identity"))

	destination := managedssh.Destination{AliasDomain: "machines.example.test", Alias: "covr2ssh-machine", Host: "covr2ssh-machine.machines.example.test", Port: 2222, User: "covr2ssh-os-user", Managed: true}
	err = executeManagedSSH(covR2SSHCobraCommand(t), covR2SSHContext(t, configPath), client, covR2SSHMachine(), covR2SSHTarget(), destination, []string{"covr2ssh-excluded-command"}, false, []string{"COVR2SSH_BASE=covr2ssh-base-value"})

	var native managedssh.NativeExitError
	if !errors.As(err, &native) || native.Code != 37 {
		t.Fatalf("err=%v, want ssh's exit 37 as NativeExitError", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("server calls = %d, want 0 (the valid certificate on file is reused)", calls.Load())
	}
	got := covR2SSHReadFakeSSHResult(t, result)
	// The fragment here has no group for the machine, as while the daemon has not heard of it yet: pb names the key itself.
	paths, err := hostDependenciesOf(t.Context()).daemonPaths()
	if err != nil {
		t.Fatal(err)
	}
	identity := managedssh.ManagedIdentityArguments(filepath.Join(paths.RuntimeRoot, "paperboat-ssh-agent.sock"), managedssh.ManagedIdentityPublicKeyPath(home), certPath)
	wantArgs := []string{"-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "PreferredAuthentications=publickey", "-o", "PasswordAuthentication=no", "-o", "KbdInteractiveAuthentication=no"}
	wantArgs = append(append(wantArgs, identity...), "-p", "2222", "covr2ssh-os-user@covr2ssh-machine.machines.example.test")
	if !reflect.DeepEqual(got.args, wantArgs) {
		t.Fatalf("ssh argv = %q, want %q", got.args, wantArgs)
	}
	if got.certificateReady != "1" {
		t.Fatalf("certificate-ready env = %q, want 1", got.certificateReady)
	}
	if got.target != "" {
		t.Fatalf("parent target env = %q, want unset when a client is present", got.target)
	}
	if got.base != "covr2ssh-base-value" {
		t.Fatalf("base env = %q, want the caller's entry passed through", got.base)
	}
	after, err := os.ReadFile(certPath)
	if err != nil || string(after) != certText {
		t.Fatalf("certificate file changed: err=%v", err)
	}
}
