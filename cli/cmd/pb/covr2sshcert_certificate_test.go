package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
)

const (
	covR2SSHCertMachineID  = "machine_1"
	covR2SSHCertAlias      = "box"
	covR2SSHCertOSUser     = "alice"
	covR2SSHCertSession    = "cls_test"
	covR2SSHCertGeneration = 7
)

func covR2SSHCertMachine() api.UserMachine {
	return api.UserMachine{ID: covR2SSHCertMachineID, Alias: covR2SSHCertAlias, InstallationGeneration: int64(covR2SSHCertGeneration)}
}

func covR2SSHCertTarget() api.ManagedSSHTarget {
	return api.ManagedSSHTarget{MachineID: covR2SSHCertMachineID, MachineGeneration: covR2SSHCertGeneration, OSUser: covR2SSHCertOSUser, Port: 2222}
}

// covR2SSHCertWriteConfig writes a config with a file-fallback profile dir and,
// when saveProfile is set, a saved profile carrying sessionID (possibly empty).
func covR2SSHCertWriteConfig(t *testing.T, root, configPath, serverURL string, saveProfile bool, sessionID string) {
	t.Helper()
	isolateCommandCredentialLocation(t, root)
	profileDir := filepath.Join(root, "credentials")
	configJSON := `{"server_url":` + quote(serverURL) + `,"auth":{"allow_file_fallback":true,"profile_dir":` + quote(profileDir) + `},"connect":{"ready_timeout_seconds":30,"poll_interval_seconds":1,"dial_retries":0}}`
	if err := os.WriteFile(configPath, []byte(configJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if !saveProfile {
		return
	}
	store := config.ProfileStore{Path: profileDir, Secrets: config.FileSecretStore{Dir: filepath.Join(profileDir, "secrets")}}
	expires := time.Now().Add(time.Hour)
	if err := store.Save(config.Profile{Issuer: serverURL, CLIClientSessionID: sessionID, AccessExpiresAt: expires}, config.Credential{AccessToken: "token", RefreshToken: "refresh", ExpiresAt: expires}); err != nil {
		t.Fatal(err)
	}
}

// covR2SSHCertContext builds a command context whose buildDeps constructs its
// local client against a socket no daemon serves (construction only).
func covR2SSHCertContext(t *testing.T, configPath, root string) *command.Context {
	t.Helper()
	socket := commandTestSocket(t, root)
	set := flag.NewFlagSet("covr2sshcert", flag.ContinueOnError)
	set.String("config", configPath, "")
	set.String("server", "", "")
	ctx := command.NewContext(set, strings.NewReader(""))
	ctx.Context = withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{SocketPath: socket}, nil }
	})
	return ctx
}

// covR2SSHCertHome points HOME (and USERPROFILE, for Windows) at a temp dir and,
// when publicKey is non-nil, installs it as the managed identity public key.
func covR2SSHCertHome(t *testing.T, publicKey []byte) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if publicKey == nil {
		return home
	}
	path := managedssh.ManagedIdentityPublicKeyPath(home)
	if path == "" {
		t.Fatal("managed identity public key path is empty for a temp home")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, publicKey, 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func covR2SSHCertSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// covR2SSHCertMint signs pub for this group's machine/session/os-user as the
// server does: key ID paperboat:<user>:<session>:<machine>, principals the OS
// user and pb:<machine>, loopback source-address, valid for 12h from a minute ago.
func covR2SSHCertMint(t *testing.T, ca ssh.Signer, pub ssh.PublicKey) string {
	t.Helper()
	now := time.Now()
	certificate := &ssh.Certificate{
		Key:             pub,
		CertType:        ssh.UserCert,
		KeyId:           "paperboat:user_1:" + covR2SSHCertSession + ":" + covR2SSHCertMachineID,
		ValidPrincipals: []string{covR2SSHCertOSUser, "pb:" + covR2SSHCertMachineID},
		ValidAfter:      uint64(now.Add(-time.Minute).Unix()),
		ValidBefore:     uint64(now.Add(12 * time.Hour).Unix()),
		Permissions:     ssh.Permissions{CriticalOptions: map[string]string{"source-address": wire.CertificateSourceAddress}, Extensions: map[string]string{"permit-pty": ""}},
	}
	if err := certificate.SignCert(rand.Reader, ca); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(certificate)))
}

func covR2SSHCertUsedPath(home string) string {
	return strings.TrimSuffix(managedssh.ManagedCertificatePath(home, covR2SSHCertAlias), "-cert.pub") + "-used"
}

// actionSSHCertificate always returns nil (so OpenSSH proceeds) and, on any
// failure, prints pb's explanation naming the host. First with a host outside
// the configured domain, then with a known machine whose managed public key is
// missing (hence the rerun-`pb login` advice must reach stderr).
func TestCovR2SSHCertActionSSHCertificateFailsOpenWithExplanation(t *testing.T) {
	var stderr bytes.Buffer
	cmd := &cobra.Command{Use: "__ssh-certificate"}
	cmd.Flags().String("host", "box.wrong.test", "")
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&stderr)
	cmd.SetContext(withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.warmSnapshot = func(context.Context) (localapi.Snapshot, error) {
			return localapi.Snapshot{SSHDomain: "machines.example.test", SSHEndings: []string{"box.test", "machines.example.test"}}, nil
		}
	}))
	if err := actionSSHCertificate(cmd, nil); err != nil {
		t.Fatalf("actionSSHCertificate err=%v, want nil so OpenSSH proceeds", err)
	}
	if want := "pb: could not get an SSH certificate for box.wrong.test:"; !strings.Contains(stderr.String(), want) {
		t.Fatalf("stderr=%q, want it to contain %q", stderr.String(), want)
	}

	root := commandRuntimeTestRoot(t)
	covR2SSHCertHome(t, nil)
	configPath := filepath.Join(root, "config.json")
	covR2SSHCertWriteConfig(t, root, configPath, "https://api.example.test", true, covR2SSHCertSession)
	socket := commandTestSocket(t, root)
	snapshot := localapi.Snapshot{SSHDomain: "machines.example.test", SSHEndings: []string{"box.test", "machines.example.test"}, Machines: []localapi.MachineStatus{{ID: covR2SSHCertMachineID, Alias: covR2SSHCertAlias, Eligible: true, RuntimeState: "ready", Generation: covR2SSHCertGeneration, SSHUser: covR2SSHCertOSUser, SSHPort: 2222}}}
	var stderr2 bytes.Buffer
	cmd2 := &cobra.Command{Use: "__ssh-certificate"}
	cmd2.Flags().String("host", "box.box.test", "")
	cmd2.Flags().String("config", configPath, "")
	cmd2.Flags().String("server", "", "")
	cmd2.SetOut(&bytes.Buffer{})
	cmd2.SetErr(&stderr2)
	cmd2.SetContext(withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{SocketPath: socket}, nil }
		d.warmSnapshot = func(context.Context) (localapi.Snapshot, error) { return snapshot, nil }
	}))
	if err := actionSSHCertificate(cmd2, nil); err != nil {
		t.Fatalf("actionSSHCertificate err=%v, want nil so OpenSSH proceeds", err)
	}
	if want := "pb: could not get an SSH certificate for box.machines.example.test:"; !strings.Contains(stderr2.String(), want) {
		t.Fatalf("stderr=%q, want it to contain %q", stderr2.String(), want)
	}
	if !strings.Contains(stderr2.String(), "rerun `pb login`") {
		t.Fatalf("stderr=%q, want the missing-public-key advice to name rerunning `pb login`", stderr2.String())
	}
}

// Without this computer's managed public key, ensureSSHCertificate refuses
// before any session or server work, naming the rerun-`pb login` remedy, and
// records neither a certificate nor a use.
func TestCovR2SSHCertEnsureSSHCertificateMissingPublicKeyRefusesWithLoginAdvice(t *testing.T) {
	root := commandRuntimeTestRoot(t)
	home := covR2SSHCertHome(t, nil)
	configPath := filepath.Join(root, "config.json")
	covR2SSHCertWriteConfig(t, root, configPath, "https://api.example.test", false, "")
	ctx := covR2SSHCertContext(t, configPath, root)

	got, err := ensureSSHCertificate(ctx, nil, covR2SSHCertMachine(), covR2SSHCertTarget())
	if err == nil {
		t.Fatal("ensureSSHCertificate succeeded without a managed public key")
	}
	if len(got) != 0 {
		t.Fatalf("certificate=%q, want none when the public key is missing", got)
	}
	if !strings.Contains(err.Error(), "read this computer's managed SSH public key") || !strings.Contains(err.Error(), "rerun `pb login`") {
		t.Fatalf("err=%v, want the managed-public-key failure with rerun-`pb login` advice", err)
	}
	if _, statErr := os.Stat(managedssh.ManagedCertificatePath(home, covR2SSHCertAlias)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("certificate file stat err=%v, want it absent", statErr)
	}
	if _, statErr := os.Stat(covR2SSHCertUsedPath(home)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("used marker stat err=%v, want it absent", statErr)
	}
}

// A signed-in profile with an empty CLI session is refused as signed out
// (config.ErrNoCredentials) before any certificate is requested from the server.
func TestCovR2SSHCertEnsureSSHCertificateEmptySessionRefusesBeforeIssuing(t *testing.T) {
	root := commandRuntimeTestRoot(t)
	clientSigner := covR2SSHCertSigner(t)
	home := covR2SSHCertHome(t, ssh.MarshalAuthorizedKey(clientSigner.PublicKey()))

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"covr2sshcert_unexpected","message":"issue must not be called"}}`))
	}))
	defer server.Close()

	configPath := filepath.Join(root, "config.json")
	covR2SSHCertWriteConfig(t, root, configPath, server.URL, true, "")
	client := api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	ctx := covR2SSHCertContext(t, configPath, root)

	got, err := ensureSSHCertificate(ctx, client, covR2SSHCertMachine(), covR2SSHCertTarget())
	if !errors.Is(err, config.ErrNoCredentials) {
		t.Fatalf("err=%v, want config.ErrNoCredentials for an empty CLI session", err)
	}
	if len(got) != 0 {
		t.Fatalf("certificate=%q, want none for a signed-out session", got)
	}
	if calls.Load() != 0 {
		t.Fatalf("server calls=%d, want 0 (the session refusal precedes any issue request)", calls.Load())
	}
	if _, statErr := os.Stat(managedssh.ManagedCertificatePath(home, covR2SSHCertAlias)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("certificate file stat err=%v, want it absent", statErr)
	}
	if _, statErr := os.Stat(covR2SSHCertUsedPath(home)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("used marker stat err=%v, want it absent", statErr)
	}
}

// The happy path issues exactly one certificate request carrying the target
// generation and the managed public key from disk, returns and stores the
// issued certificate (with a trailing newline), marks it used, and reuses the
// fresh certificate on a second call without asking the server again.
func TestCovR2SSHCertEnsureSSHCertificateIssuesAndMarksUsed(t *testing.T) {
	root := commandRuntimeTestRoot(t)
	clientSigner := covR2SSHCertSigner(t)
	publicKey := ssh.MarshalAuthorizedKey(clientSigner.PublicKey())
	home := covR2SSHCertHome(t, publicKey)
	certText := covR2SSHCertMint(t, covR2SSHCertSigner(t), clientSigner.PublicKey())

	var mu sync.Mutex
	var calls int
	var gotMethod, gotPath, gotPublicKey string
	var gotGeneration uint64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MachineGeneration uint64 `json:"machine_generation"`
			PublicKey         string `json:"public_key"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		calls++
		gotMethod, gotPath, gotGeneration, gotPublicKey = r.Method, r.URL.Path, body.MachineGeneration, body.PublicKey
		mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/v1/machines/"+covR2SSHCertMachineID+"/ssh-certificate" {
			http.NotFound(w, r)
			return
		}
		writeAPIData(t, w, api.ManagedSSHCertificate{Type: "ssh_user_certificate", Version: 1, MachineID: covR2SSHCertMachineID, MachineGeneration: covR2SSHCertGeneration, OSUser: covR2SSHCertOSUser, Certificate: certText, ValidBefore: "2030-01-01T00:00:00Z"})
	}))
	defer server.Close()

	configPath := filepath.Join(root, "config.json")
	covR2SSHCertWriteConfig(t, root, configPath, server.URL, true, covR2SSHCertSession)
	client := api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	ctx := covR2SSHCertContext(t, configPath, root)

	got, err := ensureSSHCertificate(ctx, client, covR2SSHCertMachine(), covR2SSHCertTarget())
	if err != nil {
		t.Fatalf("ensureSSHCertificate err=%v", err)
	}
	if string(got) != certText+"\n" {
		t.Fatalf("certificate=%q, want the issued certificate plus a newline %q", got, certText+"\n")
	}

	mu.Lock()
	recordedCalls, recordedMethod, recordedPath, recordedGeneration, recordedPublicKey := calls, gotMethod, gotPath, gotGeneration, gotPublicKey
	mu.Unlock()
	if recordedCalls != 1 || recordedMethod != http.MethodPost || recordedPath != "/v1/machines/"+covR2SSHCertMachineID+"/ssh-certificate" || recordedGeneration != covR2SSHCertGeneration || recordedPublicKey != strings.TrimSpace(string(publicKey)) {
		t.Fatalf("issue request calls=%d method=%q path=%q generation=%d public_key=%q, want one POST for machine/generation with the managed public key from disk",
			recordedCalls, recordedMethod, recordedPath, recordedGeneration, recordedPublicKey)
	}

	certPath := managedssh.ManagedCertificatePath(home, covR2SSHCertAlias)
	onDisk, err := os.ReadFile(certPath)
	if err != nil || string(onDisk) != string(got) {
		t.Fatalf("certificate file err=%v content=%q, want the returned certificate", err, onDisk)
	}
	if _, err := os.Stat(covR2SSHCertUsedPath(home)); err != nil {
		t.Fatalf("used marker err=%v, want MarkCertificateUsed to have recorded the use", err)
	}
	if recent := managedssh.RecentlyUsedCertificates(home, time.Now().Add(-time.Minute)); len(recent) != 1 || recent[0] != covR2SSHCertAlias {
		t.Fatalf("recently used=%v, want [%s]", recent, covR2SSHCertAlias)
	}

	again, err := ensureSSHCertificate(ctx, client, covR2SSHCertMachine(), covR2SSHCertTarget())
	if err != nil || string(again) != string(got) {
		t.Fatalf("second ensure err=%v same=%v, want the fresh certificate reused", err, string(again) == string(got))
	}
	mu.Lock()
	recordedCalls = calls
	mu.Unlock()
	if recordedCalls != 1 {
		t.Fatalf("server calls=%d after the second ensure, want 1 (the fresh certificate is reused)", recordedCalls)
	}
}

// currentCLISession returns the saved CLI session, and refuses an empty
// session or a missing profile as signed out (config.ErrNoCredentials) rather
// than letting a sessionless sign-in surface as a certificate mismatch.
func TestCovR2SSHCertCurrentCLISession(t *testing.T) {
	t.Run("saved session is returned", func(t *testing.T) {
		root := commandRuntimeTestRoot(t)
		configPath := filepath.Join(root, "config.json")
		covR2SSHCertWriteConfig(t, root, configPath, "https://api.example.test", true, covR2SSHCertSession)
		got, err := currentCLISession(covR2SSHCertContext(t, configPath, root))
		if err != nil || got != covR2SSHCertSession {
			t.Fatalf("session=%q err=%v, want %q", got, err, covR2SSHCertSession)
		}
	})
	t.Run("empty session refuses as signed out", func(t *testing.T) {
		root := commandRuntimeTestRoot(t)
		configPath := filepath.Join(root, "config.json")
		covR2SSHCertWriteConfig(t, root, configPath, "https://api.example.test", true, "")
		got, err := currentCLISession(covR2SSHCertContext(t, configPath, root))
		if !errors.Is(err, config.ErrNoCredentials) || got != "" {
			t.Fatalf("session=%q err=%v, want empty and config.ErrNoCredentials", got, err)
		}
	})
	t.Run("no profile refuses as signed out", func(t *testing.T) {
		root := commandRuntimeTestRoot(t)
		configPath := filepath.Join(root, "config.json")
		covR2SSHCertWriteConfig(t, root, configPath, "https://api.example.test", false, "")
		got, err := currentCLISession(covR2SSHCertContext(t, configPath, root))
		if !errors.Is(err, config.ErrNoCredentials) || got != "" {
			t.Fatalf("session=%q err=%v, want empty and config.ErrNoCredentials", got, err)
		}
	})
}
