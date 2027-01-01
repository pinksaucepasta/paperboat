package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile/atomicfiletest"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmentmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/spf13/cobra"
)

const (
	commandVaultIssuer  = "https://control.example"
	commandVaultAccount = "account_1"
)

type commandVaultSecureStore struct {
	mu     sync.Mutex
	values map[string]string
}

func (s *commandVaultSecureStore) EnvironmentSecureStore() {}

func (s *commandVaultSecureStore) Set(ref, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = make(map[string]string)
	}
	s.values[ref] = value
	return nil
}

func (s *commandVaultSecureStore) Get(ref string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[ref]
	if !ok {
		return "", config.ErrSecretNotFound
	}
	return value, nil
}

func (s *commandVaultSecureStore) Delete(ref string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.values, ref)
	return nil
}

func (s *commandVaultSecureStore) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	values := make([]string, 0, len(s.values))
	for _, value := range s.values {
		values = append(values, value)
	}
	return values
}

type commandVaultControl struct {
	hostRefreshes    int
	sourceRefreshes  []api.VaultLayerCoordinate
	records          map[string]api.VaultRecordsResult
	recordRequests   []api.VaultRecordsPut
	hostRefreshError error
	store            config.ProfileStore
	state            api.PasswordVaultHead
	scopes           map[string]api.VaultScopeState
	failAfterCommit  bool
	puts             int
	envelopes        [][]byte
	beforePut        func([]byte) error
	passkeys         []environmente2ee.VaultPasskey
}

func commandVaultScopeKey(kind, owner, machine string) string {
	return kind + "\x00" + owner + "\x00" + machine
}

func (c *commandVaultControl) GetPasswordVault(context.Context) (api.PasswordVaultHead, error) {
	if c.state.DocumentID == "" {
		return api.PasswordVaultHead{}, &api.APIError{Status: 404}
	}
	return c.state, nil
}

func (c *commandVaultControl) VaultPasskeyKeys(context.Context) ([]environmente2ee.VaultPasskey, error) {
	return c.passkeys, nil
}

func (c *commandVaultControl) PutPasswordVault(_ context.Context, raw []byte, _ []environmente2ee.VaultPasskeyWrap) (api.PasswordVaultHead, error) {
	local, err := c.store.LoadPasswordVault(commandVaultIssuer, commandVaultAccount)
	if err != nil {
		return api.PasswordVaultHead{}, err
	}
	defer local.Clear()
	if local.Pending == nil || !bytes.Equal(raw, local.Pending.Envelope) {
		return api.PasswordVaultHead{}, errors.New("publication was not durably staged")
	}
	if c.beforePut != nil {
		if err := c.beforePut(raw); err != nil {
			return api.PasswordVaultHead{}, err
		}
	}
	c.puts++
	c.envelopes = append(c.envelopes, bytes.Clone(raw))
	head := local.Pending.Head
	c.state = api.PasswordVaultHead{
		Issuer:     head.Issuer,
		AccountID:  head.AccountID,
		Generation: head.Generation,
		DocumentID: head.ID.String(),
		Envelope:   base64.RawURLEncoding.EncodeToString(raw),
	}
	if c.failAfterCommit {
		c.failAfterCommit = false
		return api.PasswordVaultHead{}, errors.New("connection lost after commit")
	}
	return c.state, nil
}

func (c *commandVaultControl) GetVaultScope(_ context.Context, kind, owner, machine string) (api.VaultScopeState, error) {
	state, ok := c.scopes[commandVaultScopeKey(kind, owner, machine)]
	if !ok {
		return api.VaultScopeState{}, &api.APIError{Status: 404}
	}
	return state, nil
}

func (c *commandVaultControl) PutVaultScope(_ context.Context, kind, owner, machine string, in api.VaultScopePut) (api.VaultScopeState, error) {
	record, err := c.store.LoadPasswordVault(commandVaultIssuer, commandVaultAccount)
	if err != nil {
		return api.VaultScopeState{}, err
	}
	defer record.Clear()
	if record.Operation == nil || record.Operation.Kind != "scope-put" {
		return api.VaultScopeState{}, errors.New("scope operation was not staged")
	}
	keys, err := environmente2ee.ParseVaultKeys(record.Payload)
	if err != nil {
		return api.VaultScopeState{}, err
	}
	defer keys.Clear()
	signer := ed25519.NewKeyFromSeed(keys.WriterSeed)
	writerPublic := append([]byte(nil), signer.Public().(ed25519.PublicKey)...)
	clear(signer)
	raw, err := base64.RawURLEncoding.Strict().DecodeString(in.Envelope)
	if err != nil {
		return api.VaultScopeState{}, err
	}
	scope, err := environmente2ee.ParseVaultScope(raw, writerPublic)
	clear(writerPublic)
	if err != nil {
		return api.VaultScopeState{}, err
	}
	state := api.VaultScopeState{
		WorkspaceID: scope.Claims.WorkspaceID,
		OwnerKind:   kind, OwnerID: owner, MachineID: machine,
		KeyEpoch: scope.Claims.KeyEpoch, Revision: scope.Claims.Revision,
		DocumentID: scope.ID.String(), Envelope: in.Envelope,
	}
	// The writer binding is authenticated by the local key inventory.
	state.WriterPublic = base64.RawURLEncoding.EncodeToString(scopeWriterPublic(keys.WriterSeed))
	if c.scopes == nil {
		c.scopes = make(map[string]api.VaultScopeState)
	}
	c.scopes[commandVaultScopeKey(kind, owner, machine)] = state
	return state, nil
}

func scopeWriterPublic(seed []byte) []byte {
	signer := ed25519.NewKeyFromSeed(seed)
	defer clear(signer)
	return append([]byte(nil), signer.Public().(ed25519.PublicKey)...)
}

func (c *commandVaultControl) GetVaultSharing(context.Context, string) (api.VaultSharingState, error) {
	return api.VaultSharingState{}, errors.New("unexpected GetVaultSharing")
}
func (c *commandVaultControl) GetVaultTeam(_ context.Context, team string) (api.VaultTeamState, error) {
	return api.VaultTeamState{TeamID: team, KeyEpoch: 1, Members: []api.VaultTeamMember{{AccountID: commandVaultAccount, MembershipGeneration: 1, Role: "owner", Active: true, GrantEpoch: 1, EnvPermission: "write"}}}, nil
}
func (c *commandVaultControl) CreateVaultTeam(context.Context, api.VaultTeamCreate) (api.VaultTeamState, error) {
	return api.VaultTeamState{}, errors.New("unexpected CreateVaultTeam")
}
func (c *commandVaultControl) GrantVaultTeamMember(context.Context, string, api.VaultMemberGrant) (api.VaultTeamState, error) {
	return api.VaultTeamState{}, errors.New("unexpected GrantVaultTeamMember")
}
func (c *commandVaultControl) RotateVaultTeam(context.Context, string, api.VaultTeamRotate) (api.VaultTeamState, error) {
	return api.VaultTeamState{}, errors.New("unexpected RotateVaultTeam")
}
func (c *commandVaultControl) GetVaultGrants(context.Context) ([]api.VaultGrantState, error) {
	return []api.VaultGrantState{}, nil
}
func (c *commandVaultControl) AckVaultGrant(context.Context, string, string) error {
	return errors.New("unexpected AckVaultGrant")
}

type commandVaultFixture struct {
	manager environmentmanager.PasswordVault
	control *commandVaultControl
	store   config.ProfileStore
	secrets *commandVaultSecureStore
}

func newCommandVaultFixture(t *testing.T) commandVaultFixture {
	t.Helper()
	root := shorttemp.Dir(t)
	secrets := &commandVaultSecureStore{values: make(map[string]string)}
	store := config.ProfileStore{Path: filepath.Join(root, "profiles.json"), Secrets: secrets}
	control := &commandVaultControl{store: store, scopes: make(map[string]api.VaultScopeState)}
	t.Cleanup(func() {
		for _, envelope := range control.envelopes {
			clear(envelope)
		}
	})
	return commandVaultFixture{
		manager: environmentmanager.PasswordVault{WorkspaceID: "personal", Client: control, Store: store, Issuer: commandVaultIssuer, AccountID: commandVaultAccount},
		control: control,
		store:   store,
		secrets: secrets,
	}
}

func installPasswordVaultCommandDependencies(t *testing.T, manager environmentmanager.PasswordVault, prompts map[string][][]byte) context.Context {
	t.Helper()
	positions := make(map[string]int)
	return withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.passwordVault = func(*cobra.Command) (environmentmanager.PasswordVault, error) {
			return manager, nil
		}
		d.passwordPrompt = func(_ *cobra.Command, title string) ([]byte, error) {
			values := prompts[title]
			position := positions[title]
			if position >= len(values) {
				return nil, fmt.Errorf("unexpected password prompt %q", title)
			}
			positions[title] = position + 1
			return bytes.Clone(values[position]), nil
		}
	})
}

func executePasswordVaultCommand(t *testing.T, ctx context.Context, args ...string) (string, string, error) {
	t.Helper()
	root := environmentVariablesCobraCommand()
	root.SetArgs(append([]string(nil), args...))
	var output, errorsOutput bytes.Buffer
	root.SetIn(strings.NewReader(""))
	root.SetOut(&output)
	root.SetErr(&errorsOutput)
	err := root.ExecuteContext(ctx)
	return output.String(), errorsOutput.String(), err
}

func readCommandRecoveryFile(t *testing.T, path string) ([]byte, os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	value, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(value) == 0 || value[len(value)-1] != '\n' {
		t.Fatalf("recovery file is not newline terminated: %q", value)
	}
	if runtime.GOOS == "windows" { // privacy is a protected DACL there, and Perm() always says 0666
		atomicfiletest.RequireOwnerOnly(t, path, 0o600)
		return bytes.TrimSuffix(value, []byte{'\n'}), 0o600
	}
	return bytes.TrimSuffix(value, []byte{'\n'}), info.Mode().Perm()
}

func assertCommandVaultNoSecret(t *testing.T, secrets *commandVaultSecureStore, values ...[]byte) {
	t.Helper()
	for _, stored := range secrets.snapshot() {
		for _, value := range values {
			if len(value) > 0 && strings.Contains(stored, string(value)) {
				t.Fatalf("recovery credential was persisted in secure custody")
			}
		}
	}
}

func TestPasswordVaultCommandSavesRecoveryBeforePublicationAndHidesCode(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	path := filepath.Join(shorttemp.Dir(t), "recovery-code.txt")
	password := []byte("command master password")
	defer clear(password)
	var code []byte
	publicationSawFile := false
	fixture.control.beforePut = func(_ []byte) error {
		stored, mode := readCommandRecoveryFile(t, path)
		code = bytes.Clone(stored)
		publicationSawFile = mode == 0o600
		return nil
	}
	ctx := installPasswordVaultCommandDependencies(t, fixture.manager, map[string][][]byte{
		"Environment password":         [][]byte{password},
		"Confirm environment password": [][]byte{password},
	})
	stdout, stderr, err := executePasswordVaultCommand(t, ctx, "init", "--recovery-file", path)
	if err != nil {
		t.Fatal(err)
	}
	if fixture.control.hostRefreshes != 0 {
		t.Fatal("initialization asked for scopes and grants that a new vault cannot have")
	}
	defer clear(code)
	if len(code) == 0 || !publicationSawFile || !strings.Contains(stdout, "Variables are set up and unlocked") {
		t.Fatalf("publicationSawFile=%t code=%q stdout=%q", publicationSawFile, code, stdout)
	}
	if strings.Contains(stdout, string(code)) || strings.Contains(stderr, string(code)) {
		t.Fatalf("recovery code leaked in command output: stdout=%q stderr=%q", stdout, stderr)
	}
	fileCode, mode := readCommandRecoveryFile(t, path)
	if !bytes.Equal(fileCode, code) || mode != 0o600 {
		t.Fatalf("recovery file code/mode mismatch: code=%q mode=%o", fileCode, mode)
	}
	clear(fileCode)
	assertCommandVaultNoSecret(t, fixture.secrets, code)
}

func TestPasswordVaultCommandCommitErrorRetainsCodeAndResumeRetriesExactBytes(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	path := filepath.Join(shorttemp.Dir(t), "recovery-code.txt")
	password := []byte("command master password")
	defer clear(password)
	fixture.control.failAfterCommit = true
	ctx := installPasswordVaultCommandDependencies(t, fixture.manager, map[string][][]byte{
		"Environment password":         [][]byte{password},
		"Confirm environment password": [][]byte{password},
	})
	stdout, stderr, err := executePasswordVaultCommand(t, ctx, "init", "--recovery-file", path)
	if err == nil || !strings.Contains(err.Error(), "retain the new recovery file") || !strings.Contains(err.Error(), "pb env resume") {
		t.Fatalf("commit error=%v; want actionable custody/resume guidance", err)
	}
	if fixture.control.hostRefreshes != 0 {
		t.Fatal("unconfirmed initialization refreshed recipients before publication recovery")
	}
	code, mode := readCommandRecoveryFile(t, path)
	defer clear(code)
	if mode != 0o600 || strings.Contains(stdout, string(code)) || strings.Contains(stderr, string(code)) || strings.Contains(err.Error(), string(code)) {
		t.Fatalf("recovery code leaked or file mode changed: mode=%o stdout=%q stderr=%q err=%v", mode, stdout, stderr, err)
	}
	pending, err := fixture.store.LoadPasswordVault(commandVaultIssuer, commandVaultAccount)
	if err != nil {
		t.Fatal(err)
	}
	if pending.Pending == nil {
		pending.Clear()
		t.Fatal("commit error discarded pending successor")
	}
	pendingEnvelope := bytes.Clone(pending.Pending.Envelope)
	pendingHead := pending.Pending.Head
	pending.Clear()
	assertCommandVaultNoSecret(t, fixture.secrets, code)

	stdout, stderr, err = executePasswordVaultCommand(t, ctx, "resume")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout, string(code)) || strings.Contains(stderr, string(code)) || len(fixture.control.envelopes) != 2 || !bytes.Equal(fixture.control.envelopes[0], fixture.control.envelopes[1]) || !bytes.Equal(fixture.control.envelopes[1], pendingEnvelope) {
		t.Fatalf("resume did not retry exact bytes: puts=%d stdout=%q stderr=%q", len(fixture.control.envelopes), stdout, stderr)
	}
	defer clear(pendingEnvelope)
	current, err := fixture.store.LoadPasswordVault(commandVaultIssuer, commandVaultAccount)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Clear()
	if current.Pending != nil || current.Head != pendingHead || !bytes.Equal(current.Envelope, pendingEnvelope) {
		t.Fatal("resume did not commit the exact pending successor")
	}
	assertCommandVaultNoSecret(t, fixture.secrets, code)
	fileCode, _ := readCommandRecoveryFile(t, path)
	if !bytes.Equal(fileCode, code) {
		t.Fatal("resume unexpectedly changed the recovery file")
	}
	clear(fileCode)
}

func TestPasswordVaultCommandBadRecoveryLeavesVaultCustodyUnchanged(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	password := []byte("initial master password")
	defer clear(password)
	code, err := environmente2ee.GenerateVaultRecoveryCode()
	if err != nil {
		t.Fatal(err)
	}
	defer clear(code)
	if err := fixture.manager.InitializeWithRecovery(context.Background(), password, code); err != nil {
		t.Fatal(err)
	}
	initial, err := fixture.store.LoadPasswordVault(commandVaultIssuer, commandVaultAccount)
	if err != nil {
		t.Fatal(err)
	}
	defer initial.Clear()
	initialHead := initial.Head
	initialEnvelope := bytes.Clone(initial.Envelope)
	initialPayload := bytes.Clone(initial.Payload)
	defer clear(initialEnvelope)
	defer clear(initialPayload)
	initialRemote := fixture.control.state
	initialPuts := fixture.control.puts

	for _, badCode := range [][]byte{[]byte("not-a-recovery-code"), func() []byte {
		wrong, generateErr := environmente2ee.GenerateVaultRecoveryCode()
		if generateErr != nil {
			t.Fatal(generateErr)
		}
		return wrong
	}()} {
		badCode := badCode
		path := filepath.Join(shorttemp.Dir(t), "replacement-code.txt")
		newPassword := []byte("replacement master password")
		defer clear(newPassword)
		ctx := installPasswordVaultCommandDependencies(t, fixture.manager, map[string][][]byte{
			"Recovery code":                    [][]byte{badCode},
			"New environment password":         [][]byte{newPassword},
			"Confirm new environment password": [][]byte{newPassword},
		})
		stdout, stderr, commandErr := executePasswordVaultCommand(t, ctx, "recover", "--recovery-file", path)
		if commandErr == nil || !strings.Contains(commandErr.Error(), "retain the new recovery file") || strings.Contains(stdout, string(badCode)) || strings.Contains(stderr, string(badCode)) || strings.Contains(commandErr.Error(), string(badCode)) {
			t.Fatalf("bad code command result: err=%v stdout=%q stderr=%q", commandErr, stdout, stderr)
		}
		replacement, _ := readCommandRecoveryFile(t, path)
		assertCommandVaultNoSecret(t, fixture.secrets, badCode, replacement)
		clear(replacement)
		current, loadErr := fixture.store.LoadPasswordVault(commandVaultIssuer, commandVaultAccount)
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		if current.Pending != nil || current.Head != initialHead || !bytes.Equal(current.Envelope, initialEnvelope) || !bytes.Equal(current.Payload, initialPayload) {
			current.Clear()
			t.Fatal("bad recovery mutated local vault custody")
		}
		current.Clear()
		if fixture.control.puts != initialPuts || fixture.control.state != initialRemote {
			t.Fatal("bad recovery reached or changed remote custody")
		}
		if !bytes.Equal(badCode, []byte("not-a-recovery-code")) {
			clear(badCode)
		}
	}
}

func TestPasswordVaultResetNeedsConfirmationBeforePrompt(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	prompted := false
	ctx := withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.passwordVault = func(*cobra.Command) (environmentmanager.PasswordVault, error) {
			return fixture.manager, nil
		}
		d.passwordPrompt = func(*cobra.Command, string) ([]byte, error) {
			prompted = true
			return nil, errors.New("unexpected password prompt")
		}
	})
	_, _, err := executePasswordVaultCommand(t, ctx, "reset")
	if err == nil {
		t.Fatalf("reset confirmation error=%v", err)
	}
	if prompted {
		t.Fatal("reset requested a password before it was confirmed")
	}
	if _, err := fixture.store.LoadPasswordVault(commandVaultIssuer, commandVaultAccount); !errors.Is(err, config.ErrSecretNotFound) {
		t.Fatalf("invalid reset changed local custody: %v", err)
	}
}

func TestPasswordVaultRemoveDeletesOnlyLocalCustodyAfterTypedConfirmation(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	password := []byte("local custody password")
	defer clear(password)
	if err := fixture.manager.InitializeWithRecovery(context.Background(), password, nil); err != nil {
		t.Fatal(err)
	}
	remoteBefore := fixture.control.state
	ctx := withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.passwordVault = func(*cobra.Command) (environmentmanager.PasswordVault, error) {
			return fixture.manager, nil
		}
	})
	if _, _, err := executePasswordVaultCommand(t, ctx, "remove"); err == nil {
		t.Fatal("remove without --yes unexpectedly succeeded")
	}
	local, err := fixture.store.LoadPasswordVault(commandVaultIssuer, commandVaultAccount)
	if err != nil {
		t.Fatalf("unconfirmed remove changed local custody: %v", err)
	}
	local.Clear()
	stdout, _, err := executePasswordVaultCommand(t, ctx, "remove", "--yes")
	if err != nil || !strings.Contains(stdout, "The variables themselves were not changed") {
		t.Fatalf("remove output=%q err=%v", stdout, err)
	}
	if _, err := fixture.store.LoadPasswordVault(commandVaultIssuer, commandVaultAccount); !errors.Is(err, config.ErrSecretNotFound) {
		t.Fatalf("local custody remains after remove: %v", err)
	}
	if fixture.control.state != remoteBefore {
		t.Fatal("local remove changed remote vault state")
	}
}

func TestPersonalRotationCancelNeedsConfirmation(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	ctx := withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.passwordVault = func(*cobra.Command) (environmentmanager.PasswordVault, error) {
			return fixture.manager, nil
		}
	})
	_, _, err := executePasswordVaultCommand(t, ctx, "rotate", "cancel")
	if err == nil {
		t.Fatalf("rotation cancel confirmation error=%v", err)
	}
	if _, err := fixture.store.LoadPasswordVault(commandVaultIssuer, commandVaultAccount); !errors.Is(err, config.ErrSecretNotFound) {
		t.Fatalf("unconfirmed cancel changed local vault custody: %v", err)
	}
}

var _ environmentmanager.PasswordVaultClient = (*commandVaultControl)(nil)
var _ config.EnvironmentSecureSecretStore = (*commandVaultSecureStore)(nil)

func TestPasswordVaultUnlockRefreshesRecipientsAndKeepsPendingRecovery(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	password := []byte("refresh master password")
	defer clear(password)
	if err := fixture.manager.InitializeWithRecovery(context.Background(), password, nil); err != nil {
		t.Fatal(err)
	}
	if err := fixture.manager.Store.LockPasswordVault(fixture.manager.Issuer, fixture.manager.AccountID); err != nil {
		t.Fatal(err)
	}
	ctx := installPasswordVaultCommandDependencies(t, fixture.manager, map[string][][]byte{"Environment password": {password}})
	stdout, stderr, err := executePasswordVaultCommand(t, ctx, "unlock")
	if err != nil || fixture.control.hostRefreshes != 1 || !strings.Contains(stdout, "unlocked on this machine") {
		t.Fatalf("refreshes=%d err=%v stdout=%q stderr=%q", fixture.control.hostRefreshes, err, stdout, stderr)
	}
	private := errors.New("PRIVATE_REFRESH_TRANSPORT")
	fixture.control.hostRefreshError = private
	_, _, err = executePasswordVaultCommand(t, ctx, "resume")
	var pending *envHostRefreshFailure
	if !errors.As(err, &pending) || !errors.Is(err, private) || fixture.control.hostRefreshes != 2 {
		t.Fatal("resume did not retain recipient refresh failure")
	}
	message := userFacingError(err)
	result := classifyCLIJSONError(err)
	if strings.Contains(message, "PRIVATE") || !strings.Contains(message, "pb env resume") || result.Code != "env_recipient_refresh_pending" || result.StateChanged != true || !result.Retryable {
		t.Fatalf("unsafe pending refresh=%#v", result)
	}
	fixture.control.hostRefreshError = nil
	if _, _, err = executePasswordVaultCommand(t, ctx, "resume"); err != nil || fixture.control.hostRefreshes != 3 {
		t.Fatal("recipient refresh did not recover")
	}
}

func (c *commandVaultControl) GetVaultPersonalScopes(context.Context) (api.VaultPersonalScopes, error) {
	c.hostRefreshes++
	out := api.VaultPersonalScopes{Scopes: []api.VaultScopeState{}}
	for _, scope := range c.scopes {
		if scope.OwnerKind == "personal" {
			out.Scopes = append(out.Scopes, scope)
		}
	}
	return out, c.hostRefreshError
}
func (c *commandVaultControl) VaultLayerRecipients(_ context.Context, source api.VaultLayerCoordinate) ([]api.VaultLayerRecipient, error) {
	c.sourceRefreshes = append(c.sourceRefreshes, source)
	return []api.VaultLayerRecipient{}, c.hostRefreshError
}
func (c *commandVaultControl) PutVaultLayer(context.Context, string, string, api.VaultLayerPut) (api.VaultLayerDelivery, error) {
	return api.VaultLayerDelivery{}, errors.New("unexpected layer publication without recipients")
}

type uninitializedPickerTeamControl struct {
	*commandVaultControl
	teamReads int
}

func (c *uninitializedPickerTeamControl) GetVaultTeam(context.Context, string) (api.VaultTeamState, error) {
	c.teamReads++
	return api.VaultTeamState{}, &api.APIError{Status: 404}
}

func TestEnvironmentVariablePrivateTeamPickerWorksWithoutSharedInitialization(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	control := &uninitializedPickerTeamControl{commandVaultControl: fixture.control}
	fixture.manager.Client = control
	if err := fixture.manager.InitializeWithRecovery(context.Background(), []byte("picker-test-password"), nil); err != nil {
		t.Fatal(err)
	}
	fixture.manager.WorkspaceID = "team_1"
	for _, target := range []environmentVariableTarget{{}, {machineID: "host_1"}} {
		scope, err := environmentVariablePickerScope("team_1", commandVaultAccount, target)
		if err != nil {
			t.Fatal(err)
		}
		metadata, err := readVaultScopeMetadata(context.Background(), fixture.manager, scope)
		if err != nil {
			t.Fatal(err)
		}
		if metadata.OwnerKind != "personal" || metadata.OwnerID != commandVaultAccount || metadata.MachineID != target.machineID || len(metadata.Names) != 0 {
			t.Fatalf("private scope metadata: %+v", metadata)
		}
	}
	if control.teamReads != 0 {
		t.Fatal("private scopes depended on shared Team initialization")
	}
}

func commandVaultRecordKey(coordinate api.VaultLayerCoordinate) string {
	return coordinate.WorkspaceID + "\x00" + commandVaultScopeKey(coordinate.OwnerKind, coordinate.OwnerID, coordinate.MachineID)
}
func (c *commandVaultControl) VaultRecords(_ context.Context, coordinate api.VaultLayerCoordinate, _ uint64) (api.VaultRecordsResult, error) {
	result := c.records[commandVaultRecordKey(coordinate)]
	result.Records = append([]api.VaultRecordState{}, result.Records...)
	return result, nil
}
func (c *commandVaultControl) GetVaultRecord(_ context.Context, coordinate api.VaultLayerCoordinate, id string) (api.VaultRecordState, error) {
	for _, record := range c.records[commandVaultRecordKey(coordinate)].Records {
		if record.RecordID == id {
			return record, nil
		}
	}
	return api.VaultRecordState{}, &api.APIError{Status: 404}
}
func (c *commandVaultControl) PutVaultRecords(_ context.Context, coordinate api.VaultLayerCoordinate, in api.VaultRecordsPut) (api.VaultRecordsWritten, error) {
	local, err := c.store.LoadPasswordVault(commandVaultIssuer, commandVaultAccount)
	if err != nil {
		return api.VaultRecordsWritten{}, err
	}
	defer local.Clear()
	var staged api.VaultRecordsPut
	if local.Operation == nil || local.Operation.Kind != "records-put" || local.Operation.WorkspaceID != coordinate.WorkspaceID || local.Operation.OwnerKind != coordinate.OwnerKind || local.Operation.OwnerID != coordinate.OwnerID || local.Operation.MachineID != coordinate.MachineID || json.Unmarshal(local.Operation.Request, &staged) != nil || !reflect.DeepEqual(staged, in) {
		return api.VaultRecordsWritten{}, errors.New("record operation not exactly staged")
	}
	keys, err := environmente2ee.ParseVaultKeys(local.Payload)
	if err != nil {
		return api.VaultRecordsWritten{}, err
	}
	defer keys.Clear()
	writer := scopeWriterPublic(keys.WriterSeed)
	defer clear(writer)
	key := commandVaultRecordKey(coordinate)
	prior := c.records[key]
	next := api.VaultRecordsResult{Sequence: prior.Sequence + 1, Records: append([]api.VaultRecordState{}, prior.Records...)}
	out := api.VaultRecordsWritten{Sequence: next.Sequence}
	for _, mutation := range in.Records {
		raw, err := base64.RawURLEncoding.Strict().DecodeString(mutation.Envelope)
		if err != nil {
			return out, err
		}
		record, err := environmente2ee.ParseVaultRecord(raw, writer)
		if err != nil {
			return out, err
		}
		claims := record.Claims
		if claims.WorkspaceID != coordinate.WorkspaceID || claims.OwnerKind != coordinate.OwnerKind || claims.OwnerID != coordinate.OwnerID || claims.MachineID != coordinate.MachineID || claims.Revision != mutation.ExpectedRevision+1 {
			return out, errors.New("incorrect record namespace or revision")
		}
		state := api.VaultRecordState{WorkspaceID: claims.WorkspaceID, OwnerKind: claims.OwnerKind, OwnerID: claims.OwnerID, MachineID: claims.MachineID, KeyEpoch: claims.KeyEpoch, RecordID: claims.RecordID, Revision: claims.Revision, Deleted: claims.Deleted, Sequence: next.Sequence, DocumentID: record.ID.String(), WriterPublic: base64.RawURLEncoding.EncodeToString(writer), Envelope: mutation.Envelope}
		index := -1
		for i, old := range next.Records {
			if old.RecordID == state.RecordID {
				index = i
				if old.Revision != mutation.ExpectedRevision {
					return out, &api.APIError{Status: 409, Code: "version_conflict"}
				}
			}
		}
		if index < 0 && mutation.ExpectedRevision != 0 {
			return out, &api.APIError{Status: 409, Code: "version_conflict"}
		}
		if index < 0 {
			next.Records = append(next.Records, state)
		} else {
			next.Records[index] = state
		}
	}
	if c.records == nil {
		c.records = map[string]api.VaultRecordsResult{}
	}
	c.records[key] = next
	c.recordRequests = append(c.recordRequests, in)
	return out, nil
}

func TestVaultUnlockWithTheWrongPasswordSaysSo(t *testing.T) {
	got := vaultCredentialCommandError(fmt.Errorf("unlock: %w", environmente2ee.ErrVaultUnlock))
	if !errors.Is(got, environmente2ee.ErrVaultUnlock) || !strings.Contains(got.Error(), "pb env recover") {
		t.Fatalf("wrong password = %v, want password guidance", got)
	}
	// A wrong password is the person's to mend: not a bug of pb, and nothing changed.
	if kind := classifyCommandFailure(got).kind; kind != commandRejected {
		t.Fatalf("wrong password classified as %v", kind)
	}
	mixed := errors.Join(environmente2ee.ErrVaultUnlock, syscall.EIO)
	if vaultCredentialCommandError(mixed) != mixed {
		t.Fatal("an I/O failure was reported as a wrong password")
	}
}

func TestNewPasswordNamesThePasskeyItRefused(t *testing.T) {
	said := vaultPasskeyRefusal(errors.Join(errors.New("password"), &environmente2ee.VaultPasskeyError{Name: "Mac"}))
	if !strings.Contains(said, `"Mac"`) || !strings.Contains(said, "not changed") || !strings.Contains(said, "Remove it in the console") {
		t.Fatal(said)
	}
	if vaultPasskeyRefusal(environmentmanager.ErrVaultPasskeysChanged) == "" || vaultPasskeyRefusal(errors.New("other")) != "" || vaultPasskeyRefusal(nil) != "" {
		t.Fatal("a refusal was mistaken")
	}
}
