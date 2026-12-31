package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/externalhttp"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedmanifest"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordingcontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/sendlist"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedfiles"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

type sendModeAnswer struct {
	api.TeamInboxSendMode
	err error
}

// askSendMode starts the send-mode call, so it overlaps hashing the sources instead of adding a round trip.
func askSendMode(ctx context.Context, client *api.Client, source, destination, holder string) <-chan sendModeAnswer {
	answer := make(chan sendModeAnswer, 1)
	go func() {
		mode, err := client.TeamInboxSendMode(ctx, source, destination, holder)
		answer <- sendModeAnswer{mode, err}
	}()
	return answer
}

// ownSendMode is the answer for the caller's own machine, which its owner account already gives. Were it wrong (the
// machine changed hands since the daemon looked), the server refuses the call with send_mode_changed and is asked.
func ownSendMode() <-chan sendModeAnswer {
	answer := make(chan sendModeAnswer, 1)
	answer <- sendModeAnswer{TeamInboxSendMode: api.TeamInboxSendMode{Own: true}}
	return answer
}

// sentList is the sealed file list a teammate was asked about and its key K, which also seals the parts of a stored
// send; empty for an own machine.
type sentList struct{ sealed, key []byte }

// approved shows the receiving machine which list its owner approved.
func (l sentList) approved() (filetransfer.ApprovedList, error) {
	if l.sealed == nil {
		return filetransfer.ApprovedList{}, nil
	}
	key, err := storedmanifest.ManifestKey(l.key)
	return filetransfer.ApprovedList{SealedManifest: l.sealed, ManifestKey: key}, err
}

// prepareSend uses the send mode asked for first. A send to a teammate seals the file list once, before the request
// exists, so the server only ever holds ciphertext, the file count and the total size; retries after a lost answer
// resend the same bytes. send_mode_changed means the machine changed hands between the two calls: ask again and retry
// once.
func prepareSend(ctx context.Context, client *api.Client, in api.SendPrepareRequest, files []api.TeamInboxFile, mode <-chan sendModeAnswer) (api.SendPrepareResponse, sentList, error) {
	for attempt := 0; ; attempt++ {
		var answer sendModeAnswer
		select {
		case answer = <-mode:
		case <-ctx.Done():
			return api.SendPrepareResponse{}, sentList{}, ctx.Err()
		}
		if answer.err != nil {
			return api.SendPrepareResponse{}, sentList{}, answer.err
		}
		request, list, digest := in, sentList{}, ""
		if answer.Own {
			sendlist.Count(&request, files)
		} else {
			identityStore, err := runtimeIdentityStore()
			if err != nil {
				return api.SendPrepareResponse{}, sentList{}, fmt.Errorf("open source machine identity: %w", err)
			}
			signer := identityStore.Current()
			if list.key, digest, err = sendlist.Seal(ctx, &request, files, answer.HostKeys, sendlist.Signer{Public: signer.Public(), Sign: signer.Sign}); err != nil {
				return api.SendPrepareResponse{}, sentList{}, err
			}
			list.sealed = request.SealedManifest
		}
		response, err := retryWhileMachineOffline(ctx, func() (api.SendPrepareResponse, error) { return client.PrepareSend(ctx, request) })
		var refusal *api.APIError
		if attempt == 0 && errors.As(err, &refusal) && refusal.Code == "send_mode_changed" {
			clear(list.key)
			mode, in.OperationID = askSendMode(ctx, client, in.SourceMachineID, in.DestinationMachineID, in.HolderMachineID), newIdempotencyKey()
			continue
		}
		if err == nil && response.Request.ManifestDigest != digest {
			err = errors.New("the server's request does not match the sealed file list; retry the transfer")
		}
		if err != nil {
			clear(list.key)
			return api.SendPrepareResponse{}, sentList{}, err
		}
		return response, list, nil
	}
}

// sendStoredFiles uploads client-side ciphertext before returning. The recipient
// can accept and receive it later without retaining a connection to this sender.
// key is the K that sealed the request's file list in prepareSend; it also seals the parts. hold, set when a machine
// keeps the files instead of storage, puts them there.
func sendStoredFiles(ctx context.Context, command *cobra.Command, client *api.Client, request api.TeamInboxRequest, sources []filetransfer.Source, key []byte, destination api.UserMachine, jsonOutput bool, hold func(context.Context, filetransfer.Source, *sendTransferOutput, func(string)) error) (resultErr error) {
	kept := false
	if hold != nil {
		// A send that fails ends on the server too: nothing waits for days, and sending again delivers once.
		defer func() {
			if !kept {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				_, _ = client.CancelTeamInboxRequest(cleanup, request.RequestID)
			}
		}()
	}
	if len(key) != 32 {
		return errors.New("the files started to be kept in storage during this send; retry the transfer")
	}
	identityStore, err := runtimeIdentityStore()
	if err != nil {
		return fmt.Errorf("open source machine identity: %w", err)
	}
	signer := identityStore.Current()
	recipients, err := client.StoredFileRecipients(ctx, request.RequestID)
	if err != nil {
		return friendlyCommandError(err)
	}
	if len(recipients) < 1 || len(recipients) > wire.MaxRecipients {
		return errors.New("the receiving account has no machine keys for stored files; pair the receiving machine again, then retry")
	}
	metadata := wire.Metadata{WriterPublic: signer.Public(), SealedKeys: make(map[string][]byte, len(recipients))}
	for _, recipient := range recipients {
		if _, exists := metadata.SealedKeys[recipient.MachineID]; exists {
			return errors.New("the recipient's machine keys changed; retry the transfer")
		}
		claims := environmente2ee.StoredFileClaims{RequestID: request.RequestID, ManifestDigest: request.ManifestDigest, MachineID: recipient.MachineID, HostPublic: recipient.HostPublic, WriterPublic: metadata.WriterPublic}
		sealed, err := environmente2ee.SealStoredFileKey(ctx, claims, key, signer.Sign)
		if err != nil {
			return fmt.Errorf("seal file key for recipient machine: %w", err)
		}
		metadata.SealedKeys[recipient.MachineID] = sealed
	}
	prepared, err := storedfiles.Prepare(ctx, request.RequestID, request.ManifestDigest, sources, key, os.TempDir())
	if err != nil {
		return fmt.Errorf("prepare encrypted stored files: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, prepared.Close()) }()
	metadata.Parts = prepared.Parts
	if err := client.PutStoredFile(ctx, request.RequestID, metadata); err != nil {
		return friendlyCommandError(err)
	}
	// The names are a console convenience: a failed grant leaves "Encrypted file" there, never the transfer.
	if err := grantStoredManifest(ctx, client, request, key, signer.Sign, metadata.WriterPublic); err != nil {
		fmt.Fprintf(command.ErrOrStderr(), "note: the console will show these files as encrypted (%v)\n", friendlyCommandError(err))
	}
	bucket := &http.Client{Transport: externalhttp.Transport(), CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("bucket redirects are refused") }}
	put := recordingcontrol.PutObject(bucket)
	var total, uploaded int64
	for _, part := range prepared.Parts {
		total += part.Bytes
	}
	output := newSendTransferOutput(command.ErrOrStderr(), jsonOutput, total)
	stopOutput := output.start(ctx, nil)
	waiting := output.waiting
	if jsonOutput {
		waiting = func(message string) { fmt.Fprintln(command.ErrOrStderr(), message) }
	}
	restarts := 0
	restart := func(err error) bool {
		if !storageChanged(err) || restarts == maximumStorageRestarts {
			return false
		}
		restarts++
		return true
	}
	upload := func() error {
		uploaded = 0
		if hold != nil {
			return hold(ctx, prepared.Sealed(), output, waiting)
		}
		for first := 0; first < len(prepared.Parts); {
			count := min(teambucket.MaxSegmentsPerBatch, len(prepared.Parts)-first)
			uploads, err := afterCompanySignIn(ctx, waiting, func() (wire.URLs, error) { return client.StoredFileUploads(ctx, request.RequestID, first, count) })
			if restart(err) {
				first, uploaded = 0, 0
				continue
			}
			if err != nil {
				return friendlyCommandError(err)
			}
			if len(uploads.URLs) != count {
				return errors.New("the server returned an incomplete set of stored file upload addresses; retry the transfer")
			}
			for i, authority := range uploads.URLs {
				data, err := prepared.ReadPart(first + i)
				if err != nil {
					return fmt.Errorf("read encrypted stored file: %w", err)
				}
				uploadContext, cancel := context.WithTimeout(ctx, 90*time.Second)
				err = put(uploadContext, authority, data)
				cancel()
				if err != nil {
					// http.Client wraps network and redirect errors with the full presigned URL.
					var addressError *url.Error
					if errors.As(err, &addressError) {
						err = errors.New("the bucket did not answer; check the connection and retry")
					}
					return fmt.Errorf("upload stored file part %d: %w", first+i+1, err)
				}
				uploaded += prepared.Parts[first+i].Bytes
				output.committed("stored", uploaded)
			}
			first += count
		}
		return nil
	}
	uploadErr := upload()
	stopOutput(uploadErr == nil)
	if uploadErr != nil {
		if hold != nil {
			return transferCut(friendlyCommandError(uploadErr))
		}
		return uploadErr
	}
	if _, err := afterCompanySignIn(ctx, waiting, func() (struct{}, error) {
		err := client.StoredFileUploaded(ctx, request.RequestID)
		if restart(err) {
			if err = upload(); err == nil {
				err = client.StoredFileUploaded(ctx, request.RequestID)
			}
		}
		return struct{}{}, err
	}); err != nil {
		return friendlyCommandError(err)
	}
	kept = true
	data := map[string]any{"request_id": request.RequestID, "team_id": request.TeamID, "destination_machine_id": request.DestinationMachineID, "status": request.Status, "held_machine_id": request.HeldMachineID, "stored": true, "uploaded": true, "expires_at": request.ExpiresAt}
	if hold != nil {
		return printSend(command, jsonOutput, sendWaiting, data, heldSendText(request, destination)+"\n")
	}
	// To one's own offline machine there is nothing to accept.
	done := fmt.Sprintf("Files are waiting for %s to accept (%s). You can disconnect now.\n", destination.Alias, request.RequestID)
	if request.RecipientAccount != "" && request.RecipientAccount == request.SenderAccount {
		done = fmt.Sprintf("Files are waiting for %s and arrive when %s (%s). You can disconnect now.\n", destination.Alias, backWords(destination), request.RequestID)
	}
	return printSend(command, jsonOutput, sendWaiting, data, done)
}

// maximumStorageRestarts is how often one send starts its upload again after a storage change; then it fails with the
// server's words.
const maximumStorageRestarts = 3

// storageChanged reports that the server keeps files elsewhere since the upload began: it starts again at the first part.
func storageChanged(err error) bool {
	var refused *api.APIError
	return errors.As(err, &refused) && refused.Code == teambucket.CodeRestart
}

// afterCompanySignIn runs call again while the team's company sign-in is due, so an upload it ran out in goes on after the sender
// signed in, here in another terminal or in the console. It says so once and gives up after sendQueueWait. A lost answer
// is asked for again too.
func afterCompanySignIn[T any](ctx context.Context, waiting func(string), call func() (T, error)) (T, error) {
	timings, said := timingsOf(ctx), false
	return retryWhile(withTimings(ctx, func(t *commandTimings) { t.machineBlipInterval = timings.sendQueuePoll }), timings.sendQueueWait, func(err error) bool {
		var lost *api.ResponseLostError
		if errors.As(err, &lost) {
			return true // the calls made here can be repeated
		}
		var refused *api.APIError
		due := errors.As(err, &refused) && refused.Code == api.TeamSSORequiredCode
		if due && !said {
			said = true
			waiting(refused.Error() + " The upload waits: sign in from another terminal and it goes on.")
		}
		return due
	}, call)
}

// grantStoredManifest seals the manifest key Km (never the content key) to the
// vault of each account that may see the request, so an unlocked console shows
// the file names. Accounts without a vault get nothing and see "Encrypted file".
func grantStoredManifest(ctx context.Context, client *api.Client, request api.TeamInboxRequest, key []byte, sign func([]byte) []byte, writer []byte) error {
	viewers, err := client.StoredManifestViewers(ctx, request.RequestID)
	if err != nil || len(viewers) == 0 {
		return err
	}
	if len(viewers) > 2 {
		return errors.New("the server listed more than the sender and the recipient")
	}
	km, err := storedmanifest.ManifestKey(key)
	if err != nil {
		return err
	}
	defer clear(km)
	grants := make([]api.StoredManifestGrant, 0, len(viewers))
	for _, viewer := range viewers {
		claims := environmente2ee.StoredManifestGrantClaims{RequestID: request.RequestID, ManifestDigest: request.ManifestDigest,
			AccountID: viewer.AccountID, SharingPublic: viewer.SharingPublicKey, WriterPublic: writer}
		sealed, err := environmente2ee.SealStoredManifestGrant(ctx, claims, km, sign)
		if err != nil {
			return fmt.Errorf("seal the file names for a viewer: %w", err)
		}
		grants = append(grants, api.StoredManifestGrant{AccountID: viewer.AccountID, SharingPublicKey: viewer.SharingPublicKey, Sealed: sealed})
	}
	return client.PutStoredManifestGrants(ctx, request.RequestID, grants)
}
