package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/recording"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/spf13/cobra"
)

// Refusals pb finds itself while it sets up the recording key; the machine's are shared/recording's.
const (
	recordingNeedsVault       = "recording_vault_required"
	recordingNeedsAdmin       = "recording_key_admin_required"
	recordingNeedsViewer      = "recording_viewer_required"
	recordingNeedsViewerVault = "recording_viewer_vault_required"
	recordingSessionGone      = "recording_session_gone"
)

// recordingRefusals says each reason a recording did not start or stop, and what to do. Only reasons that a team
// machine alone can have name a team.
var recordingRefusals = map[string]string{
	wire.ErrorTeamPlanRequired: "This team's plan does not include recordings. Move the team to the Teams plan to record its machines.",
	wire.ErrorOff:              "This team is suspended. Contact support.",
	wire.ErrorForbidden:        "Only a team owner or admin can do that on this machine. Ask one of them.",
	wire.ErrorOwnerOnly:        "Only this machine's owner can record it.",
	wire.ErrorKeyUnavailable:   "There is no recording key yet, and Paperboat cannot be reached to set it up. Try again in a minute.",
	wire.ErrorPolicyPending:    "The machine has not picked up its recording settings yet. Check that it is online, then try again in a minute.",
	wire.ErrorKeyUnverified:    "The machine cannot verify the current recording key, so it does not record. If nobody replaced that key on purpose, treat it as a security problem.",
	wire.ErrorStorage:          "The machine could not write the recording to its disk. Free some space there, then try again.",
	wire.ErrorUnavailable:      "Paperboat on the machine cannot record right now. Run `pb doctor` there.",
	wire.ErrorActive:           "This session is already being recorded.",
	wire.ErrorInactive:         "This session is not being recorded.",
	wire.ErrorWorkspaceUnknown: "This machine cannot tell which team this is for, or the team you named does not allow it here. Name a team that does with --workspace.",
	recordingSessionGone:       "The session is gone or you are no longer attached to it.",
	recordingNeedsVault:        "Recordings are end-to-end encrypted and need an environment password. Run `pb env init` in a terminal, then try again.",
	recordingNeedsAdmin:        "This machine's team has no recording key yet. A team owner or admin creates it by recording once.",
	recordingNeedsViewer:       "Nobody in this team can replay recordings yet. Under Access in the console, add a rule allowing \"Replay recordings\", then try again.",
	recordingNeedsViewerVault:  "Nobody who may replay this team's recordings has an environment password yet. One of them runs `pb env init`, then try again.",
}

// addRecordFlag adds --record to a command that opens a terminal.
func addRecordFlag(command *cobra.Command) {
	command.Flags().Bool("record", false, "record this terminal, or do not open it")
}

// printRecorded says how to play what --record recorded.
func printRecorded(stderr io.Writer, recordingID string) {
	if recordingID != "" {
		fmt.Fprintln(stderr, "Recorded. Play it: pb recordings play "+recordingID)
	}
}

// recordingRefused is a refusal with one of recordingRefusals' codes: a state to act on, never a failure to report.
func recordingRefused(code string) error {
	return &localapi.RemoteError{StatusCode: http.StatusConflict, Code: code, Message: recordingRefusals[code]}
}

// recordingKeyClient is the part of the API client that sets up a recording key.
type recordingKeyClient interface {
	GetUserMachine(context.Context, string) (api.UserMachine, error)
	RecordingKeyState(context.Context, string) (wire.KeyState, error)
	ReplaceRecordingKey(context.Context, string, wire.KeyCreate) (wire.Key, error)
}

// recordingWorkspaceClient resolves sessionID's own workspace through an unscoped lookup and returns a client bound to
// it. With allowOfflineMissing, an offline session the server does not know yet keeps client and its workspace.
func recordingWorkspaceClient(ctx context.Context, client *api.Client, sessionID string, allowOfflineMissing bool) (*api.Client, string, error) {
	unscoped, err := client.ForWorkspace("")
	if err != nil {
		return nil, "", err
	}
	opened, err := unscoped.TerminalSharing(ctx, sessionID)
	if allowOfflineMissing && resolver.IsOfflineTerminalSessionID(sessionID) && apiErrorCode(err) == "terminal_session_not_found" {
		return client, client.Workspace(), nil
	}
	if err != nil {
		return nil, "", err
	}
	workspace := firstNonEmpty(opened.OwnerTeamID, wire.PersonalWorkspace)
	bound, err := client.ForWorkspace(workspace)
	if err != nil {
		return nil, "", err
	}
	return bound, workspace, nil
}

// connectRecordingWorkspace returns the client and workspace openRecorded uses: for an existing terminal (not created
// by this command), its own workspace; for a created one, or an offline one the server does not know yet, client's.
func connectRecordingWorkspace(ctx context.Context, client *api.Client, createdSessionID, existingSessionID string, err error) (*api.Client, string, error) {
	if createdSessionID != "" || existingSessionID == "" || !wire.SetupRefusal(execRecordingRefusal(err)) {
		return client, client.Workspace(), nil
	}
	return recordingWorkspaceClient(ctx, client, existingSessionID, true)
}

// setUpRecording follows a start in workspace (personal or a team id) the machine refused with a wire.SetupRefusal: it makes the workspace's first recording
// key when there is none, then starts again while the machine picks the key up from its policy event. It returns the
// last refusal, "" once the recording started.
func setUpRecording(command *cobra.Command, client recordingKeyClient, machineID, workspace, refusal string, start func() (string, error)) (string, error) {
	if err := ensureRecordingKey(command, client, machineID, workspace, refusal); err != nil {
		return "", err
	}
	for attempt := 0; attempt < 10 && wire.SetupRefusal(refusal); attempt++ {
		select {
		case <-command.Context().Done():
			return "", command.Context().Err()
		case <-time.After(time.Second):
		}
		var err error
		if refusal, err = start(); err != nil {
			return "", err
		}
	}
	if wire.SetupRefusal(refusal) {
		refusal = wire.ErrorPolicyPending // the server has the key and allows recording: only the machine is behind
	}
	return refusal, nil
}

// openRecorded finishes the open of a --record terminal whose first try ended with err. A refusal the key setup may
// lift drops the refused session, sets the key up and opens again; any refusal left is exit status 125, as for pb exec
// --record, and no shell started.
func openRecorded(command *cobra.Command, client recordingKeyClient, machineID, workspace string, err error, drop func(), open func() error) error {
	if refusal := execRecordingRefusal(err); wire.SetupRefusal(refusal) {
		drop()
		refusal, setupErr := setUpRecording(command, client, machineID, workspace, refusal, func() (string, error) {
			err = open()
			return execRecordingRefusal(err), nil
		})
		if setupErr != nil {
			return execCommandFailure{cause: setupErr, code: 125}
		}
		if refusal != "" {
			err = recordingRefused(refusal)
		}
	}
	if execRecordingRefusal(err) != "" {
		return execCommandFailure{cause: err, code: 125}
	}
	return err
}

// ensureRecordingKey makes generation 1 of workspace's key as the console does (console/lib/recordings.ts ensureRecordingKey); the server
// decides who may.
func ensureRecordingKey(command *cobra.Command, client recordingKeyClient, machineID, workspace, refusal string) error {
	ctx := command.Context()
	machine, err := client.GetUserMachine(ctx, machineID)
	if api.Unreachable(err) {
		return recordingRefused(refusal)
	}
	if err != nil {
		return err
	}
	workspace = firstNonEmpty(machine.OwnerTeamID, workspace, wire.PersonalWorkspace) // a team's machine has only that team
	state, err := client.RecordingKeyState(ctx, workspace)
	if err != nil {
		return recordingKeyRefusal(err)
	}
	// Someone else's personal machine is reached only through a team, whose admin makes its key.
	if workspace == wire.PersonalWorkspace && (len(state.Viewers) != 1 || state.Viewers[0].AccountID != machine.OwnerAccount) {
		if refusal == wire.ErrorKeyUnavailable {
			refusal = recordingNeedsAdmin
		}
		return recordingRefused(refusal)
	}
	if state.Key != nil {
		return nil
	}
	if !state.CanCreate {
		return recordingRefused(recordingNeedsAdmin)
	}
	if len(state.Viewers) == 0 {
		return recordingRefused(recordingNeedsViewer)
	}
	if !recordingViewerHasVault(state) {
		if err := createRecordingVault(command, state); err != nil {
			return err
		}
		if state, err = client.RecordingKeyState(ctx, workspace); err != nil {
			return recordingKeyRefusal(err)
		}
		if state.Key != nil {
			return nil
		}
	}
	scope := workspace
	if workspace == wire.PersonalWorkspace {
		scope = wire.PersonalScope(machine.OwnerAccount)
	}
	made, err := recording.CreateKey(scope, state.Viewers)
	if err != nil {
		return fmt.Errorf("make the recording key: %w", err)
	}
	_, err = client.ReplaceRecordingKey(ctx, workspace, made)
	var refused *api.APIError
	if errors.As(err, &refused) && refused.Code == wire.ErrorKeyConflict {
		// Someone else made the key first: the machine records with theirs.
		if state, err = client.RecordingKeyState(ctx, workspace); err == nil && state.Key == nil {
			return refused
		}
	}
	return recordingKeyRefusal(err)
}

func recordingViewerHasVault(state wire.KeyState) bool {
	for _, viewer := range state.Viewers {
		if len(viewer.SharingPublicKey) > 0 {
			return true
		}
	}
	return false
}

// createRecordingVault makes this account's ENV vault, which opens recordings, asking for its password once.
func createRecordingVault(command *cobra.Command, state wire.KeyState) error {
	vault, err := envDependenciesOf(command.Context()).passwordVault(command)
	if err != nil {
		return err
	}
	viewer := false
	for _, v := range state.Viewers {
		viewer = viewer || v.AccountID == vault.AccountID
	}
	if !viewer {
		return recordingRefused(recordingNeedsViewerVault) // this account's vault could not open the team's recordings
	}
	if jsonOutputRequested(command) || !envDependenciesOf(command.Context()).promptTerminal(command) {
		return recordingRefused(recordingNeedsVault)
	}
	fmt.Fprintln(command.ErrOrStderr(), "Recordings are end-to-end encrypted. Choose an environment password to open them.")
	password, err := vaultPasswordForOperation(command, "Environment password", true)
	if err != nil {
		return err
	}
	defer clear(password)
	return vault.InitializeWithRecovery(command.Context(), password, nil)
}

// recordingKeyRefusal words the server's typed refusals of the recording key as the machine's.
func recordingKeyRefusal(err error) error {
	var refused *api.APIError
	if errors.As(err, &refused) {
		switch refused.Code {
		case wire.ErrorTeamPlanRequired:
			return recordingRefused(wire.ErrorTeamPlanRequired)
		case wire.ErrorForbidden:
			return recordingRefused(recordingNeedsAdmin)
		case wire.ErrorNotFound:
			return recordingRefused(wire.ErrorOff)
		}
	}
	return err
}
