package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/selfupdate"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

// A server names one version of pb, its own. A computer that belongs nowhere yet takes that version before it joins, up or
// down; one that belongs to a server goes up by itself and down only with `pb update --to-server-version`.

const (
	joinVersionCommandName = "__join-version"
	// joinedVersionEnv tells the pb started after that change which version was asked for: it never asks for it twice.
	joinedVersionEnv = "PAPERBOAT_JOINED_VERSION"
	// joinConfirmLimit is longer than the service's own ready limit, stability window and restart together.
	joinConfirmLimit = 6 * time.Minute
	joinConfirmPoll  = time.Second
	// joinQuietStart is how long the request runs before its step line shows: a refusal that asks for an administrator comes
	// at once, and the password prompt must not share the line.
	joinQuietStart = 700 * time.Millisecond
)

// The parts of a join a test replaces.
var (
	registeredServer = readRegisteredServer
	runElevated      = adminclient.RunElevated
	restartJoined    = startInstalledPB
)

// readRegisteredServer is the server this computer belongs to, "" when it belongs nowhere.
func readRegisteredServer() (string, error) {
	store, err := runtimeIdentityStore()
	if err != nil {
		return "", err
	}
	registration, err := store.Registration()
	if onlyNotExistCause(err) || err == nil && registration.MachineID == "" {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return config.NormalizeServerURL(registration.ServerURL)
}

// takeServerVersion brings a computer that is about to join server to the version server names, then goes on as that pb with
// the same command. When it cannot, it says why and how, and this pb goes on: a newer pb works with an older server.
func takeServerVersion(ctx context.Context, w io.Writer, server string) error {
	asked := os.Getenv(joinedVersionEnv)
	_ = os.Unsetenv(joinedVersionEnv)
	running := buildinfo.Version
	if _, err := buildinfo.ReleaseRepository(); err != nil || !releaseindex.IsVersion(running) {
		return nil // a build of one's own stays
	}
	if belongs, err := registeredServer(); err != nil || belongs != "" {
		return nil // whoever joins next says what is wrong with an unreadable registration
	}
	executable, _ := os.Executable() // before the change: afterwards Linux names the replaced file
	askCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	policy, err := api.FetchUpdatePolicy(askCtx, server, authDependenciesOf(ctx).httpClient())
	cancel()
	version := policy.ServerVersion
	if err != nil || !releaseindex.IsVersion(version) || version == running || version == asked {
		return ctx.Err() // a server that does not answer is named by the sign-in itself
	}
	if older, _ := selfupdate.CompareVersions(version, running); older < 0 {
		fmt.Fprintf(w, "%s runs %s, older than this pb (%s). Installing that older version of pb first.\n", serverHost(server), version, running)
	} else {
		fmt.Fprintf(w, "This server runs %s. Installing that version of pb first.\n", version)
	}
	if err := installJoinVersion(ctx, w, version); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if text := err.Error(); text != "" { // empty: the elevated run printed its own
			fmt.Fprintln(w, text)
		}
		if line := installLineFor(ctx, server, version, err); line != "" {
			fmt.Fprintf(w, "To install it yourself:\n  %s\n", line)
		}
		fmt.Fprintf(w, "Going on with pb %s.\n", running)
		return nil
	}
	_ = os.Setenv(joinedVersionEnv, version)
	if err := restartJoined(ctx, executable, withoutFresh(os.Args[1:])); err != nil {
		var ended adminclient.RerunExit
		if errors.As(err, &ended) {
			return err
		}
		return &adminclient.Refusal{Message: "pb " + version + " is installed. Run the same command again to go on with it.", Cause: err}
	}
	return nil
}

// installJoinVersion runs the change in this process, or in an elevated `pb __join-version` when the service asks for an
// administrator: the version comes from this command, because no server is recorded on this computer yet.
func installJoinVersion(ctx context.Context, w io.Writer, version string) error {
	err := joinVersion(ctx, w, version)
	var role *adminapi.RoleError
	if !errors.As(err, &role) {
		return err
	}
	return runElevated(ctx, []string{joinVersionCommandName, version})
}

func joinVersionCommand() *cobra.Command {
	return &cobra.Command{Use: joinVersionCommandName + " <version>", Hidden: true, Args: commandArgs(cobra.ExactArgs(1)), RunE: func(command *cobra.Command, args []string) error {
		err := joinVersion(command.Context(), command.ErrOrStderr(), args[0])
		var refusal *adminclient.Refusal
		if err == nil || errors.As(err, &refusal) {
			return err
		}
		return &adminclient.Refusal{Message: err.Error(), Cause: err}
	}}
}

// joinVersion asks the service for version and waits until it runs, confirmed. The service refuses a computer that belongs to
// a server and takes the files only from our signed list.
func joinVersion(ctx context.Context, w io.Writer, version string) (err error) {
	args, err := json.Marshal(adminapi.JoinVersionArgs{Version: version})
	if err != nil {
		return err
	}
	type answer struct {
		response adminapi.Response
		err      error
	}
	answered := make(chan answer, 1)
	go func() {
		response, err := adminCall(ctx, adminapi.Request{Op: adminapi.OpJoinVersion, Args: args})
		answered <- answer{response, err}
	}()
	end := func(bool) {}
	defer func() { end(err == nil) }()
	var got answer
	select {
	case got = <-answered:
	case <-time.After(joinQuietStart):
		end = hostruntimecmd.StartWaitStep(w, "Installing pb "+version+"...")
		got = <-answered
	}
	if got.err != nil {
		return got.err
	}
	var outcome updateOutcome
	if err := json.Unmarshal(got.response.Result, &outcome); err != nil {
		return fmt.Errorf("the Paperboat service sent an update result this pb cannot read: %w", err)
	}
	switch outcome.Result {
	case "up_to_date":
		return nil
	case "restarting":
		return waitConfirmed(ctx, version, outcome.At)
	}
	return errors.New(outcome.sentence())
}

// waitConfirmed waits until the service confirmed version, or went back.
func waitConfirmed(ctx context.Context, version string, started time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, joinConfirmLimit)
	defer cancel()
	ticker := time.NewTicker(joinConfirmPoll)
	defer ticker.Stop()
	for {
		response, err := adminCall(ctx, adminapi.Request{Op: adminapi.OpUpdateState})
		var state rootUpdateState
		if err == nil && json.Unmarshal(response.Result, &state) == nil && state.Pending == nil && state.Last != nil && state.Last.To == version && !state.Last.At.Before(started) {
			switch state.Last.Result {
			case "updated":
				return nil
			case "rolled_back":
				rolledBack := updateRolledBack{to: version, reason: state.Last.Error}
				return &adminclient.Refusal{Message: rolledBack.Error(), Cause: rolledBack}
			case "failed":
				return &adminclient.Refusal{Message: "The update to " + version + " failed: " + state.Last.Error}
			}
		}
		select {
		case <-ctx.Done():
			return &adminclient.Refusal{Message: "pb " + version + " did not finish starting; `pb update status` shows how it went.", Cause: ctx.Err()}
		case <-ticker.C:
		}
	}
}

// updateRolledBack is an update the service undid: the new version did not become ready and the previous one runs again.
type updateRolledBack struct{ to, reason string }

func (e updateRolledBack) Error() string {
	return "The new version " + e.to + " did not become ready, so the previous version was restored: " + e.reason
}

// FailedStep is what stopped the update, as it appears in Error.
func (e updateRolledBack) FailedStep() string { return e.reason }

// finishUpdate prints an update answer; for one that restarts the service it first waits until the new version is
// confirmed or undone, so the person is told which.
func finishUpdate(command *cobra.Command, op adminapi.Op, response adminapi.Response) error {
	var outcome updateOutcome
	result := map[string]any{}
	if json.Unmarshal(response.Result, &outcome) != nil || outcome.Result != "restarting" || json.Unmarshal(response.Result, &result) != nil {
		return printUpdateResult(command, op, response)
	}
	end := func(bool) {}
	if !updateJSON(command) {
		end = hostruntimecmd.StartWaitStep(command.ErrOrStderr(), "Updating Paperboat from "+outcome.From+" to "+outcome.To+"...")
	}
	err := waitConfirmed(command.Context(), outcome.To, outcome.At)
	end(err == nil)
	if err != nil {
		return err
	}
	result["result"] = "updated"
	delete(result, "message")
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	response.Result = raw
	return printUpdateResult(command, op, response)
}

// installLineFor is the install line that brings version, for a pb that cannot replace itself: no administrator, no service,
// or a service without root.
func installLineFor(ctx context.Context, server, version string, cause error) string {
	var role *adminapi.RoleError
	if !releaseindex.IsVersion(version) || !errors.As(cause, &role) && !errors.Is(cause, adminapi.ErrUnavailable) && !errors.Is(cause, adminapi.ErrNotRoot) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	discovery, err := api.New(server, config.Credential{}, authDependenciesOf(ctx).httpClient()).ClientConfiguration(ctx)
	if err != nil {
		return ""
	}
	base, err := installerBase(discovery)
	if err != nil {
		return ""
	}
	discovery.InstallerVersion = version
	variables, err := installerVariables(discovery)
	if err != nil {
		return ""
	}
	if variables == nil { // the server pb is built for: only the version
		variables = [][2]string{{"PB_VERSION", version}}
	}
	if runtime.GOOS == "windows" {
		return windowsInstallCommand(base, variables...)
	}
	return posixInstallCommand(base, variables...)
}

// withoutFresh drops --fresh: this computer's old setup is gone already, and the pb started next must not remove it again.
func withoutFresh(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(arg string) bool { return arg == "--fresh" || strings.HasPrefix(arg, "--fresh=") })
}

// updateOutcome mirrors rootupdate.Outcome.
type updateOutcome struct {
	Message      string    `json:"message"`
	Version      string    `json:"version"`
	Result       string    `json:"result"`
	From         string    `json:"from"`
	To           string    `json:"to"`
	At           time.Time `json:"at"`
	ServerSilent bool      `json:"server_silent"`
}

// sentence says what the service answered to a request for its server's version, "" for an answer of another kind.
func (o updateOutcome) sentence() string {
	switch o.Result {
	case "no_version":
		return "This server names no version. pb stays on " + o.From + "."
	case "newer":
		return "pb " + o.From + " is newer than your server (" + o.To + "). Ask your admin to update it."
	case "add_again":
		return "pb " + o.To + " keeps its data in another format than " + o.From + ". To use it, remove this computer, install pb " + o.To + " and add the computer again."
	case "older":
		return "Your server runs the older pb " + o.To + ". To go there from " + o.From + ", run pb update --to-server-version."
	case "up_to_date":
		if o.ServerSilent && o.To != "" {
			return "Your server cannot be reached. Last known version: " + o.To + ", already installed."
		}
		if o.From != "" {
			return "Paperboat is already on " + o.From + "."
		}
	case "updated":
		return "Updated Paperboat from " + o.From + " to " + o.To + "."
	case "restarting":
		if o.From != "" && o.To != "" {
			return "Updating Paperboat from " + o.From + " to " + o.To + "; the service restarts now. Run `pb update status` to see the result."
		}
	}
	return ""
}

// actionToServerVersion is `pb update --to-server-version`: up at once, down after a question. The service asks the server
// itself; this command only carries the version the person said yes to.
func actionToServerVersion(command *cobra.Command) error {
	response, err := toServerVersion(command, "")
	if err != nil {
		return err
	}
	var outcome updateOutcome
	if err := json.Unmarshal(response.Result, &outcome); err != nil {
		return fmt.Errorf("the Paperboat service sent an update result this pb cannot read: %w", err)
	}
	if outcome.Result == "older" {
		question := "Your server runs pb " + outcome.To + ", older than " + outcome.From + " on this computer. Go to " + outcome.To + "?"
		if err := confirmMutation(command, "update", question); err != nil {
			return err
		}
		if response, err = toServerVersion(command, outcome.To); err != nil {
			return err
		}
	}
	return finishUpdate(command, adminapi.OpToServerVersion, response)
}

func toServerVersion(command *cobra.Command, agreed string) (adminapi.Response, error) {
	args, err := json.Marshal(adminapi.ToServerVersionArgs{Agreed: agreed})
	if err != nil {
		return adminapi.Response{}, err
	}
	return askUpdate(command, adminapi.Request{Op: adminapi.OpToServerVersion, Args: args})
}
