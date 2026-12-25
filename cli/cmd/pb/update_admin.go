package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/spf13/cobra"
)

// adminUpdate asks paperboatd to go up to the version its server names now (OpUpdateNow: it finds, verifies and installs the
// signed release; no path, URL or version comes from the caller).
func adminUpdate(command *cobra.Command) error {
	response, err := askUpdate(command, adminapi.Request{Op: adminapi.OpUpdateNow})
	if err != nil {
		return err
	}
	return finishUpdate(command, adminapi.OpUpdateNow, response)
}

// askUpdate sends one update request. A service without root cannot replace pb: the refusal carries the install line.
func askUpdate(command *cobra.Command, request adminapi.Request) (adminapi.Response, error) {
	ctx, cancel := context.WithTimeout(command.Context(), 17*time.Minute+30*time.Second)
	defer cancel()
	response, err := callUpdate(ctx, command, request, "Checking for an update and downloading it...")
	if !errors.Is(err, adminapi.ErrNotRoot) {
		return response, err
	}
	message := "Paperboat runs here without root, so it cannot replace pb."
	if server, _ := registeredServer(); server != "" {
		if policy, policyErr := api.FetchUpdatePolicy(ctx, server, authDependenciesOf(ctx).httpClient()); policyErr == nil {
			if line := installLineFor(ctx, server, policy.ServerVersion, err); line != "" {
				message += " Install the version your server runs with: " + line
			}
		}
	}
	return response, &adminclient.Refusal{Message: message, Cause: err}
}

// callUpdate sends one update request under a live step: the service checks, downloads and installs before it
// answers, which must never look like a blank screen.
func callUpdate(ctx context.Context, command *cobra.Command, request adminapi.Request, step string) (adminapi.Response, error) {
	end, yield := updateStep(command, step, "")
	response, err := adminDo(adminclient.BeforeRerun(ctx, yield), request)
	end(err == nil)
	return response, err
}

// updateStep shows one pb update step on stderr; --json shows nothing.
func updateStep(command *cobra.Command, text, note string) (end func(ok bool), yield func()) {
	if updateJSON(command) {
		return func(bool) {}, func() {}
	}
	return hostruntimecmd.StartUpdateStep(command.ErrOrStderr(), text, note)
}

func printUpdateResult(command *cobra.Command, op adminapi.Op, response adminapi.Response) error {
	if updateJSON(command) {
		var result any = map[string]any{}
		if len(response.Result) > 0 {
			if err := json.Unmarshal(response.Result, &result); err != nil {
				return fmt.Errorf("the Paperboat service sent an update result this pb cannot read: %w", err)
			}
		}
		return writeCLIJSON(command.OutOrStdout(), result)
	}
	_, err := fmt.Fprintln(command.OutOrStdout(), updateResultSentence(op, response.Result))
	return err
}

// updateResultSentence prints the service's own message when it sent one.
func updateResultSentence(op adminapi.Op, raw json.RawMessage) string {
	var result updateOutcome
	_ = json.Unmarshal(raw, &result)
	if result.Message != "" {
		return result.Message
	}
	if sentence := result.sentence(); sentence != "" {
		return sentence
	}
	switch {
	case op == adminapi.OpUpdateNow || op == adminapi.OpUpdateFrom || op == adminapi.OpToServerVersion:
		return "Paperboat took the update; run `pb update status` to see the result."
	case result.Version != "":
		return "Paperboat " + result.Version
	default:
		return "Paperboat has no update result yet."
	}
}

// rootUpdateState mirrors rootupdate.Status (OpUpdateState's result); LocalTime and NextMaintenanceAt are read when
// the service sends them.
type rootUpdateState struct {
	Version  string `json:"version"`
	Previous string `json:"previous"`
	Pending  *struct {
		From     string    `json:"from"`
		To       string    `json:"to"`
		Deadline time.Time `json:"deadline"`
	} `json:"pending"`
	Last *struct {
		Result string    `json:"result"`
		From   string    `json:"from"`
		To     string    `json:"to"`
		At     time.Time `json:"at"`
		Error  string    `json:"error"`
		Output string    `json:"output"`
	} `json:"last"`
	Bad               []string   `json:"bad"`
	Automatic         bool       `json:"automatic"`
	LocalTime         string     `json:"local_time"`
	NextMaintenanceAt *time.Time `json:"next_maintenance_at"`
	Available         string     `json:"available"`
	ServerVersion     string     `json:"server_version"`
	State             string     `json:"state"`
	Held              string     `json:"held"`
	Supported         bool       `json:"supported"`
	Reason            string     `json:"reason"`
	LastCheck         *time.Time `json:"last_check"`
	NextCheck         *time.Time `json:"next_check"`
	LastFailure       string     `json:"last_failure"`
}

// adminUpdateStatus is `pb update status --json`: the field names the update checks read (cli_version,
// runtime_version, update_available, activation_pending, activation_failure, settings.enabled) stay.
type adminUpdateStatus struct {
	CLIVersion        string                 `json:"cli_version"`
	RuntimeVersion    string                 `json:"runtime_version"`
	PreviousVersion   string                 `json:"previous_version,omitempty"`
	LatestVersion     string                 `json:"latest_version,omitempty"`
	ServerVersion     string                 `json:"server_version,omitempty"`
	State             string                 `json:"state,omitempty"` // rootupdate.Status.State
	Held              string                 `json:"held,omitempty"`  // what a held update waits for
	UpdateAvailable   bool                   `json:"update_available"`
	Settings          autoupdate.Preferences `json:"settings"`
	NextMaintenance   *time.Time             `json:"next_maintenance_at,omitempty"`
	ActivationPending bool                   `json:"activation_pending"`
	ActivationFailure string                 `json:"activation_failure,omitempty"`
	ActivationOutput  string                 `json:"activation_output,omitempty"` // the failed version's last output lines
	PendingVersion    string                 `json:"pending_version,omitempty"`   // the version being confirmed
	LastResult        string                 `json:"last_result,omitempty"`
	LastFrom          string                 `json:"last_from,omitempty"`
	LastTo            string                 `json:"last_to,omitempty"`
	LastAt            *time.Time             `json:"last_at,omitempty"`
	BadVersions       []string               `json:"bad_versions,omitempty"`
	BlockedReason     string                 `json:"blocked_reason,omitempty"`
	LastCheck         *time.Time             `json:"last_check,omitempty"`
	NextCheck         *time.Time             `json:"next_check,omitempty"`
	LastFailure       string                 `json:"last_failure,omitempty"`
}

// readRootUpdateState asks paperboatd for rootupdate's state (any account may). When the service could read only
// part of it (a corrupt pending.json) the partial state comes back beside the error.
func readRootUpdateState(ctx context.Context) (rootUpdateState, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	response, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpUpdateState})
	var state rootUpdateState
	if len(response.Result) > 0 {
		if decodeErr := json.Unmarshal(response.Result, &state); decodeErr != nil {
			if err == nil {
				err = fmt.Errorf("the Paperboat service sent an update state this pb cannot read: %w", decodeErr)
			}
			return rootUpdateState{}, err
		}
	}
	return state, err
}

func adminUpdateStatusOf(state rootUpdateState) adminUpdateStatus {
	result := adminUpdateStatus{
		CLIVersion: buildinfo.Version, RuntimeVersion: state.Version, PreviousVersion: state.Previous,
		ServerVersion: state.ServerVersion, State: state.State, Held: state.Held,
		LatestVersion: state.Available, UpdateAvailable: state.Available != "" && state.Available != state.Version,
		Settings:          autoupdate.Preferences{Schema: autoupdate.PreferencesSchema, Enabled: state.Automatic, LocalTime: state.LocalTime},
		NextMaintenance:   state.NextMaintenanceAt,
		ActivationPending: state.Pending != nil, BadVersions: state.Bad,
		LastCheck: state.LastCheck, NextCheck: state.NextCheck, LastFailure: state.LastFailure,
	}
	if state.Pending != nil {
		result.PendingVersion = state.Pending.To
	}
	if !state.Supported {
		result.BlockedReason = state.Reason
	}
	if state.Last != nil {
		result.LastResult, result.LastFrom, result.LastTo = state.Last.Result, state.Last.From, state.Last.To
		if !state.Last.At.IsZero() {
			at := state.Last.At
			result.LastAt = &at
		}
		if state.Last.Result == "failed" || state.Last.Result == "rolled_back" {
			result.ActivationFailure = state.Last.Result
			if state.Last.Error != "" {
				result.ActivationFailure += ": " + state.Last.Error
			}
			result.ActivationOutput = state.Last.Output
		}
	}
	return result
}

func actionUpdateStatus(command *cobra.Command, _ []string) error {
	state, readErr := readRootUpdateState(command.Context())
	if readErr != nil && state.Version == "" {
		return readErr
	}
	// A partial state is shown, then the failure is still returned.
	if err := printUpdateStatus(command, state); err != nil {
		return err
	}
	return readErr
}

func printUpdateStatus(command *cobra.Command, state rootUpdateState) error {
	result := adminUpdateStatusOf(state)
	if updateJSON(command) {
		return writeCLIJSON(command.OutOrStdout(), result)
	}
	out := command.OutOrStdout()
	fmt.Fprintf(out, "pb %s; Paperboat service %s\n", result.CLIVersion, result.RuntimeVersion)
	switch {
	case result.BlockedReason != "":
		fmt.Fprintf(out, "Updates: not available here (%s)\n", result.BlockedReason)
	case result.ActivationPending:
		fmt.Fprintf(out, "Update: %s installed, confirming it is healthy\n", result.PendingVersion)
	default:
		fmt.Fprintln(out, updateStateText(result))
	}
	if result.ActivationFailure != "" {
		fmt.Fprintf(out, "Last update: %s (run `pb update` to try again)\n", result.ActivationFailure)
		if output := strings.TrimSpace(result.ActivationOutput); output != "" {
			fmt.Fprintf(out, "Its last output: %s\n", output[strings.LastIndexByte(output, '\n')+1:])
		}
	}
	if result.LastCheck != nil {
		fmt.Fprintf(out, "Last check: %s\n", result.LastCheck.Local().Format("Mon, Jan 2 at 15:04 MST"))
	}
	if result.LastFailure != "" {
		fmt.Fprintf(out, "Last check failed: %s\n", result.LastFailure)
	}
	if result.NextCheck != nil {
		fmt.Fprintf(out, "Next check: %s\n", result.NextCheck.Local().Format("Mon, Jan 2 at 15:04 MST"))
	}
	automatic := "Off"
	if result.Settings.Enabled {
		automatic = "On"
	}
	_, err := fmt.Fprintf(out, "Automatic updates: %s\n", automatic)
	return err
}

// updateStateText says how this computer stands to the version its server names.
func updateStateText(result adminUpdateStatus) string {
	switch result.State {
	case "held":
		return "Update waiting: " + result.LatestVersion + ". Waiting for " + heldText(result.Held) + " (pb update does it now)"
	case "needed":
		return "Update needed: " + result.LatestVersion + ". This version is no longer supported (run pb update)"
	case "waiting":
		return "Update waiting: " + result.LatestVersion + " (pb update does it now)"
	case "newer":
		return updateOutcome{Result: "newer", From: result.RuntimeVersion, To: result.ServerVersion}.sentence()
	case "withdrawn":
		return result.ServerVersion + " was withdrawn. Your admin must update the server."
	case "unknown":
		return "This server names a version of pb that does not exist. Tell your admin."
	}
	if result.UpdateAvailable {
		return "Update available: " + result.LatestVersion + " (run pb update)"
	}
	return "Up to date"
}

func heldText(held string) string {
	switch held {
	case "ssh stream":
		return "an open SSH session"
	case "file transfer":
		return "a file transfer"
	case "forward":
		return "an open tunnel"
	}
	return "open work"
}

// adminUpdateFrom installs a pb build an administrator names: paperboatd opens and checks it (rootupdate), so only
// its absolute path crosses; a URL is refused here.
func adminUpdateFrom(command *cobra.Command, input string) error {
	if strings.Contains(input, "://") {
		return localArgumentError("pb update --from takes a local release file; download it first")
	}
	path, err := filepath.Abs(input)
	if err != nil {
		return localArgumentError("pb update --from: " + err.Error())
	}
	// A missing file is answered here; any other failure (no permission, a bad path) keeps its own cause instead of
	// reading as a release source that does not exist. The service still opens and checks the file itself.
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return commandRejection{reason: commandRejectUpdateSource}
		}
		return fmt.Errorf("pb update --from: could not read the release file (%w); give this account access to it or copy it somewhere it can read, then retry", err)
	}
	force, _ := command.Flags().GetBool("force")
	args, _ := json.Marshal(adminapi.UpdateFromArgs{Path: path, Force: force})
	ctx, cancel := context.WithTimeout(command.Context(), 17*time.Minute+30*time.Second)
	defer cancel()
	response, err := callUpdate(ctx, command, adminapi.Request{Op: adminapi.OpUpdateFrom, Args: args}, "Checking the release file and installing it...")
	if err != nil {
		return err
	}
	return finishUpdate(command, adminapi.OpUpdateFrom, response)
}
