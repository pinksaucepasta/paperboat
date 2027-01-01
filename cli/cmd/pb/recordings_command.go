package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
	"io"
	"net"
	nethttp "net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmentmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/recording"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
	"github.com/spf13/cobra"
)

// recordingsCobraCommand declares `pb recordings`: list terminal recordings (yours, or a team's) and replay or export
// one from its machine over the end-to-end encrypted machine connection.
func recordingsCobraCommand() *cobra.Command {
	group := &cobra.Command{Use: "recordings", Short: "List and replay terminal recordings", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, _ []string) error { return command.Help() }}
	list := &cobra.Command{Use: "list", Short: "List the recordings you may see", Args: commandArgs(cobra.NoArgs), RunE: actionRun(recordingsList)}
	list.Flags().String("team", "", "team whose recordings to list; defaults to the active workspace (personal: your own)")
	list.Flags().String("machine", "", "only this machine's recordings (machine id)")
	list.Flags().Bool("deleted", false, "list the deleted recordings instead")
	list.Flags().Bool("json", false, "print JSON")
	addListPaging(list)
	play := &cobra.Command{Use: "play <recording-id>", Short: "Replay a recording in this terminal", Args: commandArgs(cobra.ExactArgs(1)), RunE: actionRun(recordingsPlay)}
	play.Flags().Float64("speed", 1, "playback speed")
	play.Flags().Duration("idle-limit", 2*time.Second, "longest pause between frames")
	play.Flags().Bool("archive", false, "replay what the bucket holds, also when it is not the whole recording")
	export := &cobra.Command{Use: "export <recording-id>", Short: "Write a recording as an asciicast v2 file", Args: commandArgs(cobra.ExactArgs(1)), RunE: actionRun(recordingsExport)}
	export.Flags().StringP("output", "o", "", "file to write; standard output when omitted")
	export.Flags().Bool("archive", false, "read what the bucket holds, also when it is not the whole recording")
	for _, action := range []struct{ use, short, action string }{
		{"start [session-id]", "Start recording the terminal session you are attached to", wire.ActionStart},
		{"stop [session-id]", "Stop the recording of the terminal session you are attached to", wire.ActionStop},
	} {
		action := action
		control := &cobra.Command{Use: action.use, Short: action.short, Args: commandArgs(cobra.MaximumNArgs(1)), RunE: actionRun(func(c *command.Context) error { return recordingsControl(c, action.action) })}
		control.Flags().Bool("json", false, "print JSON")
		group.AddCommand(control)
	}
	keyGroup := &cobra.Command{Use: "key", Short: "Manage a team's recording key", Long: "Manage the team recording key that terminal recordings are sealed to. A team member who holds a copy of the current key can replace it with `pb recordings key replace`: the new key is made and signed on this computer, and machines accept it only through that signature.", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, _ []string) error { return command.Help() }}
	replace := &cobra.Command{Use: "replace", Short: "Replace the team's recording key with a new one signed by your copy of the current key", Long: "Replace the team's recording key.\n\nThe new key is made and signed here with your ENV vault: only a member who holds a copy of the current key can sign the next one, so machines follow it through the signed chain and never because the server says so. Everyone who can replay gets a copy of the new key, and older recordings stay readable through a link sealed to it. The key and its private halves never leave this computer in plaintext.\n\nNeeds the security permission on the team and an unlocked ENV vault (`pb env unlock`).", Args: commandArgs(cobra.NoArgs), RunE: actionRun(recordingsKeyReplace)}
	replace.Flags().String("team", "", "team whose key to replace; defaults to the active workspace")
	addYesFlag(replace)
	replace.Flags().Bool("json", false, "print JSON")
	reset := &cobra.Command{Use: "reset", Short: "Replace a recording key nobody holds any more; older recordings become unreadable", Long: "Reset the team's recording key when nobody holds it any more.\n\nOnly the team owner can. The new key is made here and signed with your ENV vault's writer key, the identity the ENV team-vault reset uses; machines accept it only because that signature verifies under the key they pinned for the team, never because the server says so. Everyone who can replay gets a copy of the new key. Recordings made before cannot be opened by anyone, you included: use `pb recordings key replace` instead while any member still holds the key.\n\nNeeds an unlocked ENV vault (`pb env unlock`).", Args: commandArgs(cobra.NoArgs), RunE: actionRun(recordingsKeyReset)}
	reset.Flags().String("team", "", "team whose key to reset; defaults to the active workspace")
	addYesFlag(reset)
	reset.Flags().Bool("json", false, "print JSON")
	status := &cobra.Command{Use: "status", Short: "Show the team's recording key generation, whether you hold a copy and who is waiting for one", Long: "Show the state of the team's recording key without changing it: the current generation (0 when the team has none yet; it is created when the first recording starts), whether you hold a copy of it, and which viewers with an ENV vault still wait for a copy. No key material is printed.", Args: commandArgs(cobra.NoArgs), RunE: actionRun(recordingsKeyStatus)}
	status.Flags().String("team", "", "team to show; defaults to the active workspace")
	status.Flags().Bool("json", false, "print JSON")
	keyGroup.AddCommand(status, replace, reset)
	group.AddCommand(list, play, export, recordingsShareCommand(), keyGroup)
	return group
}

// recordingsKeyReset replaces a recording key nobody holds with one signed by the owner's ENV writer key
// (recording.ResetKey); the server stores it only for the team owner, and machines accept it only on that signature.
func recordingsKeyReset(c *command.Context) error {
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	team := strings.TrimSpace(c.String("team"))
	if team == "" {
		team = client.Workspace()
	}
	if team == "" || team == wire.PersonalWorkspace {
		return localArgumentError("name the team with --team <team-id>; resetting is for teams")
	}
	parent, ok := c.Context.Value(confirmationCommandKey{}).(*cobra.Command)
	if !ok {
		return errors.New("resetting the key requires CLI command context")
	}
	if err := confirmPermanent(parent, "Reset the recording key of "+team+"? Every recording made before it becomes unreadable.", teamName(parent, team)); err != nil {
		return err
	}
	vault, err := envDependenciesOf(parent.Context()).passwordVault(parent)
	if err != nil {
		return err
	}
	state, err := client.RecordingKeyState(c.Context, team)
	if err != nil {
		return err
	}
	var request wire.KeyCreate
	err = vault.WithUnlockedKeys(c.Context, func(keys *environmente2ee.VaultKeys) (makeErr error) {
		request, makeErr = recordingKeyRequest(true, team, state, keys)
		return makeErr
	})
	if errors.Is(err, environmentmanager.ErrVaultLocked) {
		return localArgumentError("Your variables are locked on this computer. Run `pb env unlock`, then try again.")
	}
	if err != nil {
		return err
	}
	key, err := client.ReplaceRecordingKey(c.Context, team, request)
	if err != nil {
		return err
	}
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"team": team, "generation": key.Generation, "copies": len(request.Grants), "older_recordings_readable": false})
	}
	_, err = fmt.Fprintf(c.Writer, "Reset the recording key of %s: generation %d, %d members got a copy. Recordings made before cannot be opened by anyone.\n", team, key.Generation, len(request.Grants))
	return err
}

// recordingsKeyReplace makes the next generation of a team's recording key with this account's unlocked vault
// (recording.ReplaceKey) and posts it; the server stores it only when its signature verifies under the current key.
func recordingsKeyReplace(c *command.Context) error {
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	team := strings.TrimSpace(c.String("team"))
	if team == "" {
		team = client.Workspace()
	}
	if team == "" || team == wire.PersonalWorkspace {
		return localArgumentError("name the team with --team <team-id>; a personal workspace's key is replaced in the console")
	}
	parent, ok := c.Context.Value(confirmationCommandKey{}).(*cobra.Command)
	if !ok {
		return errors.New("replacing the key requires CLI command context")
	}
	if err := confirmMutation(parent, "", "Replace the recording key of "+team+"? New recordings use the new key; older recordings stay readable."); err != nil {
		return err
	}
	vault, err := envDependenciesOf(parent.Context()).passwordVault(parent)
	if err != nil {
		return err
	}
	state, err := client.RecordingKeyState(c.Context, team)
	if err != nil {
		return err
	}
	var request wire.KeyCreate
	err = vault.WithUnlockedKeys(c.Context, func(keys *environmente2ee.VaultKeys) (makeErr error) {
		request, makeErr = recordingKeyRequest(false, team, state, keys)
		return makeErr
	})
	if errors.Is(err, environmentmanager.ErrVaultLocked) {
		return localArgumentError("Your variables are locked on this computer. Run `pb env unlock`, then try again.")
	}
	if err != nil {
		return err
	}
	key, err := client.ReplaceRecordingKey(c.Context, team, request)
	if err != nil {
		return err
	}
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"team": team, "generation": key.Generation, "copies": len(request.Grants)})
	}
	_, err = fmt.Fprintf(c.Writer, "Replaced the recording key of %s: generation %d, %d members got a copy. Machines follow it through the signed chain; older recordings stay readable.\n", team, key.Generation, len(request.Grants))
	return err
}

// recordingsKeyStatus shows the team's recording key state, read-only: no key material is printed.
func recordingsKeyStatus(c *command.Context) error {
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	team := strings.TrimSpace(c.String("team"))
	if team == "" {
		team = client.Workspace()
	}
	if team == "" {
		team = wire.PersonalWorkspace
	}
	state, err := client.RecordingKeyState(c.Context, team)
	if err != nil {
		return err
	}
	out := recordingKeyStatusOf(team, state)
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, out)
	}
	if out.Generation == 0 {
		_, err = fmt.Fprintf(c.Writer, "%s has no recording key yet: it is created when the first recording starts.\n", team)
		return err
	}
	_, err = fmt.Fprintf(c.Writer, "%s: recording key generation %d; you hold a copy: %v; %d viewers waiting for a copy.\n", team, out.Generation, out.HoldsCopy, len(out.ViewersWaiting))
	return err
}

type recordingKeyStatus struct {
	Team           string   `json:"team"`
	Generation     int64    `json:"generation"` // 0: no key yet
	HoldsCopy      bool     `json:"holds_copy"`
	ViewersWaiting []string `json:"viewers_waiting"`
}

// recordingKeyStatusOf: viewers waiting are those with a vault but no copy of the current generation, as the console's waitingViewers.
func recordingKeyStatusOf(team string, state wire.KeyState) recordingKeyStatus {
	out := recordingKeyStatus{Team: team, ViewersWaiting: []string{}}
	if state.Key == nil {
		return out
	}
	out.Generation = state.Key.Generation
	out.HoldsCopy = state.MyKey != nil && state.MyKey.Generation == state.Key.Generation
	for _, viewer := range state.Viewers {
		if len(viewer.SharingPublicKey) > 0 && !viewer.HasGrant {
			out.ViewersWaiting = append(out.ViewersWaiting, viewer.AccountID)
		}
	}
	return out
}

// recordingKeyRequest makes the body of POST recording-key: a reset signed by the owner's writer key, or a replacement
// signed with this account's copy. Generation 1 is made when the first recording starts (setUpRecording), never here.
func recordingKeyRequest(reset bool, team string, state wire.KeyState, keys *environmente2ee.VaultKeys) (wire.KeyCreate, error) {
	var request wire.KeyCreate
	var err error
	if reset {
		request, err = recording.ResetKey(keys.WriterSeed, team, state)
	} else {
		request, err = recording.ReplaceKey(keys.SharingPrivate, team, state)
	}
	switch {
	case errors.Is(err, recording.ErrNoKey):
		return request, localArgumentError("this team has no recording key yet: the recording key is created when the first recording starts; there is nothing to replace or reset")
	case errors.Is(err, recording.ErrNotResetAuthority):
		return request, localArgumentError("only the team owner can reset this team's recording key, with the ENV vault the key was set up with; if you hold a copy, use `pb recordings key replace` instead")
	case errors.Is(err, recording.ErrNoCopy):
		return request, localArgumentError("you hold no copy of this team's current recording key: ask a member who can replay to open Recordings in the console, or to replace the key; if nobody holds it, the team owner resets it with `pb recordings key reset`")
	}
	return request, err
}

func recordingsList(c *command.Context) error {
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	team := strings.TrimSpace(c.String("team"))
	if team == "" {
		team = client.Workspace()
	}
	if team == "" {
		team = wire.PersonalWorkspace
	}
	limit, err := commandListPagingMax(c)
	if err != nil {
		return err
	}
	page, err := client.ListRecordings(c.Context, team, strings.TrimSpace(c.String("machine")), c.Bool("deleted"), limit)
	if errors.Is(err, api.ErrRecordingListStalled) {
		return usageError{err: err, publicMessage: "The server repeated a page of recordings, so the list could not be read to the end. Run the command again.", refusal: true}
	}
	if err != nil {
		return err
	}
	names := openRecordingNames(c, page)
	if c.Bool("json") {
		listed := make([]listedRecording, len(page.Recordings))
		for i, r := range page.Recordings {
			listed[i].Recording = r
			listed[i].openedNames = names[r.ID]
		}
		return writeCLIJSON(c.Writer, struct {
			Recordings []listedRecording `json:"recordings"`
			Total      int64             `json:"total"`
		}{listed, page.Total})
	}
	if len(page.Recordings) == 0 {
		_, err = fmt.Fprintln(c.Writer, "No recordings.")
		return err
	}
	for _, r := range page.Recordings {
		ended := wire.StateRecording
		if r.EndedAt != nil {
			ended = r.EndedAt.Sub(r.StartedAt).Round(time.Second).String()
		}
		state := r.State
		if r.Share != nil {
			state += ", shared"
		}
		line := fmt.Sprintf("%s  %s  %s  %s  %s  %s  %s", r.ID, r.MachineName, r.StartedAt.Local().Format("2006-01-02 15:04 MST"), ended, r.Kind, r.Trigger, state)
		if r.Kind == wire.KindExec {
			line += "  " + execColumns(r)
		}
		line += "  " + nameColumns(r, names[r.ID])
		if _, err := fmt.Fprintln(c.Writer, line); err != nil {
			return err
		}
	}
	writePageTotal(c.Writer, len(page.Recordings), int(page.Total), "recordings")
	return nil
}

// openedNames is what this computer opened of a recording's sealed names: what it is called, and what ran in it (a
// command line, a terminal's title).
type openedNames struct {
	Name    *string `json:"name,omitempty"`
	Command *string `json:"command,omitempty"`
}

// listedRecording is one recording of pb recordings list --json, with its names when this computer opened them.
type listedRecording struct {
	wire.Recording
	openedNames
}

// commandColumn is how many cells of a name or a command line the table shows.
const commandColumn = 60

// printableCell shows control characters as spaces.
func printableCell(s string) string {
	return strings.Map(func(c rune) rune {
		if wire.Unprintable(c) {
			return ' '
		}
		return c
	}, s)
}

// execColumns is an exec recording's OS user and exit code.
func execColumns(r wire.Recording) string {
	runAs, exit := "-", "running"
	if r.RunAs != nil {
		runAs = printableCell(*r.RunAs)
	}
	if r.ExitCode != nil {
		exit = "exit " + strconv.FormatUint(uint64(uint32(*r.ExitCode)), 10) // a Windows code past MaxInt32 is its uint32
	} else if r.EndedAt != nil {
		exit = "-"
	}
	return runAs + "  " + exit
}

// nameColumns is what a recording is called and what ran in it, each cut to one column; "(locked)" when this computer
// could not open them.
func nameColumns(r wire.Recording, names openedNames) string {
	var shown []string
	for _, value := range []*string{names.Name, names.Command} {
		if value != nil {
			shown = append(shown, ansi.Truncate(printableCell(*value), commandColumn, "…"))
		}
	}
	switch {
	case len(shown) > 0:
		return strings.Join(shown, "  ")
	case r.NameSealed != nil || r.CommandSealed != nil:
		return "(locked)"
	}
	return "-"
}

// openRecordingNames opens the listed recordings' names and command lines as a replay opens its recording: with the
// list's key copy and chain and this account's unlocked vault, once per key generation. What it cannot open (vault
// locked, no copy of the key) is missing.
func openRecordingNames(c *command.Context, list wire.List) map[string]openedNames {
	out := map[string]openedNames{}
	parent, ok := c.Context.Value(confirmationCommandKey{}).(*cobra.Command)
	if list.ViewerKey == nil || !ok {
		return out
	}
	keys := map[int64][]byte{}
	defer func() {
		for _, key := range keys {
			clear(key)
		}
	}()
	for _, r := range list.Recordings {
		if r.NameSealed == nil && r.CommandSealed == nil {
			continue
		}
		key, tried := keys[r.KeyGeneration]
		if !tried {
			key, _ = openRecordingKey(c, parent, wire.Replay{TeamID: list.TeamID, KeyGeneration: r.KeyGeneration, ViewerKey: *list.ViewerKey, Chain: list.Chain})
			keys[r.KeyGeneration] = key
		}
		if key == nil {
			continue
		}
		var names openedNames
		if name, err := recording.OpenName(key, r.ID, r.KeyGeneration, r.NameSealed); err == nil {
			names.Name = &name
		}
		if command, err := recording.OpenCommand(key, r.ID, r.KeyGeneration, r.CommandSealed); err == nil {
			names.Command = &command
		}
		out[r.ID] = names
	}
	return out
}

// recordingsControl sends record-start or record-stop on the attachment a pb connect on this computer
// holds: the host decides with the team's rules, as for the browser's REC button.
func recordingsControl(c *command.Context, action string) error {
	parent, ok := c.Context.Value(confirmationCommandKey{}).(*cobra.Command)
	if !ok {
		return errors.New("recording control requires CLI command context")
	}
	local, _, err := localDaemonSnapshot(parent, installDependenciesOf(c.Context).installService)
	if err != nil {
		return explainNoLocalService(configPathFlag(parent), err)
	}
	var result localapi.RecordingControlResult
	session := c.Args().First()
	send := func() (string, error) {
		result, err = local.RecordingControl(c.Context, localapi.RecordingControlRequest{SessionID: session, Action: action})
		if result.SessionID != "" {
			session = result.SessionID // a retry stays on the session the first answer named
		}
		return result.Refusal, err
	}
	refusal, err := send()
	if err == nil && action == wire.ActionStart && wire.SetupRefusal(refusal) {
		client, clientErr := backendClient(c)
		if clientErr != nil {
			return clientErr
		}
		setupClient, workspace, workspaceErr := recordingWorkspaceClient(c.Context, client, session, false)
		if workspaceErr != nil {
			return workspaceErr
		}
		refusal, err = setUpRecording(parent, setupClient, result.MachineID, workspace, refusal, send)
	}
	var remote *localapi.RemoteError
	if errors.As(err, &remote) && (remote.Code == localapi.RecordingNotAttachedCode || remote.Code == localapi.RecordingAmbiguousCode) {
		return localArgumentError(remote.Message + "; recording control acts on a session you are attached to with pb connect")
	}
	if err != nil {
		return err
	}
	if refusal == "not_found_or_forbidden" {
		refusal = recordingSessionGone
	}
	if refusal != "" {
		return recordingRefused(refusal)
	}
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, result)
	}
	if result.Recording != nil {
		_, err = fmt.Fprintf(c.Writer, "Recording session %s (%s). Everyone attached sees REC.\n", result.SessionID, result.Recording.ID)
	} else {
		_, err = fmt.Fprintf(c.Writer, "Stopped recording session %s.\n", result.SessionID)
	}
	return err
}

func recordingsExport(c *command.Context) (resultErr error) {
	out := c.Writer
	if path := c.String("output"); path != "" {
		file, err := createExportFile(path)
		if err != nil {
			return err
		}
		defer func() {
			if err := file.Close(); resultErr == nil {
				resultErr = err
			}
			if resultErr != nil {
				_ = os.Remove(path)
			}
		}()
		out = file
	}
	return readRecording(c, c.Args().First(), func(text []byte) error { _, err := out.Write(text); return err })
}

// createExportFile creates a new owner-only file: an export never overwrites anything.
func createExportFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

func recordingsPlay(c *command.Context) error {
	speed, idle := 1.0, 2*time.Second
	if cmd, ok := c.Context.Value(confirmationCommandKey{}).(*cobra.Command); ok {
		speed, _ = cmd.Flags().GetFloat64("speed")
		idle, _ = cmd.Flags().GetDuration("idle-limit")
	}
	if speed <= 0 || idle <= 0 {
		return localArgumentError("--speed and --idle-limit must be positive")
	}
	player := castPlayer{out: c.Writer, speed: speed, idle: idle.Seconds(), sleep: time.Sleep}
	return readRecording(c, c.Args().First(), player.write)
}

// readRecording asks for a replay ticket (audited by the server), opens the team recording key with this
// account's vault, reads the recording's segments from its machine and hands each one's asciicast lines
// to emit in order.
func readRecording(c *command.Context, id string, emit func([]byte) error) (resultErr error) {
	defer func() { resultErr = namedReplayFailure(resultErr) }()
	if !wire.ValidRecordingID(id) {
		return localArgumentError("not a recording id; see `pb recordings list`")
	}
	client, _, profile, err := e2eeClient(c)
	if err != nil {
		return err
	}
	parent, ok := c.Context.Value(confirmationCommandKey{}).(*cobra.Command)
	if !ok {
		return errors.New("replay requires CLI command context")
	}
	if archive, _ := parent.Flags().GetBool("archive"); archive {
		return readArchive(c, parent, client, id, false, emit)
	}
	// The whole copy in the bucket first: it costs the machine nothing. Anything in its way leaves the machine's copy,
	// unless part of the recording is out already.
	started := false
	err = readArchive(c, parent, client, id, true, func(text []byte) error { started = true; return emit(text) })
	if err == nil || started || c.Context.Err() != nil {
		return err
	}
	replay, err := client.ReplayRecording(c.Context, id, profile.CLIClientSessionID)
	if err != nil {
		return err
	}
	teamKey, err := openRecordingKey(c, parent, replay)
	if err != nil {
		return err
	}
	defer clear(teamKey)
	// The recording's machine shows only in the workspace that owns the recording: its team's, or personal.
	teamClient, err := client.ForWorkspace(wire.WorkspaceOf(replay.TeamID))
	if err != nil {
		return err
	}
	machine, err := teamClient.GetUserMachine(c.Context, replay.MachineID)
	if err != nil {
		return err
	}
	if machine.InstallationGeneration < 1 {
		return errors.New("the recording's machine is not available to you")
	}
	environmentID, generation := machine.EnvironmentID, uint64(machine.InstallationGeneration)
	local, _, err := localDaemonSnapshot(parent, installDependenciesOf(c.Context).installService)
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(struct {
		RecordingID string `json:"recording_id"`
	}{id})
	operationID := "op_" + uuid.NewString()
	// The ticket bounds admission only; an admitted replay streams to the end.
	request, err := localapi.NewPeerStreamRequest(replay.MachineID, environmentID, generation, peerconsumer.Recording, operationID, replay.Ticket, time.Now().Add(wire.TicketLifetime), tunnel.MaxRecordingReplayBytes+1<<20, payload)
	if err != nil {
		return err
	}
	request.AccessSessionID = id
	stream, err := local.OpenPeerStream(c.Context, request)
	if err != nil {
		return err
	}
	defer func() {
		if err := stream.Close(); err != nil && !errors.Is(err, net.ErrClosed) && resultErr == nil {
			resultErr = err
		}
	}()
	return decodeRecordingStream(bufio.NewReaderSize(stream, 64<<10), recording.NewReader(teamKey, id, replay.KeyGeneration), id, emit)
}

// openRecordingKey opens the team recording key of a replay answer with this account's unlocked vault.
func openRecordingKey(c *command.Context, parent *cobra.Command, replay wire.Replay) ([]byte, error) {
	vault, err := envDependenciesOf(parent.Context()).passwordVault(parent)
	if err != nil {
		return nil, err
	}
	chain := make([]recording.ChainLink, len(replay.Chain))
	for i, link := range replay.Chain {
		chain[i] = recording.ChainLink{Generation: link.Generation, SealedPrevious: link.SealedPrevious}
	}
	key, err := vault.RecordingKey(c.Context, replay.TeamID, replay.ViewerKey.Generation, replay.ViewerKey.Sealed, chain, replay.KeyGeneration)
	if errors.Is(err, environmentmanager.ErrVaultLocked) {
		return nil, localArgumentError("Your variables are locked on this computer. Run `pb env unlock`, then try again.")
	}
	return key, err
}

// readArchive replays from the team bucket: the server audits the replay and signs one download per archived
// segment; the segments verify and decrypt here exactly as the machine's do. With complete, only a whole copy is read.
func readArchive(c *command.Context, parent *cobra.Command, client *api.Client, id string, complete bool, emit func([]byte) error) error {
	replay, err := client.ReplayRecordingArchive(c.Context, id, complete)
	if err != nil {
		return err
	}
	teamKey, err := openRecordingKey(c, parent, replay)
	if err != nil {
		return err
	}
	defer clear(teamKey)
	reader := recording.NewReader(teamKey, id, replay.KeyGeneration)
	defer reader.Close()
	http := &nethttp.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*nethttp.Request, []*nethttp.Request) error { return nethttp.ErrUseLastResponse }}
	for i, segment := range replay.Segments {
		file, err := downloadSegment(c.Context, http, segment)
		if err != nil {
			return fmt.Errorf("the team bucket did not give segment %d: %w", i, err)
		}
		text, err := reader.Open(file)
		if err != nil {
			return fmt.Errorf("recording segment %d failed verification: %w", i, err)
		}
		if err := emit(text); err != nil {
			return err
		}
	}
	if replay.Final && !reader.Final() {
		return errors.New("the archive is missing the recording's final segment")
	}
	return nil
}

func downloadSegment(ctx context.Context, client *nethttp.Client, download teambucket.Authority) ([]byte, error) {
	request, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, download.URL, nil)
	if err != nil {
		return nil, err
	}
	for name, value := range download.Headers {
		request.Header.Set(name, value)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode == nethttp.StatusNotFound {
		return nil, errors.New("it was not found in the storage")
	}
	if response.StatusCode != nethttp.StatusOK {
		return nil, fmt.Errorf("Could not download the recording from the bucket. Check the bucket settings and access, then try again (HTTP %d).", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, recording.MaxSegmentFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > recording.MaxSegmentFile {
		return nil, errors.New("the segment is larger than any segment can be")
	}
	return data, nil
}

// decodeRecordingStream reads the metadata line and the declared length-prefixed segment files.
func decodeRecordingStream(stream *bufio.Reader, reader *recording.Reader, id string, emit func([]byte) error) error {
	defer reader.Close()
	line, err := stream.ReadSlice('\n')
	if err != nil || len(line) > protocol.MaxStructuredFrame {
		return errors.New("the machine did not describe the recording")
	}
	var metadata tunnel.RecordingReplayMetadata
	if json.Unmarshal(line, &metadata) != nil || metadata.RecordingID != id {
		return errors.New("the machine described another recording")
	}
	var read int64
	for range metadata.Segments {
		var size [4]byte
		if _, err := io.ReadFull(stream, size[:]); err != nil {
			return err
		}
		n := int64(binary.BigEndian.Uint32(size[:]))
		if n > recording.MaxSegmentFile || read+n > metadata.Bytes {
			return errors.New("the recording stream is larger than declared")
		}
		file := make([]byte, n)
		if _, err := io.ReadFull(stream, file); err != nil {
			return err
		}
		read += n
		text, err := reader.Open(file)
		if err != nil {
			return fmt.Errorf("recording segment failed verification: %w", err)
		}
		if err := emit(text); err != nil {
			return err
		}
	}
	if !metadata.Final {
		return nil // still recording: what exists so far
	}
	if !reader.Final() {
		return errors.New("the recording's final segment is missing")
	}
	return nil
}

// castPlayer writes asciicast output events to a terminal at their recorded pace.
type castPlayer struct {
	out         io.Writer
	speed, idle float64
	sleep       func(time.Duration)
	header      bool
	last        float64
	partial     []byte
}

func (p *castPlayer) write(text []byte) error {
	p.partial = append(p.partial, text...)
	for {
		end := bytes.IndexByte(p.partial, '\n')
		if end < 0 {
			return nil
		}
		line := p.partial[:end]
		p.partial = p.partial[end+1:]
		if !p.header { // the header line: the player keeps the viewer's own terminal size
			p.header = true
			continue
		}
		event, err := recording.ParseEvent(line)
		if err != nil {
			return err
		}
		if event.Code != recording.CodeOutput {
			continue
		}
		if wait := min(event.Seconds-p.last, p.idle); wait > 0 {
			p.sleep(time.Duration(wait / p.speed * float64(time.Second)))
		}
		p.last = event.Seconds
		if _, err := io.WriteString(p.out, event.Data); err != nil {
			return err
		}
	}
}

// recordingFailure is a recordings command that failed at a step it can name: the text is shown as it is, because the
// generic "could not finish the command" hid why a recording would not play, or could not be shared.
type recordingFailure struct {
	step  string
	cause error
}

func (e *recordingFailure) Error() string { return e.step + ": " + e.cause.Error() + "." }
func (e *recordingFailure) Unwrap() error { return e.cause }

// namedReplayFailure wraps a failure of the replay itself; typed answers of Paperboat and the local service, usage
// errors and cancellations keep their own messages.
func namedReplayFailure(err error) error {
	var remote *localapi.RemoteError
	var apiFailure *api.APIError
	if err == nil || errors.As(err, &remote) || errors.As(err, &apiFailure) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var usage usageError
	if errors.As(err, &usage) {
		return err
	}
	return &recordingFailure{step: "The recording could not be read", cause: err}
}
