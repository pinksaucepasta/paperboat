package main

import (
	"context"
	"encoding/json"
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

// Sending to an app (pb send <file> --to <app>). An app never listens, so the batch goes into this machine's own
// file-transfer spool, held for the app, and the app collects it while Paperboat is open on it. pb waits for its
// receipt, bounded by the policy's delivery timeout, like a send to a terminal session's client.

// errAppNotFound lets --to fall through from machines to apps without parsing messages.
var errAppNotFound = errors.New("no app by that name")

// resolveAppIn finds the one app a user named, by session id or by label (case-insensitive).
func resolveAppIn(apps []api.App, requested string) (api.App, error) {
	for _, app := range apps {
		if app.ID == requested {
			return app, nil
		}
	}
	var matches []api.App
	for _, app := range apps {
		if strings.EqualFold(strings.TrimSpace(app.Label), strings.TrimSpace(requested)) {
			matches = append(matches, app)
		}
	}
	switch len(matches) {
	case 0:
		return api.App{}, errAppNotFound
	case 1:
		return matches[0], nil
	}
	ids := make([]string, 0, len(matches))
	for _, app := range matches {
		ids = append(ids, app.ID)
	}
	return api.App{}, localArgumentError(fmt.Sprintf("%q names more than one app (%s); name one by its id.", requested, strings.Join(ids, ", ")))
}

func runSendToApp(ctx context.Context, command *cobra.Command, client *api.Client, peer *localapi.Client, sourceMachineID string, app api.App, paths []string, jsonOutput bool) error {
	preparedPaths := make([]string, len(paths))
	for i, path := range paths {
		var err error
		if preparedPaths[i], err = sendSourcePath(path); err != nil {
			return err
		}
	}
	// The app keeps received files in its private storage (ext4 on Android): Linux naming rules apply.
	prepared, err := prepareSendSources(ctx, command, client, preparedPaths, "linux")
	if err != nil {
		return missingSendSource(err, preparedPaths)
	}
	defer prepared.Close()
	for _, source := range prepared.Sources {
		if source.Folder != nil {
			return localArgumentError("The Paperboat app receives files, not folders. Send the files inside the folder, or a .zip of it.")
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
	accessSessions := []string{descriptor.Auth.AccessSessionID}
	defer func() { releaseTransferAccess(ctx, client, accessSessions) }()
	grantFor := func(ctx context.Context, current api.AppDeliveryGrant) (filetransfer.NativeGrant, error) {
		d := current.Descriptor
		if current.DeliveryID != grant.DeliveryID || d.Endpoint != descriptor.Endpoint || d.SourceMachineID != sourceMachineID || d.DestinationMachineID != app.ID || d.Policy != descriptor.Policy || d.Auth.Method != "bearer" || d.Auth.Token == "" {
			return filetransfer.NativeGrant{}, errors.New("renewed transfer authorization changed the approved resource or policy")
		}
		lease, err := peer.PrepareFileTransfer(ctx, fileTransferLeaseRequest(sourceMachineID, current.EnvironmentID, uint64(max(current.MachineGeneration, 0)), batchID, d.Auth.Token, d.Auth.AccessSessionID, d.Auth.ExpiresAt, d.Policy, declared))
		if err != nil {
			return filetransfer.NativeGrant{}, err
		}
		return filetransfer.NativeGrant{Endpoint: d.Endpoint, Auth: filetransfer.Auth{Token: d.Auth.Token, ExpiresAt: d.Auth.ExpiresAt}, Binding: filetransfer.Binding{SourceMachineID: d.SourceMachineID, DestinationMachineID: d.DestinationMachineID, InitiatingUserID: d.InitiatingUserID}, Policy: descriptorFileTransferPolicy(&resolver.FileTransferTarget{Policy: d.Policy}), Lease: lease}, nil
	}
	initial, err := grantFor(ctx, grant)
	if err != nil {
		return err
	}
	native, err := filetransfer.NewRenewableNativeClient(initial, func(ctx context.Context) (filetransfer.NativeGrant, error) {
		fresh, err := describe(ctx)
		if err != nil {
			return filetransfer.NativeGrant{}, err
		}
		accessSessions = append(accessSessions, fresh.Descriptor.Auth.AccessSessionID)
		return grantFor(ctx, fresh)
	})
	if err != nil {
		return errors.Join(err, initial.Lease.Close())
	}
	defer native.Close()
	native.DeliveryTimeout = 10 * time.Minute
	if seconds := descriptor.Policy.DeliveryTimeoutSeconds; seconds > 0 {
		native.DeliveryTimeout = time.Duration(seconds) * time.Second
	}
	native.DestinationName = app.Label
	native.Held = true
	output := newSendTransferOutput(command.ErrOrStderr(), jsonOutput, declared.Bytes)
	native.Committed = output.committed
	native.Waiting = output.waiting
	if !jsonOutput {
		fmt.Fprintf(command.ErrOrStderr(), "Sending to %s (Paperboat app)\n", app.Label)
	}
	stop := output.start(ctx, nil)
	// The session id is the delivery: the machine holds the batch for the app under it.
	batch, err := native.SendBatch(ctx, batchID, grant.DeliveryID, prepared.Sources)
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
		return transferCut(err)
	}
	if jsonOutput {
		return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": batch})
	}
	if held {
		fmt.Fprintf(command.OutOrStdout(), "Waiting on this machine for %s. Open Paperboat on it to receive the files; this machine must be online then.\n", app.Label)
		return nil
	}
	for _, item := range batch.Transfers {
		fmt.Fprintf(command.OutOrStdout(), "%s: delivered to %s\n", item.Basename, app.Label)
	}
	return nil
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
