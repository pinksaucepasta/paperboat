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

// Sending to a phone (pb send <file> --to <phone>). A phone never listens, so the batch goes into this machine's own
// file-transfer spool, held for the phone, and the phone collects it while Paperboat is open on it. pb waits for its
// receipt, bounded by the policy's delivery timeout, like a send to a terminal session's client.

// errPhoneNotFound lets --to fall through from machines to phones without parsing messages.
var errPhoneNotFound = errors.New("no phone by that name")

// resolvePhoneIn finds the one phone a user named, by session id or by label (case-insensitive).
func resolvePhoneIn(phones []api.Phone, requested string) (api.Phone, error) {
	for _, phone := range phones {
		if phone.ID == requested {
			return phone, nil
		}
	}
	var matches []api.Phone
	for _, phone := range phones {
		if strings.EqualFold(strings.TrimSpace(phone.Label), strings.TrimSpace(requested)) {
			matches = append(matches, phone)
		}
	}
	switch len(matches) {
	case 0:
		return api.Phone{}, errPhoneNotFound
	case 1:
		return matches[0], nil
	}
	ids := make([]string, 0, len(matches))
	for _, phone := range matches {
		ids = append(ids, phone.ID)
	}
	return api.Phone{}, localArgumentError(fmt.Sprintf("%q names more than one phone (%s); name one by its id.", requested, strings.Join(ids, ", ")))
}

// phoneOffline is what a sender sees when the phone cannot collect now.
func phoneOffline(label string) error {
	return fmt.Errorf("%s is offline; open Paperboat on it, then send again", label)
}

func runSendToPhone(ctx context.Context, command *cobra.Command, client *api.Client, peer *localapi.Client, sourceMachineID string, phone api.Phone, paths []string, jsonOutput bool) error {
	if !phone.Online {
		return phoneOffline(phone.Label)
	}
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
			return localArgumentError("A phone receives files, not folders. Send the files inside the folder, or a .zip of it.")
		}
	}
	batchID, err := filetransfer.NewBatchID()
	if err != nil {
		return err
	}
	declared := api.TransferDeclaration{Mode: sendTransferMode(ctx, command, client), Bytes: batchTotal(prepared.Sources)}
	describe := func(ctx context.Context) (api.PhoneDeliveryGrant, error) {
		grant, err := client.PhoneSendDescriptor(ctx, phone.ID, sourceMachineID, batchID, len(prepared.Sources), declared)
		var refused *api.APIError
		if errors.As(err, &refused) && refused.Code == "phone_offline" {
			return grant, phoneOffline(phone.Label)
		}
		return grant, err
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
	grantFor := func(ctx context.Context, current api.PhoneDeliveryGrant) (filetransfer.NativeGrant, error) {
		d := current.Descriptor
		if current.DeliveryID != grant.DeliveryID || d.Endpoint != descriptor.Endpoint || d.SourceMachineID != sourceMachineID || d.DestinationMachineID != phone.ID || d.Policy != descriptor.Policy || d.Auth.Method != "bearer" || d.Auth.Token == "" {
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
	native.DestinationName = phone.Label
	output := newSendTransferOutput(command.ErrOrStderr(), jsonOutput, declared.Bytes)
	native.Committed = output.committed
	native.Waiting = output.waiting
	if !jsonOutput {
		fmt.Fprintf(command.ErrOrStderr(), "Sending to %s (phone). It collects the files while Paperboat is open on it.\n", phone.Label)
	}
	stop := output.start(ctx, nil)
	// The session id is the delivery: the machine holds the batch for the phone under it.
	batch, err := native.SendBatch(ctx, batchID, grant.DeliveryID, prepared.Sources)
	stop(err == nil)
	if errors.Is(err, context.DeadlineExceeded) {
		return phoneOffline(phone.Label)
	}
	if err != nil {
		return transferCut(err)
	}
	if jsonOutput {
		return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": batch})
	}
	for _, item := range batch.Transfers {
		fmt.Fprintf(command.OutOrStdout(), "%s: delivered to %s\n", item.Basename, phone.Label)
	}
	return nil
}
