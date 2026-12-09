package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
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
	"github.com/pinksaucepasta/paperboat/cli/internal/storedfiles"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

type sendModeAnswer struct {
	stored bool
	err    error
}

// askSendMode starts the send-mode call, so it overlaps hashing the sources instead of adding a round trip.
func askSendMode(ctx context.Context, client *api.Client, source, destination string) <-chan sendModeAnswer {
	answer := make(chan sendModeAnswer, 1)
	go func() {
		stored, err := client.TeamInboxSendMode(ctx, source, destination)
		answer <- sendModeAnswer{stored, err}
	}()
	return answer
}

// prepareSend uses the send mode asked for first. A stored send seals the file list with a fresh key K once, before
// the request exists, so the server only ever holds ciphertext, the file count and the total size; retries after a
// lost answer resend the same bytes. The returned key is nil for a live send. send_mode_changed means the mode
// changed between the two calls: ask again and retry once.
func prepareSend(ctx context.Context, client *api.Client, in api.SendPrepareRequest, files []api.TeamInboxFile, mode <-chan sendModeAnswer) (api.SendPrepareResponse, []byte, error) {
	for attempt := 0; ; attempt++ {
		var answer sendModeAnswer
		select {
		case answer = <-mode:
		case <-ctx.Done():
			return api.SendPrepareResponse{}, nil, ctx.Err()
		}
		if answer.err != nil {
			return api.SendPrepareResponse{}, nil, answer.err
		}
		request, key, manifestDigest := in, []byte(nil), ""
		var err error
		if answer.stored {
			if key, manifestDigest, err = sealSendManifest(&request, files); err != nil {
				return api.SendPrepareResponse{}, nil, err
			}
		} else {
			request.Files = files
		}
		response, err := retryWhileMachineOffline(ctx, func() (api.SendPrepareResponse, error) { return client.PrepareSend(ctx, request) })
		var refusal *api.APIError
		if attempt == 0 && errors.As(err, &refusal) && refusal.Code == "send_mode_changed" {
			clear(key)
			mode, in.OperationID = askSendMode(ctx, client, in.SourceMachineID, in.DestinationMachineID), newIdempotencyKey()
			continue
		}
		if err == nil && response.Request.Stored != answer.stored {
			err = errors.New("the recipient's team changed how it receives files during this send; retry the transfer")
		}
		if err == nil && answer.stored && response.Request.ManifestDigest != manifestDigest {
			err = errors.New("the server's stored request does not match the sealed file list; retry the transfer")
		}
		if err != nil {
			clear(key)
			return api.SendPrepareResponse{}, nil, err
		}
		return response, key, nil
	}
}

func sealSendManifest(request *api.SendPrepareRequest, files []api.TeamInboxFile) ([]byte, string, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, "", err
	}
	manifest := make([]wire.File, len(files))
	request.TotalBytes = 0
	for i, file := range files {
		manifest[i] = wire.File(file)
		request.TotalBytes += file.Size
	}
	sealed, manifestDigest, err := storedmanifest.SealManifest(request.RequestID, manifest, key)
	if err != nil {
		clear(key)
		return nil, "", fmt.Errorf("seal the stored file list: %w", err)
	}
	request.SealedManifest, request.FileCount = sealed, len(files)
	return key, manifestDigest, nil
}

// sendStoredFiles uploads client-side ciphertext before returning. The recipient
// can accept and receive it later without retaining a connection to this sender.
// key is the K that sealed the request's file list in prepareSend; it also seals the parts.
func sendStoredFiles(ctx context.Context, command *cobra.Command, client *api.Client, request api.TeamInboxRequest, sources []filetransfer.Source, key []byte, destination string, jsonOutput bool) (resultErr error) {
	if len(key) != 32 {
		return errors.New("the recipient's team started storing files during this send; retry the transfer")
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
		return errors.New("the recipient has no machine keys for stored files; ask them to pair a machine, then retry")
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
	uploadErr := func() error {
		for first := 0; first < len(prepared.Parts); first += teambucket.MaxSegmentsPerBatch {
			count := min(teambucket.MaxSegmentsPerBatch, len(prepared.Parts)-first)
			uploads, err := client.StoredFileUploads(ctx, request.RequestID, first, count)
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
		}
		return nil
	}()
	stopOutput(uploadErr == nil)
	if uploadErr != nil {
		return uploadErr
	}
	if err := client.StoredFileUploaded(ctx, request.RequestID); err != nil {
		return friendlyCommandError(err)
	}
	if jsonOutput {
		return json.NewEncoder(command.OutOrStdout()).Encode(map[string]any{"schema_version": "1.0", "ok": true, "data": map[string]any{"request_id": request.RequestID, "team_id": request.TeamID, "destination_machine_id": request.DestinationMachineID, "status": "pending", "stored": true, "uploaded": true, "expires_at": request.ExpiresAt}})
	}
	_, err = fmt.Fprintf(command.OutOrStdout(), "Files are waiting for %s to accept (%s). You can disconnect now.\n", destination, request.RequestID)
	return err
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
