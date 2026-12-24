package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmentmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/spf13/cobra"
)

func TestEnvironmentVariableCommandSurfaceKeepsValuesOutOfArguments(t *testing.T) {
	root := newRootCommand()
	for _, path := range [][]string{{"env"}, {"env", "list"}, {"env", "set"}, {"env", "unset"}} {
		command, _, err := root.Find(path)
		if err != nil || command == nil {
			t.Fatalf("find %v: command=%v err=%v", path, command, err)
		}
	}
	setCommand, _, _ := root.Find([]string{"env", "set"})
	if setCommand.Flags().Lookup("value") != nil || setCommand.Flags().Lookup("value-stdin") == nil || setCommand.Flags().Lookup("value-file") == nil || setCommand.Flags().Lookup("team") == nil || setCommand.Flags().Lookup("machine") == nil {
		t.Fatalf("set flags expose an unsafe value input: %v", setCommand.Flags().FlagUsages())
	}
	if unsetCommand, _, _ := root.Find([]string{"env", "unset"}); unsetCommand.Flags().Lookup("yes") == nil || unsetCommand.Flags().Lookup("confirm") == nil || !unsetCommand.Flags().Lookup("confirm").Hidden || unsetCommand.Flags().Lookup("value") != nil {
		t.Fatalf("unset flags are incorrect: %v", unsetCommand.Flags().FlagUsages())
	}
	if listCommand, _, _ := root.Find([]string{"env", "list"}); listCommand.Flags().Lookup("json") == nil || listCommand.Flags().Lookup("team") == nil || listCommand.Flags().Lookup("machine") == nil {
		t.Fatalf("list flags are incorrect: %v", listCommand.Flags().FlagUsages())
	}
	for _, path := range [][]string{
		{"env", "rotate"}, {"env", "rotate", "cancel"},
		{"env", "team", "create"}, {"env", "team", "grant"}, {"env", "team", "rotate"}, {"env", "team", "revoke"}, {"env", "team", "reset"},
		{"env", "grants", "sync"}, {"env", "host", "select"}, {"env", "remove"}, {"env", "reset"},
	} {
		command, _, err := root.Find(path)
		if err != nil || command == nil {
			t.Fatalf("find new command %v: command=%v err=%v", path, command, err)
		}
	}
	if cancel, _, _ := root.Find([]string{"env", "rotate", "cancel"}); cancel.Flags().Lookup("confirm") == nil {
		t.Fatal("rotation cancel omitted typed confirmation")
	}
	if remove, _, _ := root.Find([]string{"env", "remove"}); remove.Flags().Lookup("confirm") == nil {
		t.Fatal("vault remove omitted local-custody confirmation")
	}
	if reset, _, _ := root.Find([]string{"env", "reset"}); reset.Flags().Lookup("confirm") == nil || reset.Flags().Lookup("recovery-file") == nil {
		t.Fatal("vault reset omitted confirmation or recovery file")
	}
	for _, path := range [][]string{{"env", "manager"}, {"env", "root"}} {
		if command, _, err := root.Find(path); err == nil && command != nil && command.Use != "env" {
			t.Fatalf("legacy ENV command remains registered at %v: %q", path, command.Use)
		}
	}
}

func TestVaultScopeTargetRejectsMixedTeamMachineSelection(t *testing.T) {
	target, err := vaultScopeTargetForCommand(newEnvironmentTestCommand(strings.NewReader(""), io.Discard), nil, "account_1", "team_1", "machine_1")
	if err == nil || target.owner != "" || !errors.Is(err, errUsage) || err.Error() != "--team cannot be combined with --machine" || strings.Contains(err.Error(), "team_1") || strings.Contains(err.Error(), "machine_1") {
		t.Fatalf("target=%+v err=%v", target, err)
	}
}

func TestEnvironmentVariableStdinIsRawBoundedAndAllowsEmpty(t *testing.T) {
	for _, value := range []string{"", "  canary  \n", strings.Repeat("x", api.MaximumEnvironmentVariableValueBytes)} {
		got, err := readBoundedEnvironmentVariableStdin(strings.NewReader(value))
		if err != nil || !bytes.Equal(got, []byte(value)) {
			t.Fatalf("value length=%d got length=%d err=%v", len(value), len(got), err)
		}
		clear(got)
	}
	if got, err := readBoundedEnvironmentVariableStdin(strings.NewReader(strings.Repeat("x", api.MaximumEnvironmentVariableValueBytes+1))); err == nil || got != nil || !strings.Contains(err.Error(), "32767") {
		t.Fatalf("oversized stdin got length=%d err=%v", len(got), err)
	}
	if got, err := readBoundedEnvironmentVariableStdin(strings.NewReader("prefix\x00suffix")); err == nil || got != nil || !strings.Contains(err.Error(), "NUL") {
		t.Fatalf("NUL stdin got=%q err=%v", got, err)
	}
	if got, err := readBoundedEnvironmentVariableStdin(bytes.NewReader([]byte{0xff})); err == nil || got != nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("invalid UTF-8 stdin got=%q err=%v", got, err)
	}
	readCause := syscall.EIO
	if got, err := readBoundedEnvironmentVariableStdin(environmentVariableErrorReader{cause: readCause}); err == nil || got != nil || !errors.Is(err, readCause) || strings.Contains(err.Error(), "input fault") || !strings.Contains(err.Error(), "could not read") {
		t.Fatalf("reader error got=%q err=%v", got, err)
	}
}

type environmentVariableErrorReader struct{ cause error }

func (r environmentVariableErrorReader) Read([]byte) (int, error) { return 0, r.cause }

func TestEnvironmentVariableValueFileIsBoundedAndRequiresAbsolutePath(t *testing.T) {
	root := shorttemp.Dir(t)
	path := filepath.Join(root, "value.txt")
	const canary = "file-secret-canary"
	if err := os.WriteFile(path, []byte(canary), 0o600); err != nil {
		t.Fatal(err)
	}
	value, err := readEnvironmentVariableValueFile(newEnvironmentTestCommand(strings.NewReader(""), io.Discard), false, path)
	if err != nil || string(value) != canary {
		t.Fatalf("value=%q err=%v", value, err)
	}
	clear(value)
	if _, err := readEnvironmentVariableValueFile(newEnvironmentTestCommand(strings.NewReader(""), io.Discard), false, "relative-value.txt"); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("relative value-file error=%v", err)
	}
	if _, err := readEnvironmentVariableValueFile(newEnvironmentTestCommand(strings.NewReader("stdin"), io.Discard), true, path); err == nil || !strings.Contains(err.Error(), "choose") {
		t.Fatalf("combined value input error=%v", err)
	}

	missing := filepath.Join(root, "missing-value.txt")
	if _, err := readEnvironmentVariableValueFile(newEnvironmentTestCommand(strings.NewReader(""), io.Discard), false, missing); err == nil || !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), missing) {
		t.Fatalf("missing value file lost its private cause or exposed its path: %v", err)
	}
}

func TestEnvironmentVariableSetCommandEncryptsLocallyAndHidesInput(t *testing.T) {
	const canary = "command-secret-canary"
	fixture := newCommandVaultFixture(t)
	password := []byte("command test password")
	defer clear(password)
	if err := fixture.manager.InitializeWithRecovery(context.Background(), password, nil); err != nil {
		t.Fatal(err)
	}
	ctx := withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.backendForCommand = func(*cobra.Command) (*api.Client, error) {
			return api.New("https://api.example.test", config.Credential{AccessToken: "token"}, linuxMachinesOnlyClient(t)), nil
		}
		d.passwordVault = func(*cobra.Command) (environmentmanager.PasswordVault, error) {
			return fixture.manager, nil
		}
	})

	var output bytes.Buffer
	command := newEnvironmentTestCommand(strings.NewReader(canary), &output)
	command.SetContext(ctx)
	if err := setEnvironmentVariableForScope(command, "", "", "API_MODE", true, ""); err != nil {
		t.Fatal(err)
	}
	if len(fixture.control.sourceRefreshes) != 1 || fixture.control.sourceRefreshes[0] != (api.VaultLayerCoordinate{WorkspaceID: "personal", OwnerKind: "personal", OwnerID: commandVaultAccount}) {
		t.Fatal("source mutation did not automatically refresh selected recipients")
	}
	scope := fixture.control.scopes[commandVaultScopeKey("personal", commandVaultAccount, "")]
	if scope.Revision != 1 || scope.KeyEpoch != 1 {
		t.Fatal("record mutation changed stable anchor")
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(fixture.control.recordRequests[0].Records[0].Envelope)
	if err != nil {
		t.Fatal(err)
	}
	requestJSON, marshalErr := json.Marshal(fixture.control.recordRequests[0])
	if marshalErr != nil || bytes.Contains(requestJSON, []byte(canary)) || bytes.Contains(requestJSON, []byte("API_MODE")) {
		t.Fatal("record request exposed plaintext name or value")
	}
	if bytes.Contains(raw, []byte(canary)) || strings.Contains(output.String(), canary) || !strings.Contains(output.String(), "Set API_MODE for all your machines.") {
		t.Fatalf("ciphertext or output exposed input: output=%q", output.String())
	}
}

func TestEnvironmentVariableSetCommandRoutesTeamScopeWithoutPlaintext(t *testing.T) {
	const canary = "team-command-secret"
	fixture := newCommandVaultFixture(t)
	password := []byte("team command password")
	defer clear(password)
	if err := fixture.manager.InitializeWithRecovery(context.Background(), password, nil); err != nil {
		t.Fatal(err)
	}
	teamKey := bytes.Repeat([]byte{0x42}, 32)
	defer clear(teamKey)
	// Seed the team key into the local vault custody (the deleted PasswordVault.UpdateKeys resealed it;
	// seeding the stored payload is the setup the assertion below needs, cf. the same pattern in
	// environmentmanager's vault_record_rotation_test.go).
	local, err := fixture.store.LoadPasswordVault(commandVaultIssuer, commandVaultAccount)
	if err != nil {
		t.Fatal(err)
	}
	seedKeys, err := environmente2ee.ParseVaultKeys(local.Payload)
	if err != nil {
		local.Clear()
		t.Fatal(err)
	}
	seedKeys.Teams = append(seedKeys.Teams, environmente2ee.VaultTeamKey{TeamID: "team-one", Epoch: 1, MembershipGeneration: 1, Key: bytes.Clone(teamKey)})
	seedPayload, err := seedKeys.MarshalBinary()
	seedKeys.Clear()
	if err != nil {
		local.Clear()
		t.Fatal(err)
	}
	clear(local.Payload)
	local.Payload = seedPayload
	if err := fixture.store.SavePasswordVault(local); err != nil {
		local.Clear()
		t.Fatal(err)
	}
	local.Clear()
	ctx := withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.backendForCommand = func(*cobra.Command) (*api.Client, error) {
			return api.New("https://api.example.test", config.Credential{}, linuxMachinesOnlyClient(t)), nil
		}
		d.passwordVault = func(*cobra.Command) (environmentmanager.PasswordVault, error) {
			return fixture.manager, nil
		}
	})
	var output bytes.Buffer
	teamCommand := newEnvironmentTestCommand(strings.NewReader(canary), &output)
	teamCommand.SetContext(ctx)
	teamCommand.PersistentFlags().String("workspace", "", "")
	if err := teamCommand.PersistentFlags().Set("workspace", "team-one"); err != nil {
		t.Fatal(err)
	}
	if err := setEnvironmentVariableForScope(teamCommand, "team-one", "", "API_MODE", true, ""); err != nil {
		t.Fatal(err)
	}
	scope := fixture.control.scopes[commandVaultScopeKey("team", "team-one", "")]
	if scope.Revision != 1 || scope.KeyEpoch != 1 || len(fixture.control.sourceRefreshes) != 1 || fixture.control.sourceRefreshes[0] != (api.VaultLayerCoordinate{WorkspaceID: "team-one", OwnerKind: "team", OwnerID: "team-one"}) {
		t.Fatal("team record mutation selected another source")
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(fixture.control.recordRequests[0].Records[0].Envelope)
	if err != nil {
		t.Fatal(err)
	}
	requestJSON, marshalErr := json.Marshal(fixture.control.recordRequests[0])
	if marshalErr != nil || bytes.Contains(requestJSON, []byte(canary)) || bytes.Contains(requestJSON, []byte("API_MODE")) {
		t.Fatal("record request exposed plaintext name or value")
	}
	if bytes.Contains(raw, []byte(canary)) || strings.Contains(output.String(), canary) || !strings.Contains(output.String(), "team team-one") {
		t.Fatalf("team scope or output exposed plaintext: output=%q", output.String())
	}
}

func TestEnvironmentVariableSetCommandHidesServerEcho(t *testing.T) {
	const canary = "command-error-canary"
	cause := errors.New("server echoed " + canary + "\\nwith escaped details")
	if got := safeEnvironmentVariableCommandError(t.Context(), cause); got == nil || !errors.Is(got, cause) || strings.Contains(got.Error(), canary) || got.Error() != "environment variable update failed" {
		t.Fatalf("unsafe command error=%v", got)
	}
}

func TestEnvironmentVariableSetConflictErrorUsesOnlyStableCode(t *testing.T) {
	const canary = "conflict-secret-canary"
	apiCause := &api.APIError{Code: "version_conflict", Message: canary, Details: map[string]any{"message": canary}}
	err := safeEnvironmentVariableCommandError(t.Context(), apiCause)
	var projected *api.APIError
	if err == nil || !errors.As(err, &projected) || projected != apiCause || !errors.Is(err, apiCause) || strings.Contains(err.Error(), canary) || err.Error() != "These variables changed meanwhile; nothing was changed. Run the command again." {
		t.Fatalf("unsafe conflict error=%v", err)
	}
	operational := syscall.EIO
	mixed := safeEnvironmentVariableCommandError(t.Context(), errors.Join(apiCause, operational))
	if !errors.Is(mixed, apiCause) || !errors.Is(mixed, operational) || mixed.Error() != "environment variable update failed" {
		t.Fatalf("mixed API and I/O failure lost cause or received conflict-only advice: %v", mixed)
	}
}

func TestEnvironmentVariableCommandErrorKeepsExpectedStateCauseOnlyWhenUnmixed(t *testing.T) {
	pure := safeEnvironmentVariableCommandError(t.Context(), environmentmanager.ErrVaultLocked)
	if !errors.Is(pure, environmentmanager.ErrVaultLocked) || !strings.Contains(pure.Error(), "pb env unlock") {
		t.Fatalf("pure locked state lost recovery guidance or cause: %v", pure)
	}
	operational := syscall.EIO
	mixed := safeEnvironmentVariableCommandError(t.Context(), errors.Join(environmentmanager.ErrVaultLocked, operational))
	if !errors.Is(mixed, environmentmanager.ErrVaultLocked) || !errors.Is(mixed, operational) || mixed.Error() != "environment variable update failed" {
		t.Fatalf("mixed failure was hidden or received misleading state guidance: %v", mixed)
	}
}

func TestResumeSuppressesOnlyAnUnmixedLayerRefreshConflict(t *testing.T) {
	conflict := &environmentmanager.LayerRefreshConflict{Cause: &api.APIError{Status: 409, Code: "version_conflict"}}
	if !onlyEnvironmentLayerRefreshConflict(errors.Join(conflict, nil)) {
		t.Fatal("definitive host refresh conflict was not recognized")
	}
	operational := syscall.EIO
	if onlyEnvironmentLayerRefreshConflict(errors.Join(conflict, operational)) {
		t.Fatal("host refresh conflict hid a joined operational failure")
	}
	if onlyEnvironmentLayerRefreshConflict(errors.Join(conflict, errors.Join(operational))) {
		t.Fatal("host refresh conflict hid an operational failure in a nested join")
	}
}

func TestENVRecipientRecoveryAdviceRequiresUnmixedCause(t *testing.T) {
	pureLock := (&envHostRefreshFailure{cause: errors.Join(environmentmanager.ErrVaultLocked, nil)}).Error()
	if !strings.Contains(pureLock, "pb env unlock") {
		t.Fatalf("pure lock did not retain unlock recovery: %q", pureLock)
	}
	operational := syscall.EIO
	mixedLock := (&envHostRefreshFailure{cause: errors.Join(environmentmanager.ErrVaultLocked, operational)}).Error()
	if strings.Contains(mixedLock, "pb env unlock") || !strings.Contains(mixedLock, "pb env resume") {
		t.Fatalf("mixed lock and I/O failure received misleading recovery: %q", mixedLock)
	}
	pureAuth := (&envHostRefreshFailure{cause: &api.APIError{Status: 401}}).Error()
	if !strings.Contains(pureAuth, "pb auth login") {
		t.Fatalf("pure authorization rejection lost recovery: %q", pureAuth)
	}
	mixedAuth := (&envHostRefreshFailure{cause: errors.Join(&api.APIError{Status: 401}, operational)}).Error()
	if strings.Contains(mixedAuth, "pb auth login") || !strings.Contains(mixedAuth, "pb env resume") {
		t.Fatalf("mixed authorization and I/O failure received misleading recovery: %q", mixedAuth)
	}

}

type cyclicEnvironmentCause struct{}

func (cyclicEnvironmentCause) Error() string       { return "cyclic environment cause" }
func (cause cyclicEnvironmentCause) Unwrap() error { return cause }

func TestENVRecoveryCauseInspectionRejectsCyclicAndOversizedTrees(t *testing.T) {
	matchLocked := func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultLocked) }
	cycle := cyclicEnvironmentCause{}
	if onlyEnvironmentFailureLeaves(cycle, matchLocked) || onlyEnvironmentLayerRefreshConflict(cycle) || environmentFailureHasMarker(cycle, func(error) bool { return true }) || !environmentFailureContainsJoin(cycle) {
		t.Fatal("cyclic cause was accepted as an ordinary ENV state")
	}
	cycleMessage := (&envHostRefreshFailure{cause: cycle}).Error()
	if !strings.Contains(cycleMessage, "pb env resume") || strings.Contains(cycleMessage, "pb auth login") {
		t.Fatalf("cyclic cause did not receive bounded generic recovery: %q", cycleMessage)
	}
	causes := make([]error, 17)
	for index := range causes {
		causes[index] = environmentmanager.ErrVaultLocked
	}
	if onlyEnvironmentFailureLeaves(errors.Join(causes...), matchLocked) {
		t.Fatal("oversized joined cause tree was accepted as an ordinary ENV state")
	}
}

func TestEnvironmentVariableUnsetCommandUsesEncryptedManagerAndYes(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	password := []byte("command test password")
	defer clear(password)
	if err := fixture.manager.InitializeWithRecovery(context.Background(), password, nil); err != nil {
		t.Fatal(err)
	}
	if err := fixture.manager.SetScopeVariable(context.Background(), "personal", commandVaultAccount, "", "API_MODE", []byte("secret")); err != nil {
		t.Fatal(err)
	}
	ctx := withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.backendForCommand = func(*cobra.Command) (*api.Client, error) {
			return api.New("https://api.example.test", config.Credential{}, nil), nil
		}
		d.passwordVault = func(*cobra.Command) (environmentmanager.PasswordVault, error) {
			return fixture.manager, nil
		}
	})

	configPath := filepath.Join(shorttemp.Dir(t), "config.json")
	var preview bytes.Buffer
	temporaryCommandOf := newEnvironmentTestCommand(strings.NewReader(""), &preview)
	temporaryCommandOf.SetContext(ctx)
	temporaryCommandOf.Flags().String("config", configPath, "")
	addYesFlag(temporaryCommandOf)
	if err := unsetEnvironmentVariableForScope(temporaryCommandOf, "", "", "API_MODE"); err == nil || err.(exitCodeError).code != 2 {
		t.Fatalf("unconfirmed error=%v", err)
	}
	if len(fixture.control.recordRequests) != 1 || len(fixture.control.sourceRefreshes) != 0 {
		t.Fatal("unconfirmed unset mutated ENV")
	}
	var output bytes.Buffer
	command := newEnvironmentTestCommand(strings.NewReader(""), &output)
	command.SetContext(ctx)
	command.Flags().String("config", configPath, "")
	addYesFlag(command)
	if err := command.Flags().Set("yes", "true"); err != nil {
		t.Fatal(err)
	}
	if err := unsetEnvironmentVariableForScope(command, "", "", "API_MODE"); err != nil {
		t.Fatal(err)
	}
	if len(fixture.control.sourceRefreshes) != 1 || fixture.control.sourceRefreshes[0] != (api.VaultLayerCoordinate{WorkspaceID: "personal", OwnerKind: "personal", OwnerID: commandVaultAccount}) {
		t.Fatal("source mutation did not automatically refresh selected recipients")
	}
	coordinate := api.VaultLayerCoordinate{WorkspaceID: "personal", OwnerKind: "personal", OwnerID: commandVaultAccount}
	if len(fixture.control.recordRequests) != 2 || !fixture.control.records[commandVaultRecordKey(coordinate)].Records[0].Deleted {
		t.Fatal("confirmed unset did not publish encrypted tombstone")
	}
	if !strings.Contains(output.String(), "Unset API_MODE for all your machines.") {
		t.Fatalf("output=%q", output.String())
	}
}

func TestEnvironmentVariableListCommandReportsNamesWithoutValues(t *testing.T) {
	const canary = "list-secret-canary"
	fixture := newCommandVaultFixture(t)
	password := []byte("command list password")
	defer clear(password)
	if err := fixture.manager.InitializeWithRecovery(context.Background(), password, nil); err != nil {
		t.Fatal(err)
	}
	if err := fixture.manager.SetScopeVariable(context.Background(), "personal", commandVaultAccount, "", "API_SECRET", []byte(canary)); err != nil {
		t.Fatal(err)
	}
	ctx := withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.backendForCommand = func(*cobra.Command) (*api.Client, error) {
			return api.New("https://api.example.test", config.Credential{}, nil), nil
		}
		d.passwordVault = func(*cobra.Command) (environmentmanager.PasswordVault, error) {
			return fixture.manager, nil
		}
	})
	var output bytes.Buffer
	command := newEnvironmentTestCommand(strings.NewReader(""), &output)
	command.SetContext(ctx)
	if err := listEnvironmentVariables(command, "", "", true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "API_SECRET") || strings.Contains(output.String(), canary) || strings.Contains(output.String(), "value") {
		t.Fatalf("metadata output exposed value: %q", output.String())
	}
}

func TestEnvironmentVariableCapabilityFilteringAndCaseInsensitiveNames(t *testing.T) {
	unconfiguredMachine := api.UserMachine{ID: "unconfigured-machine", Alias: "unconfigured-machine"}
	firstConfiguredMachine := api.UserMachine{ID: "machine-one", Alias: "machine-one", Capabilities: api.MachineCapabilities{EnvironmentInjection: api.MachineCapability{Configured: true}}}
	secondConfiguredMachine := api.UserMachine{ID: "machine-two", Alias: "machine-two", Capabilities: api.MachineCapabilities{EnvironmentInjection: api.MachineCapability{Configured: true}}}
	filtered := environmentVariableMachines([]api.UserMachine{unconfiguredMachine, firstConfiguredMachine, secondConfiguredMachine})
	if len(filtered) != 2 || filtered[0].ID != firstConfiguredMachine.ID || filtered[1].ID != secondConfiguredMachine.ID {
		t.Fatalf("filtered machines=%+v", filtered)
	}
	actions := machineHomeActions(unconfiguredMachine)
	for _, action := range actions {
		if action.ID == "environment-variables" {
			t.Fatal("unconfigured machine exposed Environment variables action")
		}
	}
}

func TestEnvironmentVariableScopePickerUsesGlobalScopeAndDevices(t *testing.T) {
	items := environmentVariableScopePickerItemsFor([]api.UserMachine{{ID: "host_1", Alias: "host-one", Capabilities: api.MachineCapabilities{EnvironmentInjection: api.MachineCapability{Configured: true}}}}, "personal")
	if len(items) != 2 || items[0].ID != "workspace" || items[0].Title != "All your machines" {
		t.Fatalf("personal picker item=%+v", items[0])
	}
	if items[1].ID != "host_1" || items[1].Title != "host-one only" {
		t.Fatalf("host picker item=%+v", items[1])
	}
}

func TestSafeEnvironmentVariableCommandErrorUsesCurrentVaultRecoveryActions(t *testing.T) {
	grantErr := safeEnvironmentVariableCommandError(t.Context(), environmentmanager.ErrVaultTeamGrantRequired)
	if !strings.Contains(grantErr.Error(), "pb env grants sync") || strings.Contains(grantErr.Error(), "locked") {
		t.Fatalf("missing team grant recovery: %v", grantErr)
	}
	for _, test := range []struct {
		code string
		want string
	}{
		{code: "vault_conflict", want: "pb env unlock"},
		{code: "rotation_required", want: "pb env rotate"},
		{code: "vault_team_too_large", want: "up to 10,000 members"},
		{code: "key_authorization_required", want: "pb env grants sync"},
		{code: "forbidden", want: "do not have write access"},
	} {
		err := safeEnvironmentVariableCommandError(t.Context(), &api.APIError{Code: test.code, Message: "must not escape"})
		if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "manager") || strings.Contains(err.Error(), "authority") {
			t.Fatalf("code=%s error=%v", test.code, err)
		}
	}
}

func TestEnvironmentVariableTargetRejectsClientMachineLocally(t *testing.T) {
	ctx := withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.resolveMachine = func(context.Context, *api.Client, string) (api.UserMachine, error) {
			return api.UserMachine{ID: "unconfigured-machine", Alias: "unconfigured-machine"}, nil
		}
	})
	command := newEnvironmentTestCommand(strings.NewReader(""), io.Discard)
	command.SetContext(ctx)

	target, err := environmentVariableTargetForCommand(command, nil, "client")
	if err == nil || !strings.Contains(err.Error(), "disabled on this machine") || target.machineID != "" {
		t.Fatalf("target=%+v err=%v", target, err)
	}
}

func newEnvironmentTestCommand(input io.Reader, output io.Writer) *cobra.Command {
	command := &cobra.Command{}
	command.SetContext(context.Background())
	command.SetIn(input)
	command.SetOut(output)
	command.SetErr(io.Discard)
	return command
}

func TestENVSafeFailureKeepsRecoveryAndCauseInRealFormatter(t *testing.T) {
	for _, scenario := range []struct {
		cause    error
		recovery string
	}{
		{environmentmanager.ErrVaultLocked, "pb env unlock"},
		{environmentmanager.ErrVaultPending, "pb env resume"},
		{&api.APIError{Status: 403, Code: "team_entitlement_required", Message: "PRIVATE_PROVIDER_VALUE"}, "Team Billing"},
		{&api.APIError{Status: 409, Code: "version_conflict", Message: "PRIVATE_PROVIDER_VALUE"}, "Run the command again"},
	} {
		err := safeEnvironmentVariableCommandError(t.Context(), scenario.cause)
		if !errors.Is(err, scenario.cause) {
			t.Fatal("ENV recovery erased the typed cause")
		}
		message := userFacingError(err)
		result := classifyCLIJSONError(err)
		if !strings.Contains(message, scenario.recovery) || strings.Contains(message, "PRIVATE") || !strings.Contains(result.Message, scenario.recovery) || strings.Contains(result.Message, "PRIVATE") {
			t.Fatalf("safe ENV recovery lost: %#v", result)
		}
	}
}

func TestVaultScopeMachineOverrideUsesPrivateActiveWorkspace(t *testing.T) {
	command := newEnvironmentTestCommand(strings.NewReader(""), io.Discard)
	command.PersistentFlags().String("workspace", "", "")
	if err := command.PersistentFlags().Set("workspace", "team-one"); err != nil {
		t.Fatal(err)
	}
	client := api.New("https://control.invalid", config.Credential{}, nil)
	if err := client.SetWorkspace("team-one"); err != nil {
		t.Fatal(err)
	}
	for _, owned := range []bool{true, false} {
		command.SetContext(withEnvDependencies(t.Context(), func(d *envDependencies) {
			d.resolveMachine = func(_ context.Context, scoped *api.Client, requested string) (api.UserMachine, error) {
				if scoped.Workspace() != "personal" || requested != "machine_1" {
					t.Fatal("machine lookup did not use owner-only Personal authorization")
				}
				if !owned {
					return api.UserMachine{}, &api.APIError{Status: 403, Code: "forbidden"}
				}
				return api.UserMachine{ID: "machine_1", Alias: "owned", Capabilities: api.MachineCapabilities{EnvironmentInjection: api.MachineCapability{Configured: true}}}, nil
			}
		}))
		target, err := vaultScopeTargetForCommand(command, client, "account_1", "", "machine_1")
		if owned && (err != nil || target.kind != "personal" || target.owner != "account_1" || target.machine != "machine_1" || !strings.Contains(target.label, "team-one")) {
			t.Fatalf("Personal override target=%+v error=%v", target, err)
		}
		if !owned && err == nil {
			t.Fatal("foreign Team-owned machine gained a Personal override")
		}
		if client.Workspace() != "team-one" {
			t.Fatal("override changed the active Team workspace")
		}
	}
	_, err := vaultScopeTargetForCommand(command, client, "account_1", "team-one", "machine_1")
	if !errors.Is(err, errUsage) {
		t.Fatal("explicit Team and machine were accepted")
	}
}

func TestENVSourceConflictRecoveryKeepsExactMachineOutcome(t *testing.T) {
	cause := &environmentmanager.ScopeRefreshConflict{Cause: &api.APIError{Status: 409, Code: "version_conflict", Message: "PRIVATE_PROVIDER_VALUE"}}
	err := safeEnvironmentVariableCommandError(t.Context(), errors.Join(cause, nil))
	result := classifyCLIJSONError(err)
	if result.Code != "env_source_conflict" || result.StateChanged != false || result.OutcomeUncertain || !strings.Contains(result.Message, "nothing was overwritten. Check `pb env list`, then make the change again") || strings.Contains(result.Message, "PRIVATE") {
		t.Fatalf("conflict result lost: %#v", result)
	}
}

func TestENVHostHasNoManualProvisionOrSelection(t *testing.T) {
	root := newRootCommand()
	host, _, err := root.Find([]string{"env", "host"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := root.Find([]string{"env", "host", "show"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range host.Commands() {
		if c.Name() == "provision" || c.Name() == "select" {
			t.Fatal("obsolete manual ENV setup exists")
		}
	}
}

func TestEnvironmentVariableTeamPickerRoutesExactThreeLevels(t *testing.T) {
	machines := []api.UserMachine{{ID: "host_1", Alias: "host-one", Capabilities: api.MachineCapabilities{EnvironmentInjection: api.MachineCapability{Configured: true}}}}
	items := environmentVariableScopePickerItemsFor(machines, "team_1")
	if len(items) != 3 || items[0].ID != "team-global" || items[1].ID != "workspace" || !strings.Contains(items[2].Description, "wins on this machine") {
		t.Fatalf("Team scope picker: %+v", items)
	}
	for _, target := range []environmentVariableTarget{{teamID: "team_1"}, {}, {machineID: "host_1"}} {
		scope, err := environmentVariablePickerScope("team_1", "account_1", target)
		if err != nil {
			t.Fatal(err)
		}
		if target.teamID != "" {
			if scope.kind != "team" || scope.owner != "team_1" || scope.machine != "" {
				t.Fatalf("shared scope: %+v", scope)
			}
		} else if scope.kind != "personal" || scope.owner != "account_1" || scope.machine != target.machineID {
			t.Fatalf("private scope: %+v", scope)
		}
	}
	for _, workspace := range []string{"personal", "team_2"} {
		if _, err := environmentVariablePickerScope(workspace, "account_1", environmentVariableTarget{teamID: "team_1"}); err == nil {
			t.Fatal("foreign Team target accepted")
		}
	}
}

func TestEnvironmentVariableTeamInitializationRequiresCurrentOwner(t *testing.T) {
	team := api.Team{TeamID: "team_1", OwnerAccount: "account_1", Generation: 9, Members: []api.TeamMember{{AccountID: "account_1", Role: "owner", Active: true, MembershipGeneration: 7}}}
	if generation, err := vaultTeamInitializationMembership(team, "account_1"); err != nil || generation != 7 {
		t.Fatalf("owner binding: %d %v", generation, err)
	}
	if _, err := vaultTeamInitializationMembership(team, "other"); err == nil || !strings.Contains(err.Error(), "You can still set variables for your own machines") {
		t.Fatalf("nonowner initialization: %v", err)
	}
	team.Members[0].Active = false
	if _, err := vaultTeamInitializationMembership(team, "account_1"); err == nil {
		t.Fatal("unaccepted owner initialized Team")
	}
	team.Members[0].Active = true
	team.Deleted = true
	if _, err := vaultTeamInitializationMembership(team, "account_1"); err == nil {
		t.Fatal("deleted Team initialized")
	}
}

func TestEnvironmentVariableSharedReadOnlyActionsRemainUseful(t *testing.T) {
	metadata := vaultScopeMetadata{Names: []string{"NAME"}, Revision: 3}
	readOnly := environmentVariableScopeActions(metadata, false)
	if len(readOnly) != 1 || readOnly[0].ID != "name:NAME" {
		t.Fatalf("read-only actions: %+v", readOnly)
	}
	writable := environmentVariableScopeActions(metadata, true)
	if len(writable) != 2 || writable[0].ID != "name:NAME" || writable[1].ID != "set" {
		t.Fatalf("writer actions: %+v", writable)
	}
	typed := typedVariableRows(metadata.Names)
	if rows := typed("OTHER"); len(rows) != 1 || rows[0].ID != "new:OTHER" {
		t.Fatalf("typing a new name offers %+v", rows)
	}
	if rows := append(typed("NAME"), typed("not a name")...); len(rows) != 0 {
		t.Fatalf("a listed or impossible name offers %+v", rows)
	}
}

// Device finding: the server answers a read-only member's ENV write with 403 and
// code "forbidden" (httpapi/environment_vault_scopes_handlers.go); the real client chain (APIError -> observed HTTP failure ->
// response fault) must still reach the code-based recovery text.
func TestEnvironmentPermissionDeniedFromRealClientKeepsRecoveryText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"forbidden","message":"secret detail","request_id":"req_1"}}`))
	}))
	defer server.Close()
	client := api.New(server.URL, config.Credential{AccessToken: "token", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour)}, server.Client())
	_, err := client.GetVaultGrants(context.Background())
	var rejected *api.APIError
	if !errors.As(err, &rejected) || rejected.Code != "forbidden" {
		t.Fatalf("real client error: %v", err)
	}
	message := safeEnvironmentVariableCommandError(t.Context(), err).Error()
	if !strings.Contains(message, "do not have write access") || strings.Contains(message, "secret detail") {
		t.Fatalf("message=%q", message)
	}
}

func TestRotationCancelWithNothingToCancelIsExplained(t *testing.T) {
	err := safeEnvironmentVariableCommandError(t.Context(), environmentmanager.ErrNoRotationInProgress)
	if !strings.Contains(err.Error(), "No key replacement is in progress") || !strings.Contains(err.Error(), "nothing was changed") || strings.Contains(err.Error(), "pending") {
		t.Fatalf("message=%q", err.Error())
	}
}

// linuxMachinesOnlyClient answers the machine list with one Linux machine, which
// the scope's Windows-name check reads before a variable is set.
func linuxMachinesOnlyClient(t *testing.T) *http.Client {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/machines" {
			t.Errorf("unexpected endpoint %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		writeAPIData(t, w, map[string]any{"items": []api.UserMachine{{ID: "machine_linux", Alias: "linux", Platform: "linux"}}, "pagination": api.Pagination{Limit: 200, Total: 1}})
	}))
	t.Cleanup(server.Close)
	target, _ := url.Parse(server.URL)
	return &http.Client{Transport: rewriteHostTransport{target: target}}
}

type rewriteHostTransport struct{ target *url.URL }

func (r rewriteHostTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.URL.Scheme, request.URL.Host = r.target.Scheme, r.target.Host
	return http.DefaultTransport.RoundTrip(request)
}

// A .env file is one write of every variable it holds: names, lines skipped and never a value are printed.
func TestEnvironmentImportWritesOneBatch(t *testing.T) {
	const canary = "import-secret-canary"
	fixture := newCommandVaultFixture(t)
	password := []byte("command import password")
	defer clear(password)
	if err := fixture.manager.InitializeWithRecovery(context.Background(), password, nil); err != nil {
		t.Fatal(err)
	}
	ctx := withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.backendForCommand = func(*cobra.Command) (*api.Client, error) {
			return api.New("https://api.example.test", config.Credential{AccessToken: "token"}, linuxMachinesOnlyClient(t)), nil
		}
		d.passwordVault = func(*cobra.Command) (environmentmanager.PasswordVault, error) { return fixture.manager, nil }
	})
	var output, errs bytes.Buffer
	command := &cobra.Command{Use: "env", SilenceUsage: true, SilenceErrors: true}
	addEnvironmentImportCommand(command)
	command.SetContext(ctx)
	command.SetIn(strings.NewReader("API_MODE=" + canary + "\nexport DB_URL='" + canary + "'\nPAPERBOAT_X=" + canary + "\n"))
	command.SetOut(&output)
	command.SetErr(&errs)
	command.SetArgs([]string{"import", "-"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if len(fixture.control.recordRequests) != 1 || len(fixture.control.recordRequests[0].Records) != 2 {
		t.Fatalf("import made %d writes, want one with two records", len(fixture.control.recordRequests))
	}
	all := output.String() + errs.String()
	if strings.Contains(all, canary) || !strings.Contains(all, "PAPERBOAT_X") {
		t.Fatalf("import output: %q", all)
	}
}

func TestEnvironmentListPutsTheValueInUseFirstOnOneMachine(t *testing.T) {
	entries := []environmentVariableEntry{
		{Name: "A", SetFor: "team", label: "team x", rank: 0},
		{Name: "A", SetFor: "machine", label: "web only", rank: 2},
		{Name: "A", SetFor: "all", label: "all your machines", rank: 1},
		{Name: "B", SetFor: "team", label: "team x", rank: 0},
	}
	sortEnvironmentVariables(entries, true)
	var used []string
	for _, entry := range entries {
		if entry.Used != nil && *entry.Used {
			used = append(used, entry.Name+" "+entry.SetFor)
		}
	}
	if entries[0].SetFor != "machine" || strings.Join(used, ",") != "A machine,B team" {
		t.Fatalf("order %+v, used %v", entries, used)
	}
}
