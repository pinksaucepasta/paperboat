package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	filetransfer "github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func sendCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "send [path...] [--to <machine>...]",
		Short: "Send files or folders to a machine's Paperboat Inbox",
		Args: commandArgs(func(command *cobra.Command, args []string) error {
			if len(args) == 0 && !jsonOutputRequested(command) && hostDependenciesOf(command.Context()).isTerminal() {
				return nil
			}
			if len(args) == 0 {
				return localArgumentError("pb send needs a file or folder." + commandExample(command))
			}
			return nil
		}),
		RunE: runSendCommand,
	}
	command.Flags().StringArray("to", nil, "machine name or ID, tag:<name> for every machine with that tag (tag:<name>+<name>: with all of them), or all; repeat it to send to several")
	command.Flags().String("session", "", "terminal session ID for destination context")
	command.Flags().Bool("json", false, "print a JSON result to stdout and progress events to stderr")
	command.Flags().Bool("no-wait", false, "when the recipient approves sends by hand, ask and exit instead of waiting (nothing is sent; the request stays in their list)")
	command.Flags().Bool("unlimited", false, "send any size, only directly or through your own relay; waits while neither is available (default: your account's transfer mode; a self-hosted server has no size limit)")
	command.Flags().String("hold-on", "", "machine that keeps the files, sealed, while the destination is offline, for at most 7 days (default: this machine; connected storage keeps them instead)")
	command.Flags().String("as-account", "", "send only when signed in as this account (the console's sends)")
	_ = command.Flags().MarkHidden("as-account")
	command.Flags().String("inside", "", "the one path is inside this folder and is sent only if it stays there, through no link (the console's sends)")
	_ = command.Flags().MarkHidden("inside")
	addYesFlag(command)
	command.Flags().Lookup("yes").Usage = fmt.Sprintf("send to more than %d machines without asking", askAboveMachines)
	addSendManagementCommands(command)
	return command
}

func runSendCommand(cobraCommand *cobra.Command, paths []string) error {
	if len(paths) == 0 {
		return sendFromScreen(cobraCommand)
	}
	jsonOutput, _ := cobraCommand.Flags().GetBool("json")
	destinationRefs, _ := cobraCommand.Flags().GetStringArray("to")
	sessionID, _ := cobraCommand.Flags().GetString("session")
	if sessionID == "" && !cobraCommand.Flags().Changed("session") {
		sessionID = strings.TrimSpace(os.Getenv("PAPERBOAT_TERMINAL_SESSION_ID"))
	}
	run, err := newSendRun(cobraCommand, paths, jsonOutput)
	if err != nil {
		return err
	}
	run.sessionID = sessionID
	ctx, client, sourceMachineID := run.ctx, run.client, run.sourceMachineID
	if severalMachines(destinationRefs) {
		return sendToSeveral(run, destinationRefs)
	}
	destinationRef := strings.Join(destinationRefs, "") // one at most
	var destination api.UserMachine
	known := false // from the daemon's snapshot: the server decides on the prepare call, and is asked why it refused
	if strings.TrimSpace(destinationRef) != "" {
		if destination, known = resolveWarmUserMachine(ctx.Context, destinationRef); !known {
			destination, err = resolveMachineOrPhone(ctx.Context, client, destinationRef)
		}
		if err != nil {
			return friendlyCommandError(err)
		}
	} else {
		var configured api.TransferDestinationDefault
		var defaultErr error
		if strings.TrimSpace(sessionID) != "" {
			configured, defaultErr = client.TerminalSessionTransferDestination(ctx.Context, sessionID)
		}
		if defaultErr == nil && !configured.Configured {
			configured, defaultErr = client.TransferDestinationDefault(ctx.Context)
		}
		if defaultErr != nil {
			return friendlyCommandError(defaultErr)
		}
		if configured.Configured && configured.Machine != nil {
			if destination, err = inItsWorkspace(ctx.Context, client, signedInAccount(cobraCommand).ID, *configured.Machine); err != nil {
				return friendlyCommandError(err)
			}
		} else if sessionID != "" {
			eligible, eligibleErr := sessionWriterMachines(ctx.Context, client, sessionID)
			if eligibleErr != nil {
				return friendlyCommandError(eligibleErr)
			}
			eligible = slices.DeleteFunc(eligible, func(machine api.UserMachine) bool { return machine.ID == sourceMachineID })
			switch len(eligible) {
			case 0:
				return localArgumentError("No transfer destination is attached to this terminal session. Name the receiving machine with --to <machine>.")
			case 1:
				destination = eligible[0]
			default:
				if jsonOutput || !term.IsTerminal(int(os.Stdin.Fd())) {
					return localArgumentError("More than one machine can receive this transfer; name one with --to <machine> (`pb ls` shows them).")
				}
				index, promptErr := chooseIndex(cobraCommand.Context(), "Choose a transfer destination", "Eligible machines for this session", len(eligible), func(index int) selector.Item {
					machine := eligible[index]
					return selector.Item{ID: machine.ID, Title: machine.Alias, Description: preferenceDetails(cobraCommand.Context(), "machines", map[string]string{"status": machineStatusSummary(machine), "platform": machine.Platform, "id": machine.ID})}
				})
				if promptErr != nil {
					return promptErr
				}
				destination = eligible[index]
			}
		} else if !jsonOutput && hostDependenciesOf(ctx.Context).isTerminal() {
			if destination, err = chooseReceiver(cobraCommand); err != nil {
				return err
			}
		} else {
			return localArgumentError("Name the receiving machine with --to <machine> (or set a default with `pb send destination set <machine>`).")
		}
	}
	return run.send(destination, known)
}

// sendRun is one pb send: what its sends to each machine have in common.
type sendRun struct {
	command                    *cobra.Command
	ctx                        *command.Context
	dependencies               *deps
	client                     *api.Client
	sourceMachineID, sessionID string
	jsonOutput                 bool
	// prepare opens and hashes the files under the names platform can store. The caller closes the batch.
	prepare func(platform string) (*filetransfer.PreparedBatch, error)
	// turn is set when the send goes to several machines: this one's place among the few that send at once.
	turn *sendTurn
}

// newSendRun is the send of paths from this computer, for pb send and pb share.
func newSendRun(cobraCommand *cobra.Command, paths []string, jsonOutput bool) (sendRun, error) {
	ctx := actionContext(cobraCommand, paths)
	dependencies, err := buildDeps(ctx)
	if err != nil {
		return sendRun{}, err
	}
	if account, _ := cobraCommand.Flags().GetString("as-account"); account != "" && signedInAccount(cobraCommand).ID != account {
		return sendRun{}, config.ErrNoCredentials // signed in as somebody else: their rights and name are not the asker's
	}
	client, err := newWorkspaceAPIClient(ctx, dependencies.cfg.ServerURL, dependencies.auth)
	if err != nil {
		return sendRun{}, err
	}
	sourceMachineID, err := configuredMachineID()
	if err != nil {
		return sendRun{}, err
	}
	if err := requireLocalDaemonService(ctx.Context, dependencies.cfg); err != nil {
		return sendRun{}, fmt.Errorf("prepare local peer transport: %w", err)
	}
	return sendRun{command: cobraCommand, ctx: ctx, dependencies: dependencies, client: client, sourceMachineID: sourceMachineID, jsonOutput: jsonOutput, prepare: func(platform string) (*filetransfer.PreparedBatch, error) {
		return prepareSendPaths(ctx.Context, cobraCommand, client, paths, platform)
	}}, nil
}

// send is the one way files go to one machine. known: destination comes from the daemon's snapshot, so the server decides
// on the prepare call, and is asked why it refused.
func (run sendRun) send(destination api.UserMachine, known bool) error {
	cobraCommand, ctx, dependencies, client := run.command, run.ctx, run.dependencies, run.client
	sourceMachineID, sessionID, jsonOutput := run.sourceMachineID, run.sessionID, run.jsonOutput
	if destination.Phone != nil {
		if dependencies.peerLocal == nil {
			return errors.New("local daemon transport is unavailable for native file transfer")
		}
		return runSendToApp(ctx.Context, cobraCommand, client, dependencies.peerLocal, sourceMachineID, destination, run.prepare, jsonOutput, run.turn != nil)
	}
	if !known {
		if err := destinationRefusal(destination, sessionID); err != nil {
			return err
		}
	}

	if !jsonOutput && run.turn == nil {
		fmt.Fprintf(cobraCommand.ErrOrStderr(), "Sending to %s (%s)\n", destination.Alias, destination.ID)
	}
	if destination.ID != sourceMachineID && dependencies.peerLocal != nil {
		// The destination is known: its peer session dial overlaps hashing and the prepare call.
		warmPeerSessionBeforeDescriptor(ctx.Context, dependencies.peerLocal, destination)
	}
	holderID := ""
	if name, _ := cobraCommand.Flags().GetString("hold-on"); strings.TrimSpace(name) != "" {
		// Its own client: a holder found in another workspace binds it, and the send stays in its own workspace.
		own, err := client.ForWorkspace(client.Workspace())
		if err != nil {
			return err
		}
		holder, err := resolveUserMachine(ctx.Context, own, name)
		if err != nil {
			return friendlyCommandError(err)
		}
		holderID = holder.ID
	}
	var sendMode <-chan sendModeAnswer
	if account := signedInAccount(cobraCommand).ID; destination.ID != sourceMachineID && account != "" && destination.OwnerAccount == account {
		sendMode = ownSendMode()
	} else if destination.ID != sourceMachineID {
		sendMode = askSendMode(ctx.Context, client, sourceMachineID, destination.ID, holderID)
	}
	prepared, err := run.prepare(destination.Platform)
	if err != nil {
		return err
	}
	defer prepared.Close()
	if err := receiverNameRefusal(destination.Alias, destination.Platform, prepared.Sources); err != nil {
		return err
	}
	if !jsonOutput {
		renameNotice(cobraCommand.ErrOrStderr(), destination.Alias, prepared.Sources)
		if run.turn == nil {
			folderNotice(cobraCommand.ErrOrStderr(), prepared.Sources)
		}
	}
	batchID, err := filetransfer.NewBatchID()
	if err != nil {
		return err
	}
	requestFiles := make([]api.TeamInboxFile, len(prepared.Sources))
	for i, source := range prepared.Sources {
		requestFiles[i] = api.TeamInboxFile{Basename: source.Basename, Size: source.Size, SHA256: hex.EncodeToString(source.SHA256[:]), Directory: source.Folder != nil}
	}
	requestUUID, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	requestID := "request_" + requestUUID.String()
	operationID := newIdempotencyKey()
	var acceptance api.TeamInboxRequest
	var prepared_ *api.SendPrepareResponse
	var list sentList
	if destination.ID == sourceMachineID {
		// This computer is the destination: no descriptor, only the inbox request.
		acceptance, err = retryWhileMachineOffline(ctx.Context, func() (api.TeamInboxRequest, error) {
			return client.CreateTeamInboxRequest(ctx.Context, api.TeamInboxRequest{RequestID: requestID, SourceMachineID: sourceMachineID, DestinationMachineID: destination.ID, BatchID: batchID, FileCount: len(requestFiles), TotalBytes: batchTotal(prepared.Sources), ExpiresAt: serverclock.Now().UTC().Add(10 * time.Minute)}, operationID)
		})
	} else {
		// One round trip replaces creating the inbox request, reading the transfer-mode preference and issuing the
		// descriptor: each was a full trip to a control plane that can be 150 ms away.
		var response api.SendPrepareResponse
		response, list, err = prepareSend(sureOffline(ctx.Context, destination), client, api.SendPrepareRequest{DestinationMachineID: destination.ID, SourceMachineID: sourceMachineID, HolderMachineID: holderID, SessionID: sessionID, RequestID: requestID, OperationID: operationID, BatchID: batchID, ExpiresAt: serverclock.Now().UTC().Add(10 * time.Minute), TransferMode: unlimitedFlagMode(cobraCommand), DeclaredBytes: batchTotal(prepared.Sources)}, requestFiles, sendMode)
		defer clear(list.key)
		acceptance, prepared_ = response.Request, &response
		if acceptance.Status == "consumed" {
			// A retried call after a lost answer: the approval was consumed by the first one and the descriptor is minted again.
			acceptance.Status = "approved"
		}
	}
	if err != nil {
		if limit := serverTransferLimit(err, prepared.Sources); limit != nil {
			return limit
		}
		if known && !machineOfflineError(err) && !api.Unreachable(err) {
			// The machine as the server has it now says more than the refusal: revoked, or its policy turned files off.
			current, currentErr := client.GetUserMachine(ctx.Context, destination.ID)
			if currentErr == nil {
				currentErr = destinationRefusal(current, sessionID)
			}
			if currentErr != nil {
				return friendlyCommandError(currentErr)
			}
		}
		return friendlyCommandError(forTransferMachine(ctx.Context, client, sessionID, destination.Alias, err))
	}
	if jsonOutput && run.turn == nil {
		// The first event says the send was accepted: a refused sign-in or destination ends before it.
		newSendTransferOutput(cobraCommand.ErrOrStderr(), true, batchTotal(prepared.Sources)).writeProgress(false)
	}
	if acceptance.Stored {
		if acceptance.HeldMachineID == "" {
			return sendStoredFiles(ctx.Context, cobraCommand, client, acceptance, prepared.Sources, list.key, destination, jsonOutput, nil)
		}
		if dependencies.peerLocal == nil {
			return errors.New("local daemon transport is unavailable for native file transfer")
		}
		holderClient, err := anyWorkspaceClient(ctx.Context, dependencies)
		if err != nil {
			return friendlyCommandError(err)
		}
		return sendStoredFiles(ctx.Context, cobraCommand, client, acceptance, prepared.Sources, list.key, destination, jsonOutput, func(ctx context.Context, sealed filetransfer.Source, output *sendTransferOutput, waiting func(string)) error {
			return moveSealed(ctx, holderClient, dependencies.peerLocal, acceptance.RequestID, "", acceptance.HeldMachineName, sealed, output.committed, waiting)
		})
	}
	if noWait, _ := cobraCommand.Flags().GetBool("no-wait"); noWait && acceptance.Status == "pending" {
		asked := fmt.Sprintf("Asked %s to approve (%s). Nothing was sent yet: run the same pb send again once it is approved.\n", destination.Alias, acceptance.RequestID)
		if run.turn != nil {
			return printSend(cobraCommand, jsonOutput, sendWaiting, map[string]any{"request_id": acceptance.RequestID, "status": acceptance.Status}, asked)
		}
		fmt.Fprint(cobraCommand.ErrOrStderr(), asked)
		return nil
	}
	if acceptance.Status == "pending" {
		run.turn.end() // a person decides: meanwhile another machine's send can go
		endApproval := func(bool) {}
		if !jsonOutput {
			endApproval = hostruntimecmd.StartWaitStep(cobraCommand.ErrOrStderr(), fmt.Sprintf("Waiting for recipient approval (%s)...", acceptance.RequestID))
		}
		for acceptance.Status == "pending" {
			select {
			case <-ctx.Context.Done():
				endApproval(false)
				return ctx.Context.Err()
			case <-time.After(2 * time.Second):
			}
			acceptance, err = client.TeamInboxRequest(ctx.Context, acceptance.RequestID)
			if err != nil {
				endApproval(false)
				return friendlyCommandError(err)
			}
		}
		endApproval(acceptance.Status != "declined")
		if err := run.turn.begin(ctx.Context); err != nil {
			return err
		}
	}
	if acceptance.Status == "declined" {
		return commandRejection{reason: commandRejectInboxDeclined}
	}
	if acceptance.Status != "approved" && acceptance.Status != "not_required" {
		return fmt.Errorf("file transfer was not accepted: %s", acceptance.Status)
	}
	var batch filetransfer.Batch
	var closeErr error
	if destination.ID == sourceMachineID {
		// This computer is the destination: the files are copied into its own Inbox, with no transfer.
		batch, err = deliverToThisComputer(batchID, sourceMachineID, destination.ID, destination.OwnerAccount, prepared.Sources)
		if err != nil {
			return err
		}
	} else {
		descriptorRequestID, descriptorDigest := acceptance.RequestID, acceptance.ManifestDigest
		if acceptance.Status == "not_required" {
			descriptorRequestID, descriptorDigest = "", ""
		}
		mode := prepared_.FileTransferMode
		if mode == "" {
			mode = "automatic"
		}
		if prepared_.Descriptor == nil {
			// Approval finished minutes after prepare: the account preference may have changed since.
			mode = sendTransferMode(ctx.Context, cobraCommand, client)
		}
		declared := api.TransferDeclaration{Mode: mode, Bytes: batchTotal(prepared.Sources)}
		var descriptor api.FileTransfer
		if prepared_.Descriptor != nil {
			descriptor = *prepared_.Descriptor
		} else {
			// Manual approval finished after the prepare call: the descriptor of the now-approved request.
			descriptor, err = retryWhileMachineOffline(ctx.Context, func() (api.FileTransfer, error) {
				return client.MachineFileTransferDescriptorForRequest(ctx.Context, destination.ID, sourceMachineID, sessionID, descriptorRequestID, descriptorDigest, declared)
			})
			if err != nil {
				return friendlyCommandError(forTransferMachine(ctx.Context, client, sessionID, destination.Alias, err))
			}
		}
		var accessSessionIDs []string
		if descriptor.Auth.AccessSessionID != "" {
			accessSessionIDs = append(accessSessionIDs, descriptor.Auth.AccessSessionID)
		}
		defer func() { releaseTransferAccess(ctx.Context, client, accessSessionIDs) }()
		target := &resolver.FileTransferTarget{
			Endpoint: descriptor.Endpoint, SourceMachineID: descriptor.SourceMachineID,
			DestinationMachineID: descriptor.DestinationMachineID, InitiatingUserID: descriptor.InitiatingUserID,
			Auth:   resolver.AuthTarget{Method: descriptor.Auth.Method, Token: descriptor.Auth.Token, ExpiresAt: descriptor.Auth.ExpiresAt.UTC().Format(time.RFC3339Nano), ResourceID: descriptor.Auth.AccessSessionID},
			Policy: descriptor.Policy,
		}
		if err := filetransfer.ValidateSources(prepared.Sources, declaredTransferLimits(fileTransferLimits(target), declared)); err != nil {
			return err
		}
		if target.Endpoint == "" || target.Auth.Method != "bearer" || target.Auth.Token == "" {
			return errors.New("server returned an invalid file transfer descriptor")
		}
		retention := time.Duration(target.Policy.RetentionSeconds) * time.Second
		if retention <= 0 || retention > 7*24*time.Hour {
			retention = 7 * 24 * time.Hour
		}
		expiresAt := serverclock.Now().UTC().Truncate(time.Second).Add(retention)
		if localSender, localErr := localFileTransferSenderFromEnvironment(); localErr != nil {
			return localErr
		} else if localSender != nil {
			if sessionID == "" {
				return commandRejection{reason: commandRejectHostLocalSendNoSession}
			}
			batch, err = localSender.SendNativeBatch(ctx.Context, batchID, sourceMachineID, destination.ID, descriptor.InitiatingUserID, sessionID, prepared.Sources, expiresAt)
		} else {
			if dependencies.peerLocal == nil {
				return errors.New("local daemon transport is unavailable for native file transfer")
			}
			grantForDescriptor := func(grantCtx context.Context, current api.FileTransfer) (filetransfer.NativeGrant, error) {
				if current.Endpoint != descriptor.Endpoint || current.SourceMachineID != descriptor.SourceMachineID || current.DestinationMachineID != descriptor.DestinationMachineID || current.InitiatingUserID != descriptor.InitiatingUserID || current.Policy != descriptor.Policy || current.Auth.Method != "bearer" || current.Auth.Token == "" || !current.Auth.ExpiresAt.After(serverclock.Now()) {
					return filetransfer.NativeGrant{}, errors.New("renewed transfer authorization changed the approved resource or policy")
				}
				lease, leaseErr := dependencies.peerLocal.PrepareFileTransfer(grantCtx, fileTransferLeaseRequest(destination.ID, destination.EnvironmentID, uint64(destination.InstallationGeneration), batchID, current.Auth.Token, current.Auth.AccessSessionID, current.Auth.ExpiresAt, current.Policy, declared))
				if leaseErr != nil {
					return filetransfer.NativeGrant{}, leaseErr
				}
				return filetransfer.NativeGrant{Endpoint: current.Endpoint, Auth: filetransfer.Auth{Token: current.Auth.Token, ExpiresAt: current.Auth.ExpiresAt}, Binding: filetransfer.Binding{SourceMachineID: current.SourceMachineID, DestinationMachineID: current.DestinationMachineID, InitiatingUserID: current.InitiatingUserID}, Policy: descriptorFileTransferPolicy(&resolver.FileTransferTarget{Policy: current.Policy}), Lease: lease}, nil
			}
			initialGrant, grantErr := grantForDescriptor(ctx.Context, descriptor)
			if grantErr != nil {
				return grantErr
			}
			nativeClient, nativeErr := filetransfer.NewRenewableNativeClient(initialGrant, func(renewCtx context.Context) (filetransfer.NativeGrant, error) {
				fresh, renewErr := retryRenewalOnLimit(renewCtx, func() (api.FileTransfer, error) {
					return client.MachineFileTransferDescriptorForRequest(renewCtx, destination.ID, sourceMachineID, sessionID, descriptorRequestID, descriptorDigest, declared)
				})
				if renewErr != nil {
					return filetransfer.NativeGrant{}, forTransferMachine(renewCtx, client, sessionID, destination.Alias, renewErr)
				}
				accessSessionIDs = append(accessSessionIDs, fresh.Auth.AccessSessionID)
				return grantForDescriptor(renewCtx, fresh)
			})
			if nativeErr != nil {
				return errors.Join(nativeErr, initialGrant.Lease.Close())
			}
			approved, approvedErr := list.approved()
			if approvedErr != nil {
				return errors.Join(approvedErr, nativeClient.Close())
			}
			var progress *transferProgress
			if acceptance.Status == "approved" && acceptance.RequestID != "" {
				progress = newTransferProgress(client, acceptance.RequestID, declared.Mode)
			}
			output := newSendTransferOutput(cobraCommand.ErrOrStderr(), jsonOutput, declared.Bytes)
			nativeClient.Committed = func(id string, offset int64) {
				output.committed(id, offset)
				if progress != nil {
					progress.Committed(id, offset)
				}
			}
			var lookup func(context.Context)
			if declared.Mode == "automatic" {
				lookup = func(ctx context.Context) {
					// A send that is over before anyone could wonder why it is slow does not ask.
					select {
					case <-ctx.Done():
					case <-time.After(slowSendNotice):
						output.reportBandwidth(ctx, client, destination.OwnerTeamID)
					}
				}
			}
			stopOutput := output.start(ctx.Context, lookup)
			nativeClient.DestinationName = destination.Alias
			nativeClient.Approved = approved
			nativeClient.Waiting = func(message string) {
				if progress != nil {
					progress.Waiting(message)
				}
				output.waiting(message)
			}
			err = queueWhileBusy(ctx.Context, destination.Alias, nativeClient.Waiting, func() (sendErr error) {
				batch, sendErr = nativeClient.SendBatch(ctx.Context, batchID, sessionID, prepared.Sources)
				return sendErr
			})
			stopOutput(err == nil)
			if progress != nil {
				progress.end(err)
			}
			err = folderChanged(destinationBusy(destination.Alias, destinationFileTooLarge(destination.Alias, destinationStorageFull(destination.Alias, destinationGone(destination.Alias, err)))))
			closeErr = nativeClient.Close()
		}
		if err != nil {
			if closeErr != nil {
				err = errors.Join(err, closeErr)
			}
			if sessionID == "" && ctx.Context.Err() == nil {
				if reason := accessWithdrawn(ctx.Context, client, destination, "files"); reason != "" {
					return accessEndedError{reason: reason, cause: err}
				}
			}
			return transferCut(err)
		}
	}
	if acceptance.Status == "approved" {
		if err := client.CompleteTeamInboxRequest(localapi.AfterCommand(ctx.Context), acceptance.RequestID, acceptance.ManifestDigest); err != nil {
			reportDeliveredReceiptFailure(ctx.Context, cobraCommand.ErrOrStderr(), jsonOutput, err)
		}
	}
	warnTransferClose(cobraCommand.ErrOrStderr(), closeErr)
	var delivered strings.Builder
	for i, item := range batch.Transfers {
		path := item.ReceiptPath
		if i < len(batch.Paths) && batch.Paths[i] != "" {
			path = batch.Paths[i]
		}
		note := ""
		if i < len(prepared.Sources) {
			note = folderSuffix(prepared.Sources[i])
		}
		fmt.Fprintf(&delivered, "%s: delivered to %s on %s%s\n", item.Basename, path, destination.Alias, note)
	}
	return printSend(cobraCommand, jsonOutput, sendSent, batch, delivered.String())
}

// warnTransferClose tells of a connection that did not close after every file arrived: the send itself succeeded.
func warnTransferClose(writer io.Writer, err error) {
	if err != nil {
		fmt.Fprintf(writer, "Warning: the files were delivered, but closing the connection failed: %v\n", err)
	}
}

// transferCutError is a transfer whose stream ended early and outlived the client's own resume window: the link failed,
// not pb. Only the transfer step names it; an unexpected EOF anywhere else stays a bug report.
type transferCutError struct{ cause error }

func (e transferCutError) Error() string { return "file transfer: " + e.cause.Error() }
func (e transferCutError) Unwrap() error { return e.cause }

// transferCut marks a transfer failure that is one unbranched chain ending in io.ErrUnexpectedEOF.
func transferCut(err error) error {
	for current, count := err, 0; current != nil && count < 8; count++ {
		if current == io.ErrUnexpectedEOF {
			return transferCutError{cause: err}
		}
		wrapper, ok := current.(interface{ Unwrap() error })
		if !ok {
			break
		}
		current = wrapper.Unwrap()
	}
	return err
}

// batchTotal is the declared size of a send: every prepared file, directories expanded.
func batchTotal(sources []filetransfer.Source) int64 {
	var total int64
	for _, source := range sources {
		total += source.Size
	}
	return total
}

// fileTransferLeaseRequest is the one daemon lease request for every native transfer (pb send, pb connect,
// transfer commands). The lease covers the policy bound (automatic_max_batch_bytes) or the declared total when
// larger, plus room for the transfer's own framing,
// capped at the daemon's 1 TiB lease limit so an Unlimited send of that size is not refused locally.
func fileTransferLeaseRequest(machineID, environmentID string, generation uint64, operationID, credential, accessSessionID string, deadline time.Time, policy api.FileTransferPolicy, declared api.TransferDeclaration) localapi.FileTransferRequest {
	limit, _ := policy.Bounds()
	return localapi.FileTransferRequest{Schema: localapi.FileTransferSchemaV1, MachineID: machineID, EnvironmentID: environmentID, MachineGeneration: generation, OperationID: operationID, Credential: credential, AccessSessionID: accessSessionID, Deadline: deadline, MaximumBytes: min(uint64(max(limit, declared.Bytes))+1<<20, 1<<40), TransferMode: declared.Mode}
}

// unlimitedTransferLimits bound an Unlimited send only by file count: no Paperboat size limit applies.
var unlimitedTransferLimits = filetransfer.Limits{MaxFileBytes: 1 << 40, MaxBatchFiles: filetransfer.DefaultMaxBatchFiles, MaxBatchBytes: 1 << 40}

// prepareSendPaths is prepareSendSources for the paths of the command line.
func prepareSendPaths(ctx context.Context, command *cobra.Command, client *api.Client, paths []string, platform string) (*filetransfer.PreparedBatch, error) {
	if inside, _ := command.Flags().GetString("inside"); inside != "" {
		if len(paths) != 1 || filepath.IsAbs(paths[0]) {
			return nil, localArgumentError("--inside takes one path, relative to that folder.")
		}
		prepared, err := prepareSendSources(ctx, command, client, paths, platform)
		return prepared, missingSendSource(err, nil)
	}
	absolute := make([]string, len(paths))
	for i, path := range paths {
		var err error
		if absolute[i], err = sendSourcePath(path); err != nil {
			return nil, err
		}
	}
	prepared, err := prepareSendSources(ctx, command, client, absolute, platform)
	return prepared, missingSendSource(err, absolute)
}

// prepareSendSources prepares the files with the Automatic bound before any network call; only a send that
// exceeds it asks for the account's mode, and an Unlimited send (the flag or the account's preference) is
// prepared without a size bound.
// Names the receiving OS cannot store are sent under their portable form (renameNotice says which), as a browser saves them.
func prepareSendSources(ctx context.Context, command *cobra.Command, client *api.Client, paths []string, platform string) (*filetransfer.PreparedBatch, error) {
	rename := func(name string) string { return transfername.Receivable(platform, name) }
	unlimited, automatic := unlimitedTransferLimits, automaticTransferLimits
	unlimited.Rename, automatic.Rename = rename, rename
	inside, _ := command.Flags().GetString("inside")
	unlimited.Inside, automatic.Inside = inside, inside
	if flag, _ := command.Flags().GetBool("unlimited"); flag {
		return filetransfer.Prepare(paths, unlimited)
	}
	prepared, err := filetransfer.Prepare(paths, automatic)
	var limit *filetransfer.LimitError
	if errors.As(err, &limit) && sendTransferMode(ctx, command, client) == "unlimited" {
		return filetransfer.Prepare(paths, unlimited)
	}
	return prepared, err
}

// sendTransferMode is --unlimited, else the account's preference, else Automatic.
func sendTransferMode(ctx context.Context, command *cobra.Command, client *api.Client) string {
	if unlimited, _ := command.Flags().GetBool("unlimited"); unlimited {
		return "unlimited"
	}
	if mode, err := client.FileTransferMode(ctx); err == nil {
		return mode
	}
	return "automatic"
}

// declaredTransferLimits widens the descriptor policy's Automatic size bound to none for an Unlimited send.
func declaredTransferLimits(policy filetransfer.Limits, declared api.TransferDeclaration) filetransfer.Limits {
	if declared.Mode == "unlimited" {
		policy.MaxFileBytes, policy.MaxBatchBytes = unlimitedTransferLimits.MaxFileBytes, unlimitedTransferLimits.MaxBatchBytes
	}
	return policy
}

// missingSendSource names a source the user gave that cannot be opened or is neither a regular file nor a folder; other preparation errors pass through.
// Only a path from the command line is echoed, never one Paperboat opened itself.
func missingSendSource(err error, sources []string) error {
	var notRegular *filetransfer.NotRegularError
	if errors.As(err, &notRegular) && slices.Contains(sources, notRegular.Path) {
		message := notRegular.Path + " is not a regular file or a folder (a device, socket or pipe). Paperboat sends files and folders only."
		return usageError{err: err, publicMessage: message, refusal: true}
	}
	var notShared *filetransfer.NotSharedError
	if errors.As(err, &notShared) {
		return usageError{err: err, publicMessage: notShared.Error() + ". Nothing was sent.", refusal: true}
	}
	var tooMany *filetransfer.FolderEntriesError
	if errors.As(err, &tooMany) {
		message := fmt.Sprintf("%s holds more than %d files and folders, more than one send carries. Send part of it, or archive it first (for example with tar or zip) and send the archive. Nothing was sent.", tooMany.Path, tooMany.Limit)
		return usageError{err: err, publicMessage: message, refusal: true}
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) && slices.Contains(sources, pathErr.Path) {
		message := pathErr.Path + " does not exist."
		if !errors.Is(err, os.ErrNotExist) {
			message = fmt.Sprintf("%s could not be opened: %s.", pathErr.Path, strings.TrimSuffix(pathErr.Err.Error(), "."))
		}
		// PowerShell hands `send a,b` to a program as one name.
		if strings.Contains(pathErr.Path, ",") {
			message += " Put spaces, not commas, between several files."
		}
		return usageError{err: err, publicMessage: message + " Check the path, then retry `pb send`.", refusal: true}
	}
	return err
}

// sendSourcePath makes a path absolute. An extended-length Windows path (\\?\...) is the only way to name a file with
// a trailing space or dot, and filepath.Abs (GetFullPathName) strips those, so the send would look for another file.
func sendSourcePath(path string) (string, error) {
	if strings.HasPrefix(path, `\\?\`) && filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	return filepath.Abs(path)
}

// unlimitedFlagMode is what a send declares to the server: "unlimited" for --unlimited, else "" (the account's preference).
func unlimitedFlagMode(command *cobra.Command) string {
	if unlimited, _ := command.Flags().GetBool("unlimited"); unlimited {
		return "unlimited"
	}
	return ""
}

// destinationRefusal is why this machine takes no send, or nil.
func destinationRefusal(destination api.UserMachine, sessionID string) error {
	if destination.State == "revoked" || destination.State == "disconnected" || destination.State == "deleted" {
		return errors.New("destination machine is revoked")
	}
	if sessionID == "" && !destination.Capabilities.FileReceive.Configured {
		return &api.APIError{Status: http.StatusConflict, Code: "machine_capability_unavailable", Message: "This machine is not configured to receive files."}
	}
	if sessionID == "" && destination.PolicyOff("files") {
		return &api.APIError{Status: http.StatusConflict, Code: "machine_capability_unavailable", Message: "The access policy does not let you send files to this machine; see pb policy explain."}
	}
	return nil
}

// inItsWorkspace binds client to the workspace of a saved destination, which belongs to the account and not to the
// selected workspace: its team's, or personal. A teammate's own machine does not say which team shares it, so it is looked up.
func inItsWorkspace(ctx context.Context, client *api.Client, account string, machine api.UserMachine) (api.UserMachine, error) {
	switch {
	case machine.OwnerTeamID != "":
		return machine, client.SetWorkspace(machine.OwnerTeamID)
	case account == "" || machine.OwnerAccount == "" || machine.OwnerAccount == account:
		return machine, client.SetWorkspace("personal")
	}
	return resolveMachineOrPhone(ctx, client, machine.ID)
}

// slowSendNotice is how long a send runs before the plan's reduced speed is looked up.
const slowSendNotice = 3 * time.Second

// The transfer's result is independent of releasing its short-lived credentials.
func releaseTransferAccess(ctx context.Context, client *api.Client, ids []string) {
	ctx = localapi.AfterCommand(ctx)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = client.ReleaseFileTransferSessions(ctx, ids)
}

// sessionWriterMachines is where pb send inside a terminal session may send: the machines typing into it now, which
// this host's runtime knows (no server round trip, so no edge is needed), each read through the machine API, which
// leaves out machines the caller may not use. Outside a Paperboat terminal on its host, none are attached.
func sessionWriterMachines(ctx context.Context, client *api.Client, sessionID string) ([]api.UserMachine, error) {
	local, err := localFileTransferSenderFromEnvironment()
	if err != nil || local == nil {
		return nil, err
	}
	machineIDs, err := local.Destinations(ctx, sessionID)
	if errors.Is(err, filetransfer.ErrSessionNotOnThisHost) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	machines := make([]api.UserMachine, 0, len(machineIDs))
	for _, machineID := range machineIDs {
		machine, lookupErr := client.GetUserMachine(ctx, machineID)
		var refusal *api.APIError
		if errors.As(lookupErr, &refusal) && (refusal.Status == http.StatusNotFound || refusal.Status == http.StatusForbidden || refusal.Status == http.StatusGone) {
			continue
		}
		if lookupErr != nil {
			return nil, lookupErr
		}
		if sendable(machine) {
			machines = append(machines, machine)
		}
	}
	return machines, nil
}

// sendable is whether the caller may send files to machine: the files permission there and a live seat. The send's
// descriptor decides; this keeps the prompt to machines it would allow.
func sendable(machine api.UserMachine) bool {
	return slices.Contains(machine.Permissions, "files") && machine.SeatState == "occupied" &&
		machine.State != "revoked" && machine.State != "disconnected" && machine.State != "deleted"
}
