package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/recoverykey"
	"github.com/spf13/cobra"
)

// covR2SetupRecoveryFixture writes a signed-in profile whose account root seed is planted, and returns the seed.
func covR2SetupRecoveryFixture(t *testing.T) (dir, configPath string, expected []byte) {
	t.Helper()
	dir = t.TempDir()
	isolateCommandCredentialLocation(t, dir)
	t.Setenv("PAPERBOAT_WORKSPACE", "")
	const (
		serverURL = "https://api.example.test"
		accountID = "account_1"
	)
	configPath = filepath.Join(dir, "config.json")
	profileDir := filepath.Join(dir, "credentials")
	configJSON := `{"server_url":` + strconv.Quote(serverURL) + `,"auth":{"allow_file_fallback":true,"profile_dir":` + strconv.Quote(profileDir) + `}}`
	if err := os.WriteFile(configPath, []byte(configJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	store := config.ProfileStore{Path: profileDir, Secrets: config.FileSecretStore{Dir: filepath.Join(profileDir, "secrets")}}
	expires := time.Now().UTC().Add(time.Hour)
	profile := config.Profile{Issuer: serverURL, Account: config.Account{ID: accountID}, CLIClientSessionID: "cls_test", AccessExpiresAt: expires}
	if err := store.Save(profile, config.Credential{AccessToken: "token", RefreshToken: "refresh", ExpiresAt: expires}); err != nil {
		t.Fatal(err)
	}
	keys, err := store.PeerIdentityKeys(serverURL, accountID, "cli_1")
	if err != nil {
		t.Fatal(err)
	}
	expected = append([]byte(nil), keys.RootPrivate.Seed()...)
	clear(keys.RootPrivate)
	clear(keys.QUICPrivate)
	exported, err := store.ExportPeerAccountRootSeed(serverURL, accountID)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(exported)
	if !bytes.Equal(exported, expected) {
		t.Fatal("fixture root seed does not export")
	}
	return dir, configPath, expected
}

func covR2SetupRecoveryCommand(t *testing.T, configPath, output string, jsonOutput bool) (*cobra.Command, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	command := &cobra.Command{Use: "setup"}
	command.Flags().String("config", configPath, "")
	command.Flags().String("server", "", "")
	command.Flags().String("recovery-output", output, "")
	command.Flags().Bool("json", false, "")
	if jsonOutput {
		if err := command.Flags().Set("json", "true"); err != nil {
			t.Fatal(err)
		}
	}
	command.SetContext(context.Background())
	command.SetOut(&out)
	return command, &out
}

func covR2SetupAssertRecoveryFile(t *testing.T, output string, expected []byte) {
	t.Helper()
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := recoverykey.Encode(expected)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != encoded+"\n" {
		t.Fatalf("recovery file content=%q, want the encoded planted seed", data)
	}
	decoded, err := recoverykey.Decode(strings.TrimSuffix(string(data), "\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer clear(decoded)
	if !bytes.Equal(decoded, expected) {
		t.Fatal("decoded recovery key differs from the planted seed")
	}
}

func TestCovR2SetupExportSetupRecoveryKeyWrites0600Once(t *testing.T) {
	dir, configPath, expected := covR2SetupRecoveryFixture(t)
	defer clear(expected)
	output := filepath.Join(dir, "recovery.key")

	command, out := covR2SetupRecoveryCommand(t, configPath, output, false)
	if err := exportSetupRecoveryKey(command); err != nil {
		t.Fatalf("export err=%v, want nil", err)
	}
	if got, want := out.String(), "Recovery key written to "+output+"\n"; got != want {
		t.Fatalf("stdout=%q, want %q", got, want)
	}
	info, err := os.Stat(output)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("recovery file mode=%04o, want 0600", info.Mode().Perm())
	}
	covR2SetupAssertRecoveryFile(t, output, expected)
	before, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}

	second, secondOut := covR2SetupRecoveryCommand(t, configPath, output, false)
	err = exportSetupRecoveryKey(second)
	if err == nil || !strings.Contains(err.Error(), "create recovery-key file") {
		t.Fatalf("second export err=%v, want a create recovery-key file refusal", err)
	}
	if secondOut.Len() != 0 {
		t.Fatalf("second export stdout=%q, want empty", secondOut.String())
	}
	after, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("second export changed the recovery file bytes")
	}
}

func TestCovR2SetupExportSetupRecoveryKeyRefusesRelativePath(t *testing.T) {
	dir, configPath, expected := covR2SetupRecoveryFixture(t)
	defer clear(expected)
	t.Chdir(dir)

	command, out := covR2SetupRecoveryCommand(t, configPath, "recovery.key", false)
	err := exportSetupRecoveryKey(command)
	if err == nil {
		t.Fatal("relative --recovery-output was accepted")
	}
	var misuse usageError
	if !errors.As(err, &misuse) || !errors.Is(err, errUsage) {
		t.Fatalf("err=%v, want a usage error", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "recovery.key")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("relative export left a file behind: stat err=%v", statErr)
	}
	if out.Len() != 0 {
		t.Fatalf("stdout=%q, want empty", out.String())
	}
}

func TestCovR2SetupExportSetupRecoveryKeySuppressesStdoutInJSONMode(t *testing.T) {
	dir, configPath, expected := covR2SetupRecoveryFixture(t)
	defer clear(expected)
	output := filepath.Join(dir, "recovery-json.key")

	command, out := covR2SetupRecoveryCommand(t, configPath, output, true)
	if err := exportSetupRecoveryKey(command); err != nil {
		t.Fatalf("export err=%v, want nil", err)
	}
	if out.Len() != 0 {
		t.Fatalf("stdout=%q, want empty in JSON mode", out.String())
	}
	covR2SetupAssertRecoveryFile(t, output, expected)
}
