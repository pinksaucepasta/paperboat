package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/commandhint"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/spf13/cobra"
)

// shareLifetime is how long a link lasts when nobody chooses, as in the console's Share dialog.
const shareLifetime = 24 * time.Hour

func shareCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "share <path...> [--on <machine>]",
		Short: "Make one web link to files and folders",
		Args:  commandArgs(shareArgs),
		RunE:  runShareCommand,
	}
	command.Flags().SortFlags = false
	addAudienceFlags(command)
	command.Flags().Duration("ttl", shareLifetime, "how long the link stays up, such as 30m or 24h; at most 24h")
	command.Flags().String("on", "", "machine of yours that gets the files and serves the link (default: this computer)")
	command.Flags().Bool("json", false, "print the link as JSON to stdout and progress events to stderr")
	return command
}

func shareArgs(command *cobra.Command, args []string) error {
	if len(args) == 0 {
		return localArgumentError("Name the file or folder to share. For example: `" + command.CommandPath() + " report.pdf`")
	}
	if len(args) > connectorprotocol.MaxSharedFiles {
		return localArgumentError(fmt.Sprintf("One link takes at most %d files and folders. Put them in one folder and share that.", connectorprotocol.MaxSharedFiles))
	}
	for _, arg := range args {
		if isAppAddress(arg) {
			return localArgumentError("`" + command.CommandPath() + "` shares files and folders. To share an app, name its port or address: `pb tunnel 3000`.")
		}
	}
	return nil
}

// isAppAddress: a port, a URL or a host and port, and not a file of that name.
func isAppAddress(arg string) bool {
	if isDecimal(arg) || strings.Contains(arg, "://") {
		return true
	}
	_, port, err := net.SplitHostPort(arg)
	if err != nil || !isDecimal(port) {
		return false
	}
	_, err = os.Lstat(arg)
	return err != nil
}

// sharedPathRefusal is the answer to `pb tunnel <file or folder>`; nil when arg is neither.
func sharedPathRefusal(command *cobra.Command, arg string) error {
	if isDecimal(arg) || strings.Contains(arg, "://") || containsTemporaryControl(arg) {
		return nil
	}
	info, err := os.Stat(arg)
	if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
		return nil
	}
	if strings.Contains(arg, " ") {
		arg = `"` + arg + `"`
	}
	return localArgumentError(arg + " is a file or folder, not an app. Make a link to it with `pb share " + arg + "`. To share a website, serve its folder with a web server and name the port: `" + command.CommandPath() + " 3000`.")
}

// madeLink is the link in the answer; without a URL it was made, but nobody saw it open.
type madeLink struct {
	URL        string    `json:"url,omitempty"`
	TunnelID   string    `json:"tunnel_id"`
	AccessMode string    `json:"access_mode"`
	ExpiresAt  time.Time `json:"expires_at"`
	MachineID  string    `json:"machine_id"`
	Machine    string    `json:"machine"`
	whoCanOpen string
}

type shareOptionsChosen struct {
	access  string // "" takes the workspace's default
	allowed []string
	ttl     time.Duration
}

// runShareCommand puts the files in the Inbox of the machine that serves them, by the ordinary send, and makes one link to all of them.
func runShareCommand(cobraCommand *cobra.Command, paths []string) error {
	jsonOutput, _ := cobraCommand.Flags().GetBool("json")
	ttl, err := cobraCommand.Flags().GetDuration("ttl")
	if err != nil || ttl <= 0 || ttl > temporaryMaximumTTL {
		return localArgumentError("--ttl must be more than zero and at most 24h, for example 30m or 2h.")
	}
	allowed, err := viewerAllowList(cobraCommand)
	if err != nil {
		return err
	}
	run, err := newSendRun(cobraCommand, paths, jsonOutput)
	if err != nil {
		return err
	}
	machine, known, err := shareMachine(run)
	if err != nil {
		return friendlyCommandError(err)
	}
	configuration, err := run.client.ClientConfiguration(run.ctx.Context)
	if err != nil {
		return friendlyCommandError(err)
	}
	if err := sharedSizeRefusal(paths, configuration.SharedFileMaxBytes); err != nil {
		return err
	}
	run.prepare = shareable(run.prepare, configuration.SharedFileMaxBytes)
	stdout := cobraCommand.OutOrStdout()
	delivered := &machineSend{Writer: io.Discard} // send keeps its result here instead of printing it
	cobraCommand.SetOut(delivered)
	err = run.send(machine, known)
	cobraCommand.SetOut(stdout)
	if err != nil {
		return err
	}
	batch, ok := delivered.data.(filetransfer.Batch)
	if !ok {
		return run.endShare(delivered.data, run.shareFailure(usageError{err: errors.New("the machine went offline before it got the files"), refusal: true,
			publicMessage: machine.Alias + " went offline, so there is no link. The files wait and reach its Inbox when it is back (`pb send list` shows them)."}))
	}
	// The link belongs to the workspace of the machine, which the daemon's snapshot may have named without binding the client to it.
	workspace := machine.OwnerTeamID
	if workspace == "" {
		workspace = "personal"
	}
	if run.client, err = run.client.ForWorkspace(workspace); err != nil {
		return err
	}
	link, err := run.shareDelivered(machine, batch, shareOptionsChosen{access: chosenAccess(cobraCommand, allowed), allowed: allowed, ttl: ttl})
	return run.printShared(machine, batch, link, err)
}

// sharedSizeRefusal refuses more than one link takes by the sizes on disk, before anything is read.
func sharedSizeRefusal(paths []string, limit int64) error {
	absolute := make([]string, 0, len(paths))
	for _, path := range paths {
		if full, err := sendSourcePath(path); err == nil { // else Prepare names it
			absolute = append(absolute, full)
		}
	}
	total := filetransfer.ContentSize(absolute)
	if total <= limit {
		return nil
	}
	return usageError{err: &filetransfer.LimitError{Scope: filetransfer.LimitBatchBytes, Value: total, Limit: limit}, refusal: true,
		publicMessage: connectorprotocol.SharedTooLarge(limit)}
}

// shareable words a send too large to prepare as what one link takes: Automatic transfers may take less.
func shareable(prepare func(string) (*filetransfer.PreparedBatch, error), limit int64) func(string) (*filetransfer.PreparedBatch, error) {
	return func(platform string) (*filetransfer.PreparedBatch, error) {
		prepared, err := prepare(platform)
		var over *filetransfer.LimitError
		if errors.As(err, &over) && over.Scope != filetransfer.LimitBatchFiles {
			return nil, usageError{err: err, refusal: true, publicMessage: connectorprotocol.SharedTooLarge(min(limit, over.Limit))}
		}
		return prepared, err
	}
}

// shareMachine is the machine that serves the link: --on, else this computer. One that cannot is refused before anything is sent.
func shareMachine(run sendRun) (machine api.UserMachine, known bool, err error) {
	ctx := run.ctx.Context
	name, _ := run.command.Flags().GetString("on")
	if strings.TrimSpace(name) == "" {
		if run.command.Flags().Changed("on") {
			return api.UserMachine{}, false, localArgumentError("--on needs the name of a machine of yours.")
		}
		name = run.sourceMachineID
	}
	if machine, known = resolveWarmUserMachine(ctx, name); !known {
		if machine, err = resolveUserMachine(ctx, run.client, name); err != nil {
			return api.UserMachine{}, false, err
		}
	}
	return machine, known, shareMachineRefusal(machine, run.sourceMachineID, signedInAccount(run.command).ID)
}

func shareMachineRefusal(machine api.UserMachine, thisMachine, account string) error {
	switch {
	case machine.ID == thisMachine:
		return nil
	case account == "" || machine.OwnerAccount != account:
		return localArgumentError(machine.Alias + " is not a machine of yours, so it cannot serve your link. Nothing was sent. Name one of your own with --on, or leave it out to share from this computer.")
	case !machine.Online:
		return usageError{err: errors.New("the machine that would serve the link is offline"), refusal: true,
			publicMessage: machine.Alias + " is offline, so it cannot serve a link. Nothing was sent. Start Paperboat on it, or leave out --on to share from this computer."}
	}
	return nil
}

// inboxNames are the names the files got in the Inbox, which may hold one under another name ("report (2).pdf").
func inboxNames(platform string, batch filetransfer.Batch) []string {
	separators := "/"
	if platform == "windows" {
		separators = `/\`
	}
	names := make([]string, len(batch.Transfers))
	for i, item := range batch.Transfers {
		path := item.ReceiptPath
		if i < len(batch.Paths) && batch.Paths[i] != "" {
			path = batch.Paths[i]
		}
		names[i] = path[strings.LastIndexAny(path, separators)+1:]
	}
	return names
}

// shareDelivered makes one link to every delivered file. The link is set as far as it was made when it fails.
func (run sendRun) shareDelivered(machine api.UserMachine, batch filetransfer.Batch, chosen shareOptionsChosen) (*madeLink, error) {
	if run.jsonOutput {
		return run.makeLink(machine, batch, chosen)
	}
	step := hostruntimecmd.StartStep(run.ctx.Context, run.command.ErrOrStderr(), "Making the link...", false)
	link, err := run.makeLink(machine, batch, chosen)
	step.End(err == nil)
	return link, err
}

func (run sendRun) makeLink(machine api.UserMachine, batch filetransfer.Batch, chosen shareOptionsChosen) (*madeLink, error) {
	ctx := run.ctx.Context
	platform := machine.Platform
	if machine.ID == run.sourceMachineID {
		platform = runtime.GOOS
	}
	names := inboxNames(platform, batch)
	ids := make([]string, len(names))
	for i, name := range names {
		ids[i] = inbox.FileID(name)
	}
	expires := serverclock.Now().UTC().Add(chosen.ttl)
	id, err := run.client.ShareMachineInboxFiles(ctx, machine.ID, ids, chosen.access, expires)
	if err != nil {
		return nil, err
	}
	link := &madeLink{TunnelID: id, AccessMode: chosen.access, ExpiresAt: expires, MachineID: machine.ID, Machine: machine.Alias}
	lease, err := run.client.WaitInboxShare(ctx, id)
	switch {
	case ctx.Err() != nil:
		return link, ctx.Err()
	case errors.Is(err, api.ErrInboxShareNotReady):
		return link, usageError{err: err, refusal: true, publicMessage: "The link does not open yet."}
	case errors.Is(err, api.ErrInboxShareEnded):
		return nil, usageError{err: err, refusal: true, publicMessage: machine.Alias + " went offline before the link was ready."}
	case err != nil:
		return link, err
	}
	if lease.UserDeadline != nil {
		link.ExpiresAt = lease.UserDeadline.UTC()
	}
	link.URL, link.AccessMode = lease.Endpoint, lease.AccessMode
	link.whoCanOpen = whoCanOpenLine(id, lease.AccessMode, lease.EffectiveAccess, lease.OpenToAccessRules)
	if len(chosen.allowed) > 0 {
		if err := saveTemporaryViewerAllowList(ctx, run.client, id, chosen.allowed); err != nil {
			return link, usageError{err: err, refusal: true, publicMessage: "The list of people was not saved, so they cannot open the link yet. Add them with `pb tunnel access " + id + " private --allow " + strings.Join(chosen.allowed, ",") + "`."}
		}
		link.whoCanOpen = viewerAllowSentence(chosen.allowed)
	}
	return link, nil
}

// shareFailure is why the files have no link, or not all of it.
func (run sendRun) shareFailure(err error) *cliJSONError {
	failure := reportedRefusal(run.ctx.Context, "share", err)
	failure.StateChanged = true // the files were sent
	if failure.Code == "invalid_invocation" {
		failure.Code, failure.Category = "link_incomplete", "conflict"
	}
	var own usageError
	var refusal *api.APIError
	if !errors.As(err, &own) && errors.As(err, &refusal) && api.PublicMessage(refusal.Code) == "" && refusal.ServerMessage != "" {
		failure.Message = refusal.ServerMessage // the share route's own words, such as the size it takes
	}
	return failure
}

func (run sendRun) printShared(machine api.UserMachine, batch filetransfer.Batch, link *madeLink, shareErr error) error {
	var failure *cliJSONError
	if shareErr != nil {
		failure = run.shareFailure(shareErr)
		switch {
		case link == nil:
			failure.Recovery = "The files are in " + machine.Alias + "'s Inbox. Share them from there: Files in the console, Share link."
		case link.URL == "":
			failure.Recovery = "The link was made. Look at it with `pb tunnel status " + link.TunnelID + "`, or stop it with `pb tunnel delete " + link.TunnelID + "`."
		}
	}
	if !run.jsonOutput && link != nil && link.URL != "" {
		served := "Served by " + machine.Alias + " until %s, also while this computer is off."
		if machine.ID == run.sourceMachineID {
			served = "Served by this computer (" + machine.Alias + ") until %s. Keep it on: while it is off, the link does not open."
		}
		if _, err := fmt.Fprintf(run.command.OutOrStdout(), "%s\n%s\n%s\nStop it: pb tunnel delete %s\n", link.URL, link.whoCanOpen, strings.Replace(served, "%s", link.ExpiresAt.Local().Format(time.RFC1123), 1), link.TunnelID); err != nil {
			return err
		}
	}
	return run.endShare(struct {
		filetransfer.Batch
		Link *madeLink `json:"link,omitempty"`
	}{batch, link}, failure)
}

// endShare ends the command: the one answer with --json, else the failure in words.
func (run sendRun) endShare(data any, failure *cliJSONError) error {
	if run.jsonOutput {
		encoder := json.NewEncoder(run.command.OutOrStdout())
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(cliJSONEnvelope{SchemaVersion: cliJSONSchemaVersion, OK: failure == nil, Data: data, Error: failure}); err != nil {
			return err
		}
	}
	if failure == nil {
		return nil
	}
	if !run.jsonOutput {
		message := strings.TrimSpace(failure.Message + " " + failure.Recovery)
		if failure.SupportReference != "" {
			message += " Support reference: " + failure.SupportReference + "."
		}
		fmt.Fprintln(run.command.ErrOrStderr(), "pb:", commandhint.Rewrite(message))
	}
	if errors.Is(run.ctx.Context.Err(), context.Canceled) {
		return exitCodeError{code: 130}
	}
	return exitCodeError{code: 1}
}
