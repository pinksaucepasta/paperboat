package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/commandhint"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// pb send to several machines: --to given more than once, a tag, or all. Each machine gets its own ordinary send
// (sendRun.send), so access, approval, limits and offline machines are treated as in a send to it alone.

const (
	// machinesAtOnce is how many workspaces are asked, or machines sent to, at the same time.
	machinesAtOnce = 8
	// askAboveMachines is how many machines a send in a terminal goes to without asking.
	askAboveMachines = 10
	allMachines      = "all"
	tagPrefix        = "tag:"
)

// What became of the send to one machine.
const (
	sendSent    = "sent"
	sendWaiting = "waiting" // kept somewhere until the machine or its owner takes it
	sendFailed  = "failed"
)

func machineGroup(ref string) bool {
	return strings.EqualFold(ref, allMachines) || strings.HasPrefix(ref, tagPrefix)
}

func severalMachines(refs []string) bool {
	return len(refs) > 1 || len(refs) == 1 && machineGroup(strings.TrimSpace(refs[0]))
}

// sendTarget is one machine of the send, with the client bound to the workspace it was found in.
type sendTarget struct {
	api.UserMachine
	client *api.Client
	known  bool // from the daemon's snapshot
}

// sendTurn is one machine's place among those that send at the same time. nil, a send to one machine, never waits.
type sendTurn struct {
	places chan struct{}
	held   bool
}

func (t *sendTurn) begin(ctx context.Context) error {
	if t == nil {
		return nil
	}
	select {
	case t.places <- struct{}{}:
		t.held = true
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *sendTurn) end() {
	if t != nil && t.held {
		t.held = false
		<-t.places
	}
}

// machineSend is the stdout of one machine's send: printSend leaves the outcome here.
type machineSend struct {
	io.Writer
	status, text string
	data         any
}

// printSend is the result of a send: printed, or kept for the list when the send goes to several machines.
func printSend(command *cobra.Command, jsonOutput bool, status string, data any, text string) error {
	out := command.OutOrStdout()
	if one, ok := out.(*machineSend); ok {
		one.status, one.data, one.text = status, data, strings.TrimSpace(text)
		return nil
	}
	if jsonOutput {
		return json.NewEncoder(out).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": data})
	}
	_, err := io.WriteString(out, text)
	return err
}

// machineNotes is the stderr of one machine's send: whole lines with the machine's name before them.
type machineNotes struct {
	all     *sendTransferOutput
	machine sendTarget
	mu      sync.Mutex
	rest    string
}

func (n *machineNotes) Write(p []byte) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	lines := strings.Split(n.rest+string(p), "\n")
	n.rest = lines[len(lines)-1]
	for _, line := range lines[:len(lines)-1] {
		n.all.line(n.all.out, n.machine.Alias+": "+line)
	}
	return len(p), nil
}

// machineSendResult is one machine of the --json answer; data is what a send to it alone answers.
type machineSendResult struct {
	MachineID string        `json:"machine_id"`
	Machine   string        `json:"machine"`
	Status    string        `json:"status"`
	Data      any           `json:"data,omitempty"`
	Error     *cliJSONError `json:"error,omitempty"`
}

func (r machineSendResult) line(text string) string {
	switch r.Status {
	case sendSent:
		return r.Machine + ": sent"
	case sendWaiting:
		return r.Machine + ": waiting. " + text
	}
	return r.Machine + ": not sent. " + commandhint.Rewrite(r.Error.Message)
}

// sendToSeveral sends the files to every machine refs name. One that fails does not stop the others; the command fails
// when any did.
func sendToSeveral(run sendRun, refs []string) error {
	ctx, stderr, stdout := run.ctx.Context, run.command.ErrOrStderr(), run.command.OutOrStdout()
	targets, leftOut, err := sendTargets(ctx, run.client, refs, run.sourceMachineID)
	if err != nil {
		return friendlyCommandError(err)
	}
	if !run.jsonOutput && len(leftOut) > 0 {
		fmt.Fprintf(stderr, "Left out, they take no files from you: %s\n", strings.Join(leftOut, ", "))
	}
	if len(targets) > askAboveMachines && (canAsk(run.command) || askedInHome(run.command)) {
		if err := confirmMutation(run.command, "", fmt.Sprintf("This sends to %d machines. Go on?", len(targets))); err != nil {
			return err
		}
	}
	files := &sharedSources{prepare: run.prepare, platforms: map[string]*filetransfer.PreparedBatch{}}
	defer files.close()
	// A file that is missing or too large is said once, before anything is sent.
	first, err := files.forPlatform(targets[0].Platform)
	if err != nil {
		return err
	}
	run.prepare = files.copyFor
	size := batchTotal(first.Sources)
	if !run.jsonOutput {
		fmt.Fprintf(stderr, "Sending to %d machine%s\n", len(targets), plural(len(targets)))
		folderNotice(stderr, first.Sources)
	}
	output := newSendTransferOutput(stderr, run.jsonOutput, size*int64(len(targets)))
	stopOutput := output.start(ctx, nil)
	results := make([]machineSendResult, len(targets))
	places := make(chan struct{}, machinesAtOnce)
	var sends sync.WaitGroup
	for i, target := range targets {
		one := run
		// Made here and not in the goroutine: taking over the flags writes to the shared flag set.
		one.command = &cobra.Command{Use: run.command.Use}
		one.command.Flags().AddFlagSet(run.command.Flags())
		sends.Go(func() {
			defer safego.Report()
			var text string
			results[i], text = one.sendOne(target, output, &sendTurn{places: places})
			output.settle(target.ID, size, results[i].Status)
			if !run.jsonOutput {
				output.line(stdout, results[i].line(text))
			}
		})
	}
	sends.Wait()
	failed := 0
	for _, result := range results {
		if result.Status == sendFailed {
			failed++
		}
	}
	stopOutput(output.total > 0)
	return severalResult(run, results, failed)
}

// sendOne is the ordinary send to one machine, with a command of its own, its result and words kept for the list.
func (run sendRun) sendOne(target sendTarget, output *sendTransferOutput, turn *sendTurn) (machineSendResult, string) {
	result := machineSendResult{MachineID: target.ID, Machine: target.Alias, Status: sendFailed}
	ctx := run.ctx.Context
	err := turn.begin(ctx)
	defer turn.end()
	one := &machineSend{Writer: io.Discard}
	if err == nil {
		run.command.SetContext(ctx)
		run.command.SetOut(one)
		run.command.SetErr(&machineNotes{all: output, machine: target})
		run.client, run.turn = target.client, turn
		err = run.send(target.UserMachine, target.known)
	}
	if err == nil {
		result.Status, result.Data = one.status, one.data
		return result, one.text
	}
	result.Error = reportedRefusal(ctx, "send", err)
	return result, ""
}

// reportedRefusal is one failed part of a command that goes on, in the words of a failed command, and reports it like one.
func reportedRefusal(ctx context.Context, operation string, err error) *cliJSONError {
	failure := classifyCommandFailure(err)
	refusal := classifyCLIJSONFailure(err, failure)
	switch failure.kind {
	case commandUnexpected:
		refusal.SupportReference = errorreport.Current().CaptureFailure(ctx, "paperboat-cli", operation, "command", "unexpected_cli_failure", err).SupportReference
	case commandOperational, commandDeadline, commandRejected:
		errorreport.Current().ObserveFailure(ctx, "paperboat-cli", operation, "command", "command_failed", err)
	}
	return &refusal
}

// severalResult ends the command: with --json one answer that lists every machine, else how many failed.
func severalResult(run sendRun, results []machineSendResult, failed int) error {
	canceled := run.ctx.Context.Err()
	summary := fmt.Sprintf("%d of %d machines did not get the files.", failed, len(results))
	if run.jsonOutput {
		answer := cliJSONEnvelope{SchemaVersion: cliJSONSchemaVersion, OK: failed == 0, Data: map[string]any{"machines": results}}
		if failed > 0 {
			answer.Error = &cliJSONError{Code: "send_incomplete", Category: "conflict", Message: summary, StateChanged: failed < len(results), Recovery: "Each machine's error says why. Send again to those machines only."}
		}
		encoder := json.NewEncoder(run.command.OutOrStdout())
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(answer); err != nil {
			return err
		}
	} else if failed > 0 && canceled == nil {
		fmt.Fprintln(run.command.ErrOrStderr(), "pb:", summary)
	}
	switch {
	case failed == 0:
		return nil
	case canceled != nil && !run.jsonOutput:
		return canceled
	case canceled != nil:
		return exitCodeError{code: 130}
	}
	return exitCodeError{code: 1}
}

// sharedSources are the files of the send, hashed once. Each machine reads its own copy, under the names it can store.
type sharedSources struct {
	prepare   func(platform string) (*filetransfer.PreparedBatch, error)
	mu        sync.Mutex
	first     *filetransfer.PreparedBatch
	platforms map[string]*filetransfer.PreparedBatch
}

func (s *sharedSources) forPlatform(platform string) (batch *filetransfer.PreparedBatch, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if batch = s.platforms[platform]; batch != nil {
		return batch, nil
	}
	if s.first == nil {
		if batch, err = s.prepare(platform); err == nil {
			s.first = batch
		}
	} else {
		batch, err = s.first.Copy(receivable(platform))
	}
	if err == nil {
		s.platforms[platform] = batch
	}
	return batch, err
}

func (s *sharedSources) copyFor(platform string) (*filetransfer.PreparedBatch, error) {
	batch, err := s.forPlatform(platform)
	if err != nil {
		return nil, folderChanged(err)
	}
	return batch.Copy(receivable(platform))
}

func (s *sharedSources) close() {
	for _, batch := range s.platforms {
		_ = batch.Close()
	}
}

func receivable(platform string) func(string) string {
	return func(name string) string { return transfername.Receivable(platform, name) }
}

// sendTargets is every machine refs name, once each and in that order. leftOut names machines of a tag that take no
// files from this person. A name that is not found, or a group without a machine, fails before anything is sent.
func sendTargets(ctx context.Context, client *api.Client, refs []string, thisMachine string) (targets []sendTarget, leftOut []string, err error) {
	var listed []api.UserMachine // the workspace's computers and apps, read for the first tag or all
	seen := map[string]bool{}
	add := func(target sendTarget) {
		if !seen[target.ID] {
			seen[target.ID] = true
			targets = append(targets, target)
		}
	}
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			return nil, nil, localArgumentError("--to needs a machine, tag:<name> or all.")
		}
		if !machineGroup(ref) {
			target, err := namedTarget(ctx, client, ref)
			if err != nil {
				return nil, nil, err
			}
			add(target)
			continue
		}
		tags, err := refTags(ref)
		if err != nil {
			return nil, nil, err
		}
		if listed == nil {
			if listed, err = client.ListMachines(ctx, nil); err != nil {
				return nil, nil, err
			}
		}
		tagged, usable := 0, 0
		for _, machine := range listed {
			// An app has tags, but "all" is every computer: files do not go to a phone unless it is named or tagged.
			if machine.Phone != nil && len(tags) == 0 {
				continue
			}
			if slices.ContainsFunc(tags, func(tag string) bool { return !slices.Contains(machine.Tags, tag) }) {
				continue
			}
			tagged++
			if receivesFiles(machine, thisMachine) && (machine.Phone != nil || sendable(machine)) { // an app has no seat
				usable++
				add(sendTarget{UserMachine: machine, client: client})
			} else if len(tags) > 0 && machine.ID != thisMachine && !slices.Contains(leftOut, machine.Alias) {
				leftOut = append(leftOut, machine.Alias)
			}
		}
		if usable == 0 {
			return nil, nil, noMachineInGroup(tags, tagged)
		}
	}
	return targets, leftOut, nil
}

// namedTarget finds one machine as a send to it alone does. Its own client: a machine found in another workspace binds it.
func namedTarget(ctx context.Context, client *api.Client, ref string) (sendTarget, error) {
	own, err := client.ForWorkspace(client.Workspace())
	if err != nil {
		return sendTarget{}, err
	}
	if machine, known := resolveWarmUserMachine(ctx, ref); known {
		return sendTarget{UserMachine: machine, client: own, known: true}, nil
	}
	machine, err := resolveMachineOrPhone(ctx, own, ref)
	return sendTarget{UserMachine: machine, client: own}, err
}

// refTags are the tags a machine must all have: none for all, one for tag:ci, two for tag:ci+web. A tag name has no plus.
func refTags(ref string) ([]string, error) {
	if strings.EqualFold(ref, allMachines) {
		return nil, nil
	}
	tags := strings.Split(strings.TrimPrefix(ref, tagPrefix), "+")
	for i, name := range tags {
		name = strings.TrimPrefix(name, tagPrefix)
		if !validTagName(name) {
			return nil, localArgumentError(fmt.Sprintf("invalid tag in --to %q: write tag:<name>, or tag:<name>+<name> for machines with both, with lowercase letters, digits, '.', '_' or '-'", ref))
		}
		tags[i] = tagPrefix + name
	}
	return tags, nil
}

func noMachineInGroup(tags []string, tagged int) error {
	message := "No other machine in this workspace takes files from you. `pb ls` shows them."
	if named := strings.Join(tags, " and "); len(tags) > 0 && tagged == 0 {
		message = fmt.Sprintf("No machine in this workspace has %s. `pb ls` shows the tags.", named)
	} else if len(tags) > 0 {
		message = fmt.Sprintf("No other machine with %s takes files from you. `pb ls --wide` shows what you may do on each.", named)
	}
	return usageError{err: errors.New(message), publicMessage: message, refusal: true}
}
