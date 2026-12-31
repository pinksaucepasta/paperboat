package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

// Files a machine keeps for a device that cannot take them now. For a phone the machine keeps the files themselves
// (send_app.go). For an offline computer it keeps the sealed file of a stored send (send_stored.go), which it hands over
// when the computer is back; nobody but that computer can open it.

// openHeldUpload prepares the upload of one batch into the spool of machineID under the first descriptor. describe
// renews it; a renewal that names anything else is refused. The caller closes the client and calls done.
func openHeldUpload(ctx context.Context, client *api.Client, peer *localapi.Client, machineID, batchID string, declared api.TransferDeclaration, first api.AppDeliveryGrant, describe func(context.Context) (api.AppDeliveryGrant, error)) (native *filetransfer.NativeClient, done func(), err error) {
	descriptor := first.Descriptor
	accessSessions := []string{descriptor.Auth.AccessSessionID}
	done = func() { releaseTransferAccess(ctx, client, accessSessions) }
	grantFor := func(ctx context.Context, current api.AppDeliveryGrant) (filetransfer.NativeGrant, error) {
		d := current.Descriptor
		if current.DeliveryID != first.DeliveryID || current.MachineID != first.MachineID || d.Endpoint != descriptor.Endpoint || d.SourceMachineID != descriptor.SourceMachineID || d.DestinationMachineID != descriptor.DestinationMachineID || d.Policy != descriptor.Policy || d.Auth.Method != "bearer" || d.Auth.Token == "" {
			return filetransfer.NativeGrant{}, errors.New("renewed transfer authorization changed the approved resource or policy")
		}
		lease, err := peer.PrepareFileTransfer(ctx, fileTransferLeaseRequest(machineID, current.EnvironmentID, uint64(max(current.MachineGeneration, 0)), batchID, d.Auth.Token, d.Auth.AccessSessionID, d.Auth.ExpiresAt, d.Policy, declared))
		if err != nil {
			return filetransfer.NativeGrant{}, err
		}
		return filetransfer.NativeGrant{Endpoint: d.Endpoint, Auth: filetransfer.Auth{Token: d.Auth.Token, ExpiresAt: d.Auth.ExpiresAt}, Binding: filetransfer.Binding{SourceMachineID: d.SourceMachineID, DestinationMachineID: d.DestinationMachineID, InitiatingUserID: d.InitiatingUserID}, Policy: descriptorFileTransferPolicy(&resolver.FileTransferTarget{Policy: d.Policy}), Lease: lease}, nil
	}
	initial, err := grantFor(ctx, first)
	if err != nil {
		done()
		return nil, nil, err
	}
	native, err = filetransfer.NewRenewableNativeClient(initial, func(ctx context.Context) (filetransfer.NativeGrant, error) {
		fresh, err := describe(ctx)
		if err != nil {
			return filetransfer.NativeGrant{}, err
		}
		accessSessions = append(accessSessions, fresh.Descriptor.Auth.AccessSessionID)
		return grantFor(ctx, fresh)
	})
	if err != nil {
		err = errors.Join(err, initial.Lease.Close())
		done()
		return nil, nil, err
	}
	native.DeliveryTimeout = 10 * time.Minute
	if seconds := descriptor.Policy.DeliveryTimeoutSeconds; seconds > 0 {
		native.DeliveryTimeout = time.Duration(seconds) * time.Second
	}
	native.Held = true
	return native, done, nil
}

// heldUploads lets one upload into a machine that keeps files run at a time: all of a send's go to the same machine, which
// refuses a third at once.
var heldUploads sync.Mutex

func sendHeldBatch(ctx context.Context, native *filetransfer.NativeClient, batchID, sessionID string, sources []filetransfer.Source) (filetransfer.Batch, error) {
	heldUploads.Lock()
	defer heldUploads.Unlock()
	return native.SendBatch(ctx, batchID, sessionID, sources)
}

// moveSealed puts the sealed file of a held send on the next machine: the one that keeps it or, with holder (this
// machine), the computer it is for. A repeated call resumes, and one after the last byte changes nothing. With waiting
// somebody watches the send: it waits for a company sign-in that ran out.
func moveSealed(ctx context.Context, client *api.Client, peer *localapi.Client, requestID, holder, name string, sealed filetransfer.Source, committed func(string, int64), waiting func(string)) error {
	describe := func(ctx context.Context) (api.AppDeliveryGrant, error) {
		ask := func() (api.AppDeliveryGrant, error) { return client.HeldFilesDescriptor(ctx, requestID, holder) }
		if waiting == nil {
			return ask()
		}
		return afterCompanySignIn(ctx, waiting, ask)
	}
	for attempt := 0; ; attempt++ {
		grant, err := describe(ctx)
		if err != nil {
			return err
		}
		if grant.DeliveryID != requestID || grant.MachineID == "" {
			return errors.New("the server's descriptor does not match this send; retry the transfer")
		}
		// The id is the same for every process that carries this send on, until the other machine gave the batch up.
		batchID := "held:" + requestID
		if attempt > 0 {
			batchID += ":" + strconv.Itoa(attempt)
		}
		err = moveSealedBatch(ctx, client, peer, grant, batchID, name, sealed, describe, committed, waiting)
		if !errors.Is(err, filetransfer.ErrHeldBatchEnded) {
			return err
		}
	}
}

func moveSealedBatch(ctx context.Context, client *api.Client, peer *localapi.Client, grant api.AppDeliveryGrant, batchID, name string, sealed filetransfer.Source, describe func(context.Context) (api.AppDeliveryGrant, error), committed func(string, int64), waiting func(string)) error {
	native, done, err := openHeldUpload(ctx, client, peer, grant.MachineID, batchID, api.TransferDeclaration{Mode: "automatic", Bytes: sealed.Size}, grant, describe)
	if err != nil {
		return err
	}
	defer done()
	defer native.Close()
	native.DestinationName, native.Committed, native.Waiting = name, committed, waiting
	_, err = sendHeldBatch(ctx, native, batchID, grant.DeliveryID, []filetransfer.Source{sealed})
	return err
}

// pushHeldFilesCommand is run by this machine's own service when a computer it keeps files for is back.
func pushHeldFilesCommand() *cobra.Command {
	command := &cobra.Command{Use: "__push-held-files <request-id> <file>", Hidden: true, Args: commandArgs(cobra.ExactArgs(2)), RunE: func(command *cobra.Command, args []string) error {
		ctx := actionContext(command, args)
		dependencies, err := buildDeps(ctx)
		if err != nil {
			return err
		}
		holder, err := configuredMachineID()
		if err != nil {
			return err
		}
		if err := requireLocalDaemonService(ctx.Context, dependencies.cfg); err != nil {
			return fmt.Errorf("prepare local peer transport: %w", err)
		}
		if dependencies.peerLocal == nil {
			return errors.New("local daemon transport is unavailable for native file transfer")
		}
		client, err := anyWorkspaceClient(ctx.Context, dependencies)
		if err != nil {
			return err
		}
		batch, err := filetransfer.Prepare(args[1:], automaticTransferLimits)
		if err != nil {
			return err
		}
		defer batch.Close()
		sealed := batch.Sources[0]
		sealed.Basename = "sealed" // the spool's name for the file says nothing to the other machine
		return moveSealed(ctx.Context, client, dependencies.peerLocal, args[0], holder, "the receiving machine", sealed, nil, nil)
	}}
	command.Flags().Bool("json", false, "print a JSON result")
	return command
}

// anyWorkspaceClient asks without a selected workspace: the machine that keeps a send's files can be in another one than
// the send.
func anyWorkspaceClient(ctx context.Context, dependencies *deps) (*api.Client, error) {
	credential, err := dependencies.auth.Credential()
	if err != nil {
		return nil, err
	}
	client := api.New(dependencies.cfg.ServerURL, credential, serverHTTPClient(ctx))
	client.SetCredentialSource(dependencies.auth)
	return client, nil
}

// waitingWords says why files a machine keeps have not arrived.
func waitingWords(r api.TeamInboxRequest, thisMachine string) string {
	holder := r.HeldMachineName
	if r.HeldMachineID == thisMachine {
		holder = "this machine"
	}
	destination := r.DestinationMachineName
	switch r.Waiting {
	case "uploading":
		return "not sent completely; cancel it and send again"
	case "approval":
		return "waiting on " + holder + " for " + destination + "'s owner to accept"
	case "holder_offline":
		return "waiting: " + holder + ", which keeps the files, is offline"
	case "holder_signed_out":
		return "waiting: nobody who may send files to " + destination + " is signed in to pb on " + holder + "; run `pb login` there"
	case "destination_offline":
		return "waiting on " + holder + " until " + destination + " is back online"
	case "destination_starting":
		return "waiting on " + holder + " until Paperboat has started on " + destination
	case "app":
		return "sending to " + destination
	case "app_overdue":
		return "waiting for " + destination
	case "app_holder_offline":
		return "waiting for " + holder + " to come online"
	case "delivering":
		return "on its way to " + destination
	}
	if r.Status == "pending" {
		return "waiting for " + destination + "'s owner to accept"
	}
	return "waiting for " + destination
}

// waitingSends are the caller's sends that a machine or storage keeps until the destination takes them.
func waitingSends(ctx context.Context, client *api.Client, account string) ([]api.TeamInboxRequest, error) {
	var out []api.TeamInboxRequest
	requests, _, err := client.TeamInboxRequestsPage(ctx, url.Values{"state": {"transfer"}, "owner": {account}}, 0)
	if err != nil {
		return nil, err
	}
	for _, r := range requests {
		if r.Stored && r.SenderAccount == account && r.ExpiresAt.After(time.Now()) {
			out = append(out, r)
		}
	}
	phones, err := client.PhoneSends(ctx)
	for _, send := range phones {
		out = append(out, phoneSendRow(send))
	}
	return out, err
}

// phoneSendRow shows files that wait for a phone as any other send that waits.
func phoneSendRow(send api.PhoneSend) api.TeamInboxRequest {
	return api.TeamInboxRequest{RequestID: send.ID, Status: "approved", Waiting: send.Waits(), HeldMachineID: send.MachineID, HeldMachineName: send.MachineName,
		DestinationMachineID: send.PhoneID, DestinationMachineName: send.PhoneName, FileCount: send.FileCount, TotalBytes: send.TotalBytes, ExpiresAt: send.ExpiresAt}
}

// waitingPhoneSend is the send id when it waits for one of the account's phones, else nil.
func waitingPhoneSend(ctx context.Context, client *api.Client, id string) (*api.PhoneSend, error) {
	sends, err := client.PhoneSends(ctx)
	if at := slices.IndexFunc(sends, func(send api.PhoneSend) bool { return send.ID == id }); at >= 0 {
		return &sends[at], nil
	}
	return nil, err
}

// isWaitingSend tells a waiting send, named by its request ID, from a transfer on a machine (--on).
func isWaitingSend(command *cobra.Command) bool {
	on, _ := command.Flags().GetString("on")
	return strings.TrimSpace(on) == ""
}

func waitingSendClient(command *cobra.Command, args []string) (*api.Client, error) {
	return backendClient(actionContext(command, args))
}

func listWaitingSends(command *cobra.Command, args []string) error {
	client, err := waitingSendClient(command, args)
	if err != nil {
		return err
	}
	sends, err := waitingSends(command.Context(), client, signedInAccount(command).ID)
	if err != nil {
		return friendlyCommandError(err)
	}
	if jsonOutput, _ := command.Flags().GetBool("json"); jsonOutput {
		if sends == nil {
			sends = []api.TeamInboxRequest{}
		}
		return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": map[string]any{"waiting": sends}})
	}
	if len(sends) == 0 {
		_, err = fmt.Fprintln(command.OutOrStdout(), "No sends are waiting. `pb send list --on <machine>` shows what was sent to a machine.")
		return err
	}
	thisMachine, _ := configuredMachineID()
	writer := tabwriter.NewWriter(command.OutOrStdout(), 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "SEND\tTO\tFILES\tUNTIL\tSTATE")
	for _, r := range sends {
		fmt.Fprintf(writer, "%s\t%s\t%d\t%s\t%s\n", r.RequestID, r.DestinationMachineName, r.FileCount, r.ExpiresAt.Local().Format("Jan 2 15:04"), waitingWords(r, thisMachine))
	}
	return writer.Flush()
}

func showWaitingSend(command *cobra.Command, args []string) error {
	client, err := waitingSendClient(command, args)
	if err != nil {
		return err
	}
	if phone, err := waitingPhoneSend(command.Context(), client, args[0]); err != nil {
		return friendlyCommandError(err)
	} else if phone != nil {
		return printWaitingSend(command, phoneSendRow(*phone))
	}
	r, err := client.TeamInboxRequest(command.Context(), args[0])
	if err != nil {
		return friendlyCommandError(err)
	}
	return printWaitingSend(command, r)
}

func cancelWaitingSend(command *cobra.Command, args []string) error {
	client, err := waitingSendClient(command, args)
	if err != nil {
		return err
	}
	phone, err := waitingPhoneSend(command.Context(), client, args[0])
	if err != nil {
		return friendlyCommandError(err)
	}
	var r api.TeamInboxRequest
	if phone != nil {
		r = phoneSendRow(*phone)
		r.Status = "revoked"
		err = client.CancelPhoneSend(command.Context(), phone.PhoneID, phone.ID)
	} else {
		r, err = client.CancelTeamInboxRequest(command.Context(), args[0])
	}
	if err != nil {
		return friendlyCommandError(err)
	}
	if jsonOutput, _ := command.Flags().GetBool("json"); jsonOutput {
		return printWaitingSend(command, r)
	}
	_, err = fmt.Fprintf(command.OutOrStdout(), "%s: canceled. The kept copy is deleted.\n", r.RequestID)
	return err
}

func printWaitingSend(command *cobra.Command, r api.TeamInboxRequest) error {
	if jsonOutput, _ := command.Flags().GetBool("json"); jsonOutput {
		return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": r})
	}
	state := ""
	switch r.Status {
	case "pending", "approved", "consumed":
		thisMachine, _ := configuredMachineID()
		state = waitingWords(r, thisMachine)
	case "completed":
		state = "delivered to " + r.DestinationMachineName
	case "declined":
		state = "declined; the kept copy is deleted"
	case "expired":
		state = "not collected in time; the kept copy is deleted. Send it again"
	case "revoked":
		state = "ended before it arrived: it was canceled, or its access, a machine or the team's policy (hold_files) no longer allows it. The kept copy is deleted"
	default:
		state = r.Status
	}
	_, err := fmt.Fprintf(command.OutOrStdout(), "%s  %s\n", r.RequestID, state)
	return err
}

// heldSendText says where the files wait and what has to happen for them to arrive.
func heldSendText(r api.TeamInboxRequest, destination api.UserMachine) string {
	holder := r.HeldMachineName
	if r.HeldMachineID == r.SourceMachineID {
		holder = "this machine"
	}
	until := r.ExpiresAt.Local().Format("Jan 2 15:04")
	if r.Status == "pending" {
		return fmt.Sprintf("Waiting on %s for %s's owner to accept (%s). The files arrive once they accept and both %s and %s are online. They are kept until %s.", holder, destination.Alias, r.RequestID, destination.Alias, holder, until)
	}
	return fmt.Sprintf("Waiting on %s for %s (%s). The files arrive when %s; %s must be online then. They are kept until %s.", holder, destination.Alias, r.RequestID, backWords(destination), holder, until)
}

// backWords is when destination, which took no files at the send, takes them.
func backWords(destination api.UserMachine) string {
	if destination.Online {
		return "Paperboat has started there"
	}
	return "it is back online"
}
