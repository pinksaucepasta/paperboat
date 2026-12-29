package main

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/recording"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/spf13/cobra"
)

// fakeRecordingKeys is the server's side of the recording key: one machine, one workspace.
type fakeRecordingKeys struct {
	machine api.UserMachine
	state   func() (wire.KeyState, error)
	asked   []string // workspaces
	made    []wire.KeyCreate
	refuse  error
}

func (f *fakeRecordingKeys) GetUserMachine(context.Context, string) (api.UserMachine, error) {
	return f.machine, nil
}
func (f *fakeRecordingKeys) RecordingKeyState(_ context.Context, workspace string) (wire.KeyState, error) {
	f.asked = append(f.asked, workspace)
	return f.state()
}
func (f *fakeRecordingKeys) ReplaceRecordingKey(_ context.Context, _ string, made wire.KeyCreate) (wire.Key, error) {
	if f.refuse != nil {
		return wire.Key{}, f.refuse
	}
	f.made = append(f.made, made)
	return made.Key, nil
}

func recordingSetupCommand(ctx context.Context) (*cobra.Command, *bytes.Buffer) {
	command, stderr := &cobra.Command{Use: "exec"}, &bytes.Buffer{}
	command.Flags().Bool("json", false, "")
	command.SetIn(strings.NewReader(""))
	command.SetErr(stderr)
	command.SetContext(ctx)
	return command, stderr
}

var (
	personalMachine = api.UserMachine{ID: "m1", Ownership: "personal", OwnerAccount: commandVaultAccount}
	teamMachine     = api.UserMachine{ID: "m1", Ownership: "team", OwnerTeamID: "team_1"}
)

// A personal machine without a key: pb asks for an environment password once, makes the key for that vault and starts again
// until the machine has the key.
func TestRecordingSetUpFromPbThenRecords(t *testing.T) {
	fixture := newCommandVaultFixture(t)
	keys := &fakeRecordingKeys{machine: personalMachine}
	keys.state = func() (wire.KeyState, error) {
		viewer := wire.Viewer{AccountID: commandVaultAccount}
		// No vault yet the first time: the viewer then has no sharing key.
		_ = fixture.manager.WithUnlockedKeys(t.Context(), func(unlocked *environmente2ee.VaultKeys) error {
			private, err := hybridkemtest.KeyOf(unlocked.SharingPrivate)
			if err == nil {
				viewer.SharingPublicKey = private.Public
			}
			return err
		})
		return wire.KeyState{CanCreate: true, Viewers: []wire.Viewer{viewer}}, nil
	}
	password := []byte("recording password")
	ctx := installPasswordVaultCommandDependencies(t, fixture.manager, map[string][][]byte{"Environment password": {password}, "Confirm environment password": {password}})
	ctx = withEnvDependencies(ctx, func(d *envDependencies) { d.promptTerminal = func(*cobra.Command) bool { return true } })
	command, stderr := recordingSetupCommand(ctx)
	starts := 0
	refusal, err := setUpRecording(command, keys, "m1", wire.PersonalWorkspace, wire.ErrorKeyUnavailable, func() (string, error) {
		if starts++; starts == 1 {
			return wire.ErrorKeyUnavailable, nil // the machine has not heard of the key yet
		}
		return "", nil
	})
	if err != nil || refusal != "" || starts != 2 {
		t.Fatalf("refusal %q, %v after %d starts", refusal, err, starts)
	}
	if stderr.String() != "Recordings are end-to-end encrypted. Choose an environment password to open them.\n" {
		t.Fatalf("stderr %q", stderr.String())
	}
	if len(keys.made) != 1 || len(keys.made[0].Grants) != 1 || !slices.Equal(keys.asked, []string{"personal", "personal"}) {
		t.Fatalf("made %d keys, asked %v", len(keys.made), keys.asked)
	}
	// The vault just made opens the key, under the personal scope the console and the machine use.
	if err := fixture.manager.WithUnlockedKeys(t.Context(), func(unlocked *environmente2ee.VaultKeys) error {
		_, err := recording.OpenRecordingKey(unlocked.SharingPrivate, wire.PersonalScope(commandVaultAccount), 1, keys.made[0].Grants[0].Sealed, nil, 1)
		return err
	}); err != nil {
		t.Fatalf("the vault does not open the recording key: %v", err)
	}
}

func TestRecordingKeyRefusalsNameTheOneReason(t *testing.T) {
	other := wire.Viewer{AccountID: "someone"}
	me := wire.Viewer{AccountID: commandVaultAccount}
	private, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	sealable := wire.Viewer{AccountID: "someone", SharingPublicKey: private.Public}
	for name, c := range map[string]struct {
		machine  api.UserMachine
		state    wire.KeyState
		stateErr error
		refuse   error
		refusal  string
		want     string
	}{
		"no terminal to ask in":           {personalMachine, wire.KeyState{CanCreate: true, Viewers: []wire.Viewer{me}}, nil, nil, wire.ErrorKeyUnavailable, recordingNeedsVault},
		"a member may not make the key":   {teamMachine, wire.KeyState{Viewers: []wire.Viewer{me}}, nil, nil, wire.ErrorKeyUnavailable, recordingNeedsAdmin},
		"the server refuses the key":      {teamMachine, wire.KeyState{CanCreate: true, Viewers: []wire.Viewer{sealable}}, nil, &api.APIError{Status: 403, Code: wire.ErrorForbidden}, wire.ErrorKeyUnavailable, recordingNeedsAdmin},
		"nobody may replay":               {teamMachine, wire.KeyState{CanCreate: true}, nil, nil, wire.ErrorKeyUnavailable, recordingNeedsViewer},
		"no viewer has a vault":           {teamMachine, wire.KeyState{CanCreate: true, Viewers: []wire.Viewer{other}}, nil, nil, wire.ErrorKeyUnavailable, recordingNeedsViewerVault},
		"no plan":                         {teamMachine, wire.KeyState{}, &api.APIError{Status: 409, Code: wire.ErrorTeamPlanRequired}, nil, wire.ErrorTeamPlanRequired, wire.ErrorTeamPlanRequired},
		"suspended":                       {teamMachine, wire.KeyState{}, &api.APIError{Status: 404, Code: wire.ErrorNotFound}, nil, wire.ErrorOff, wire.ErrorOff},
		"someone else's personal machine": {api.UserMachine{ID: "m1", Ownership: "personal", OwnerAccount: "someone"}, wire.KeyState{CanCreate: true, Viewers: []wire.Viewer{me}}, nil, nil, wire.ErrorKeyUnavailable, recordingNeedsAdmin},
	} {
		fixture := newCommandVaultFixture(t)
		command, stderr := recordingSetupCommand(installPasswordVaultCommandDependencies(t, fixture.manager, nil))
		keys := &fakeRecordingKeys{machine: c.machine, refuse: c.refuse, state: func() (wire.KeyState, error) { return c.state, c.stateErr }}
		_, err := setUpRecording(command, keys, "m1", wire.PersonalWorkspace, c.refusal, func() (string, error) {
			t.Errorf("%s: started again", name)
			return "", nil
		})
		var refused *localapi.RemoteError
		if !errors.As(err, &refused) || refused.Code != c.want || len(keys.made) != 0 || stderr.Len() != 0 {
			t.Errorf("%s: %v (want %s), %d keys, stderr %q", name, err, c.want, len(keys.made), stderr.String())
			continue
		}
		if failure := classifyCommandFailure(err); failure.kind != commandRejected || commandFailureMessage(err, failure) != recordingRefusals[c.want] {
			t.Errorf("%s: shown as %q", name, commandFailureMessage(err, failure))
		}
	}
}

// The key is there but the machine never picks it up: pb stops waiting and says that, not that a plan or key is missing.
func TestRecordingSetUpStopsWaitingForTheMachine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		command, _ := recordingSetupCommand(t.Context())
		keys := &fakeRecordingKeys{machine: teamMachine, state: func() (wire.KeyState, error) { return wire.KeyState{Key: &wire.Key{Generation: 1}}, nil }}
		refusal, err := setUpRecording(command, keys, "m1", wire.PersonalWorkspace, wire.ErrorTeamPlanRequired, func() (string, error) { return wire.ErrorTeamPlanRequired, nil })
		if err != nil || refusal != wire.ErrorPolicyPending || len(keys.made) != 0 {
			t.Fatalf("refusal %q, %v, %d keys", refusal, err, len(keys.made))
		}
	})
}

func TestEveryRecordingRefusalHasItsOwnWords(t *testing.T) {
	seen := map[string]string{}
	for code, message := range recordingRefusals {
		if other, taken := seen[message]; taken || message == "" || strings.Contains(message, "\n") {
			t.Errorf("%s and %s say %q", code, other, message)
		}
		seen[message] = code
	}
	// What a personal machine can answer never mentions teams.
	for _, code := range []string{wire.ErrorOwnerOnly, wire.ErrorKeyUnavailable, wire.ErrorPolicyPending, wire.ErrorKeyUnverified, wire.ErrorStorage, wire.ErrorUnavailable, wire.ErrorActive, wire.ErrorInactive, recordingSessionGone, recordingNeedsVault} {
		if message := recordingRefusals[code]; message == "" || strings.Contains(strings.ToLower(message), "team") {
			t.Errorf("%s says %q", code, message)
		}
	}
}

// pb connect --record: the first recording sets the key up and opens again in a new session; a refusal the setup cannot
// lift opens nothing and exits 125; without a refusal nothing happens.
func TestConnectRecordOpensRecordedOrNotAtAll(t *testing.T) {
	refusal := func(code string) error { return &localapi.RemoteError{StatusCode: 409, Code: code} }
	failed := errors.New("no route")
	for name, c := range map[string]struct {
		first   error
		retries []error
		dropped int
		want    string // the refusal shown
		wantErr error
	}{
		"recorded at once":      {},
		"not a refusal":         {first: failed, wantErr: failed},
		"key set up":            {first: refusal(wire.ErrorKeyUnavailable), retries: []error{refusal(wire.ErrorPolicyPending), nil}, dropped: 1},
		"owner only":            {first: refusal(wire.ErrorOwnerOnly), want: wire.ErrorOwnerOnly},
		"refused after setup":   {first: refusal(wire.ErrorPolicyPending), retries: []error{refusal(wire.ErrorForbidden)}, dropped: 1, want: wire.ErrorForbidden},
		"lost while setting up": {first: refusal(wire.ErrorPolicyPending), retries: []error{failed}, dropped: 1, wantErr: failed},
	} {
		synctest.Test(t, func(t *testing.T) {
			command, _ := recordingSetupCommand(t.Context())
			keys := &fakeRecordingKeys{machine: teamMachine, state: func() (wire.KeyState, error) { return wire.KeyState{Key: &wire.Key{Generation: 1}}, nil }}
			dropped, opened := 0, 0
			err := openRecorded(command, keys, "m1", wire.PersonalWorkspace, c.first, func() { dropped++ }, func() error { opened++; return c.retries[opened-1] })
			if dropped != c.dropped || opened != len(c.retries) {
				t.Errorf("%s: dropped %d, opened %d", name, dropped, opened)
			}
			if c.want == "" {
				if err != c.wantErr {
					t.Errorf("%s: %v", name, err)
				}
				return
			}
			var refused *localapi.RemoteError
			failure, ok := err.(execCommandFailure)
			if !ok || failure.code != 125 || !errors.As(err, &refused) || refused.Code != c.want {
				t.Errorf("%s: %#v", name, err)
			}
			if message := commandFailureMessage(err, classifyCommandFailure(err)); message != recordingRefusals[c.want] {
				t.Errorf("%s: shown as %q", name, message)
			}
		})
	}
}

func TestRecordedLineNamesThePlayCommand(t *testing.T) {
	var stderr bytes.Buffer
	printRecorded(&stderr, "")
	printRecorded(&stderr, "rec_1")
	if stderr.String() != "Recorded. Play it: pb recordings play rec_1\n" {
		t.Fatalf("%q", stderr.String())
	}
}

// The owner's machine is in Personal and shared into a team at once: the key set up is the one of the workspace the
// terminal was opened in, and the other workspace's is not even read.
func TestRecordingSetUpUsesTheWorkspaceOpenedIn(t *testing.T) {
	for _, workspace := range []string{wire.PersonalWorkspace, "team-b"} {
		command, _ := recordingSetupCommand(t.Context())
		keys := &fakeRecordingKeys{machine: personalMachine, state: func() (wire.KeyState, error) {
			return wire.KeyState{Key: &wire.Key{Generation: 1}, Viewers: []wire.Viewer{{AccountID: commandVaultAccount}}}, nil
		}}
		if err := ensureRecordingKey(command, keys, "m1", workspace, wire.ErrorKeyUnavailable); err != nil || !slices.Equal(keys.asked, []string{workspace}) {
			t.Errorf("%s: asked %v, %v", workspace, keys.asked, err)
		}
	}
}
