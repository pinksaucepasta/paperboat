package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile/atomicfiletest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmentmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/spf13/cobra"
)

func writeVaultInputFile(t *testing.T, value []byte, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(shorttemp.Dir(t), "secret-input")
	if mode.Perm() == 0o600 { // the private shape; other modes build the files the command must refuse
		atomicfiletest.WriteOwnerOnly(t, path, value)
		return path
	}
	if err := os.WriteFile(path, value, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode.Perm()); err != nil {
		t.Fatal(err)
	}
	return path
}

func decodeVaultJSON(t *testing.T, output string) map[string]any {
	t.Helper()
	var envelope map[string]any
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("invalid JSON output %q: %v", output, err)
	}
	if envelope["schema_version"] != cliJSONSchemaVersion || envelope["ok"] != true {
		t.Fatalf("unexpected JSON envelope %#v", envelope)
	}
	data, ok := envelope["data"].(map[string]any)
	if !ok {
		t.Fatalf("JSON data=%#v", envelope["data"])
	}
	return data
}

func TestVaultJSONInitUsesPasswordStdinWithoutPromptOrSecretOutput(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	ctx := installPasswordVaultCommandDependencies(t, fixture.manager, map[string][][]byte{})
	password := []byte("json stdin password")
	stdout, stderr, err := executePasswordVaultCommand(t, ctx, "init", "--json", "--password-stdin")
	if err == nil {
		t.Fatal("missing stdin password unexpectedly succeeded")
	}
	if !strings.Contains(err.Error(), "the environment password cannot be empty") {
		t.Fatalf("missing stdin password error=%v", err)
	}
	if strings.Contains(stdout, string(password)) || strings.Contains(stderr, string(password)) {
		t.Fatalf("missing input leaked password: stdout=%q stderr=%q", stdout, stderr)
	}

	root := environmentVariablesCobraCommand()
	root.SetArgs([]string{"init", "--json", "--password-stdin"})
	root.SetIn(bytes.NewReader(password))
	var output, errorOutput bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&errorOutput)
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	data := decodeVaultJSON(t, output.String())
	if data["action"] != "init" || data["completed"] != true || strings.Contains(output.String(), string(password)) || errorOutput.Len() != 0 {
		t.Fatalf("init JSON data=%#v output=%q stderr=%q", data, output.String(), errorOutput.String())
	}
	// A second time: it says what to do, and leaves no recovery file whose code opens nothing.
	recovery := filepath.Join(t.TempDir(), "recovery")
	_, _, err = executePasswordVaultCommand(t, ctx, "init", "--json", "--password-file", writeVaultInputFile(t, password, 0o600), "--recovery-file", recovery)
	if err == nil || !strings.Contains(err.Error(), "set up already") || !strings.Contains(err.Error(), "pb env unlock") {
		t.Fatalf("init of a set up account: %v", err)
	}
	if _, err := os.Lstat(recovery); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the recovery file stayed: %v", err)
	}
}

func TestVaultPasswordFilePreservesRawBytesAcrossInitAndUnlock(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	ctx := installPasswordVaultCommandDependencies(t, fixture.manager, map[string][][]byte{})
	password := []byte("  raw password with newline\n")
	path := writeVaultInputFile(t, password, 0o600)
	stdout, stderr, err := executePasswordVaultCommand(t, ctx, "init", "--json", "--password-file", path)
	if err != nil || stderr != "" {
		t.Fatalf("init stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if _, _, err := executePasswordVaultCommand(t, ctx, "lock", "--json"); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err = executePasswordVaultCommand(t, ctx, "unlock", "--json", "--password-file", path)
	if err != nil || stderr != "" {
		t.Fatalf("unlock stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	data := decodeVaultJSON(t, stdout)
	if data["action"] != "unlock" || data["unlocked"] != true || strings.Contains(stdout, string(password)) {
		t.Fatalf("unlock JSON data=%#v output=%q", data, stdout)
	}
}

func TestVaultJSONRejectsMissingPasswordBeforeManagerLookup(t *testing.T) {
	called := false
	ctx := withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.passwordVault = func(*cobra.Command) (_ environmentmanager.PasswordVault, err error) {
			called = true
			return environmentmanager.PasswordVault{}, errors.New("manager must not be called")
		}
	})
	_, _, err := executePasswordVaultCommand(t, ctx, "init", "--json")
	if err == nil || !strings.Contains(err.Error(), "--json requires --password-file or --password-stdin") {
		t.Fatalf("missing password error=%v", err)
	}
	if called {
		t.Fatal("missing JSON password reached manager lookup")
	}
}

func TestVaultPasswordInputRejectsUnsafeFilesAndConflictingSources(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	called := false
	ctx := withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.passwordVault = func(*cobra.Command) (environmentmanager.PasswordVault, error) {
			called = true
			return fixture.manager, nil
		}
	})
	unsafe := writeVaultInputFile(t, []byte("password"), 0o644)
	_, _, err := executePasswordVaultCommand(t, ctx, "init", "--json", "--password-file", unsafe)
	if err == nil || !strings.Contains(err.Error(), "owner-only") || called {
		t.Fatalf("unsafe password file err=%v manager_called=%t", err, called)
	}
	missing := filepath.Join(shorttemp.Dir(t), "missing-password")
	_, _, err = executePasswordVaultCommand(t, ctx, "init", "--json", "--password-file", missing)
	if err == nil || !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), missing) || called {
		t.Fatalf("missing password file lost its private cause or exposed its path: err=%v manager_called=%t", err, called)
	}
	called = false
	tooLarge := writeVaultInputFile(t, bytes.Repeat([]byte{'x'}, vaultSecretMaximumBytes+1), 0o600)
	_, _, err = executePasswordVaultCommand(t, ctx, "init", "--json", "--password-file", tooLarge)
	if err == nil || !strings.Contains(err.Error(), "1024") || called {
		t.Fatalf("oversized password file err=%v manager_called=%t", err, called)
	}
	called = false
	_, _, err = executePasswordVaultCommand(t, ctx, "init", "--json", "--password-file", unsafe, "--password-stdin")
	if err == nil || !strings.Contains(err.Error(), "choose --password-file or --password-stdin") || called {
		t.Fatalf("conflicting password sources err=%v manager_called=%t", err, called)
	}
}

func TestVaultRecoveryInputReadFailureRetainsCauseWithoutPath(t *testing.T) {
	missing := filepath.Join(shorttemp.Dir(t), "missing-recovery-code")
	replacement := filepath.Join(shorttemp.Dir(t), "replacement-code")
	_, _, err := executePasswordVaultCommand(t, t.Context(), "recover", "--json", "--recovery-input-file", missing, "--password-stdin", "--recovery-file", replacement)
	if err == nil || !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), missing) {
		t.Fatalf("missing recovery input lost its private cause or exposed its path: %v", err)
	}
	if _, statErr := os.Lstat(replacement); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("missing recovery input wrote replacement output: %v", statErr)
	}
	privateCause := errors.New("PRIVATE_PASSWORD_READER_FAILURE")
	secret, readErr := readBoundedVaultSecret(environmentVariableErrorReader{cause: privateCause})
	if secret != nil || !errors.Is(readErr, privateCause) || strings.Contains(readErr.Error(), "PRIVATE_PASSWORD_READER_FAILURE") {
		t.Fatalf("password read failure lost its private cause or exposed its details: %v", readErr)
	}
}

func TestVaultJSONRecoverReadsSeparateRecoveryInputFile(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	ctx := installPasswordVaultCommandDependencies(t, fixture.manager, map[string][][]byte{})
	oldPassword := []byte("old recovery password")
	oldCode, err := environmente2ee.GenerateVaultRecoveryCode()
	if err != nil {
		t.Fatal(err)
	}
	defer clear(oldPassword)
	defer clear(oldCode)
	if err := fixture.manager.InitializeWithRecovery(context.Background(), oldPassword, oldCode); err != nil {
		t.Fatal(err)
	}
	recoveryInput := writeVaultInputFile(t, append(append([]byte(nil), oldCode...), '\n'), 0o600)
	newPassword := []byte("replacement password")
	defer clear(newPassword)
	replacementFile := filepath.Join(shorttemp.Dir(t), "replacement-code")
	root := environmentVariablesCobraCommand()
	root.SetArgs([]string{"recover", "--json", "--recovery-input-file", recoveryInput, "--password-stdin", "--recovery-file", replacementFile})
	root.SetIn(bytes.NewReader(newPassword))
	var output, errorOutput bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&errorOutput)
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	data := decodeVaultJSON(t, output.String())
	if data["action"] != "recover" || data["recovered"] != true || strings.Contains(output.String(), string(oldCode)) || strings.Contains(output.String(), string(newPassword)) || errorOutput.Len() != 0 {
		t.Fatalf("recover JSON data=%#v output=%q stderr=%q", data, output.String(), errorOutput.String())
	}
	replacement, mode := readCommandRecoveryFile(t, replacementFile)
	defer clear(replacement)
	if mode != 0o600 || len(replacement) == 0 {
		t.Fatalf("replacement recovery file mode=%o value=%q", mode, replacement)
	}
}

// --password-stdin and --password-file drop ONE trailing newline (\n or \r\n), as `docker login --password-stdin` does, and nothing else.
func TestVaultPasswordSourcesTrimOneTrailingNewlineOnEveryCommand(t *testing.T) {
	for in, want := range map[string]string{"pw\n": "pw", "pw\r\n": "pw", "pw": "pw", "pw\n\n": "pw\n", " pw \n": " pw ", "pw\r": "pw\r", "\n": ""} {
		if got := string(trimOneTrailingNewline([]byte(in))); got != want {
			t.Fatalf("%q -> %q, want %q", in, got, want)
		}
	}
	fixture := newCommandVaultFixture(t)
	ctx := installPasswordVaultCommandDependencies(t, fixture.manager, map[string][][]byte{})
	root := environmentVariablesCobraCommand()
	root.SetArgs([]string{"init", "--json", "--password-stdin"})
	root.SetIn(strings.NewReader("trim me\r\n"))
	var output, errorOutput bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&errorOutput)
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := executePasswordVaultCommand(t, ctx, "lock", "--json"); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"trim me", "trim me\n", "trim me\r\n"} {
		path := writeVaultInputFile(t, []byte(content), 0o600)
		if _, _, err := executePasswordVaultCommand(t, ctx, "unlock", "--json", "--password-file", path); err != nil {
			t.Fatalf("file %q did not unlock a vault initialised from stdin %q: %v", content, "trim me\r\n", err)
		}
	}
	extra := writeVaultInputFile(t, []byte("trim me\n\n"), 0o600)
	if _, _, err := executePasswordVaultCommand(t, ctx, "unlock", "--json", "--password-file", extra); err == nil {
		t.Fatal("a second trailing newline was also removed")
	}
}
