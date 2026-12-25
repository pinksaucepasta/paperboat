package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

// Sending to a phone (pb send <file> --to <phone>). A phone never listens, so the batch goes into this machine's own
// file-transfer spool, held for the app, and the app collects it while Paperboat is open on it. pb waits for its
// receipt, bounded by the policy's delivery timeout, like a send to a terminal session's client.

func runSendToApp(ctx context.Context, command *cobra.Command, client *api.Client, peer *localapi.Client, sourceMachineID string, app api.UserMachine, prepare func(platform string) (*filetransfer.PreparedBatch, error), jsonOutput, several bool) error {
	// The app keeps received files in its private storage (ext4 on Android): Linux naming rules apply.
	prepared, err := prepare("linux")
	if err != nil {
		return err
	}
	defer prepared.Close()
	if err := receiverNameRefusal(app.Alias, "linux", prepared.Sources); err != nil {
		return err
	}
	if !jsonOutput {
		renameNotice(command.ErrOrStderr(), app.Alias, prepared.Sources)
		if !several { // a send to several machines said it once
			folderNotice(command.ErrOrStderr(), prepared.Sources)
		}
	}
	batchID, err := filetransfer.NewBatchID()
	if err != nil {
		return err
	}
	declared := api.TransferDeclaration{Mode: sendTransferMode(ctx, command, client), Bytes: batchTotal(prepared.Sources)}
	describe := func(ctx context.Context) (api.AppDeliveryGrant, error) {
		return client.AppSendDescriptor(ctx, app.ID, sourceMachineID, batchID, len(prepared.Sources), declared)
	}
	grant, err := describe(ctx)
	if err != nil {
		if limit := serverTransferLimit(err, prepared.Sources); limit != nil {
			return limit
		}
		return friendlyCommandError(err)
	}
	descriptor := grant.Descriptor
	if err := filetransfer.ValidateSources(prepared.Sources, declaredTransferLimits(fileTransferLimits(&resolver.FileTransferTarget{Policy: descriptor.Policy}), declared)); err != nil {
		return err
	}
	if grant.Descriptor.SourceMachineID != sourceMachineID || grant.Descriptor.DestinationMachineID != app.ID {
		return errors.New("the server's descriptor does not match this send; retry the transfer")
	}
	native, done, err := openHeldUpload(ctx, client, peer, sourceMachineID, batchID, declared, grant, describe)
	if err != nil {
		return err
	}
	defer done()
	defer native.Close()
	native.DestinationName = app.Alias
	output := newSendTransferOutput(command.ErrOrStderr(), jsonOutput, declared.Bytes)
	native.Committed = output.committed
	native.Waiting = output.waiting
	if !jsonOutput {
		fmt.Fprintf(command.ErrOrStderr(), "Sending to %s (phone)\n", app.Alias)
	}
	stop := output.start(ctx, nil)
	// The session id is the delivery: the machine holds the batch for the app under it.
	batch, err := sendHeldBatch(ctx, native, batchID, grant.DeliveryID, prepared.Sources)
	if err == nil {
		// This machine has every file now: they wait here for the app, open or not.
		err = client.HoldAppDelivery(ctx, app.ID, grant.DeliveryID)
	}
	held := false
	if err == nil && app.Online {
		held, err = awaitAppReceipts(ctx, native, native.DeliveryTimeout, batch.Transfers)
	} else if err == nil {
		held = true
	}
	stop(err == nil)
	if err != nil {
		return transferCut(folderChanged(err))
	}
	if held {
		return printSend(command, jsonOutput, sendWaiting, batch, fmt.Sprintf("Waiting on this machine for %s. Open Paperboat on it to receive the files; this machine must be online then.\n", app.Alias))
	}
	var delivered strings.Builder
	for i, item := range batch.Transfers {
		note := ""
		if i < len(prepared.Sources) {
			note = folderSuffix(prepared.Sources[i])
		}
		fmt.Fprintf(&delivered, "%s: delivered to %s%s\n", item.Basename, app.Alias, note)
	}
	return printSend(command, jsonOutput, sendSent, batch, delivered.String())
}

// receiptWaiter is the part of filetransfer.Client that follows files after their upload.
type receiptWaiter interface {
	WaitReceipt(ctx context.Context, id string) (filetransfer.Manifest, error)
	Cancel(ctx context.Context, id string) error
}

// awaitAppReceipts follows an open app's collection for at most wait and fills in each file's receipt. An app closed meanwhile leaves the
// rest held (true). The user's own interruption takes the files back.
func awaitAppReceipts(ctx context.Context, client receiptWaiter, wait time.Duration, transfers []filetransfer.Manifest) (held bool, err error) {
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for i := range transfers {
		delivered, waitErr := client.WaitReceipt(waitCtx, transfers[i].TransferID)
		if waitErr == nil {
			transfers[i] = delivered
			continue
		}
		if ctx.Err() == nil && waitCtx.Err() != nil {
			return true, nil
		}
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		for _, left := range transfers[i:] {
			waitErr = errors.Join(waitErr, client.Cancel(cleanup, left.TransferID))
		}
		return false, waitErr
	}
	return false, nil
}
