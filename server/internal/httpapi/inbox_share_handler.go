package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/inboxdispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"golang.org/x/sync/errgroup"
)

// sizesAtOnce bounds the size questions one share has open to the machine.
const sizesAtOnce = 8

// userMachineInboxShare shares 1 to 100 files and folders of a machine's Inbox as one temporary tunnel: the machine
// serves them itself at the tunnel's address (target scheme "file", address their ids joined by commas), so the server
// never carries their bytes. It needs both the Inbox authority (404 otherwise, as the listing) and the tunnel authority
// of POST /v1/tunnels, and answers like it. All together must be at most maxBytes: the machine answers sizes, not names.
func userMachineInboxShare(machines inboxAuthority, inbox InboxAPI, leases TunnelLeaseAPI, maxBytes int64) http.HandlerFunc {
	type request struct {
		FileIDs    []string   `json:"file_ids"`
		AccessMode string     `json:"access_mode"`
		ExpiresAt  *time.Time `json:"expires_at"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		raw, ok := readTunnelRequestBody(w, r)
		if !ok {
			return
		}
		key, err := tunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		var body request
		if !decodeTunnelJSON(raw, &body) {
			writeTunnelError(w, r, fmt.Errorf("%w: invalid share document", tunnellease.ErrInvalidInput))
			return
		}
		if body.ExpiresAt == nil {
			writeTunnelError(w, r, fmt.Errorf("%w: expires_at is required", tunnellease.ErrInvalidInput))
			return
		}
		address := strings.Join(body.FileIDs, ",")
		ids := connectorprotocol.SharedFileIDs(address)
		if ids == nil {
			writeTunnelError(w, r, fmt.Errorf("%w: file_ids must be 1 to %d different Inbox file ids", tunnellease.ErrInvalidInput, connectorprotocol.MaxSharedFiles))
			return
		}
		requestContext, ok := tunnelRequestFromHTTP(w, r)
		if !ok || !authorizeInbox(w, r, machines, requestContext.Actor.AccountID, false) {
			return
		}
		size, err := sharedSize(r, inbox, requestContext.Actor.AccountID, ids)
		if err != nil && !errors.Is(err, inboxdispatch.ErrFileTooLarge) {
			writeInboxDispatchError(w, r, err)
			return
		}
		if err != nil || size < 0 || size > maxBytes {
			writeError(w, r, http.StatusRequestEntityTooLarge, "file_too_large", fmt.Sprintf("Up to %d MB can be shared as one link. Send more with pb send.", maxBytes>>20))
			return
		}
		// inbox:share (the app's narrow scope, admitted on this route only) stands for tunnels:write in this one
		// create, whose target is the authorized Inbox files and nothing else.
		if scopes := requestContext.Actor.Scopes; slices.Contains(scopes, "inbox:share") && !slices.Contains(scopes, "tunnels:write") {
			requestContext.Actor.Scopes = append(scopes, "tunnels:write")
		}
		// The owner session is derived from the Idempotency-Key, so a retry with the same key replays the
		// same create instead of conflicting with it.
		session := sha256.Sum256([]byte(key))
		result, err := leases.Create(r.Context(), requestContext, tunnellease.CreateRequest{
			OwnerMachineID: r.PathValue("machine_id"), OwnerSessionID: "console_" + hex.EncodeToString(session[:16]), OwnerSessionKind: "foreground",
			Target: tunnellease.Target{Scheme: "file", Address: address}, AccessMode: body.AccessMode, ExpiresAt: body.ExpiresAt,
			Domains: []string{}, IdempotencyKey: key,
		})
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		writeLeaseCreateResult(w, result)
	}
}

// sharedSize is how large the files and folders are together. One that is not in the Inbox fails them all.
func sharedSize(r *http.Request, inbox InboxAPI, principalID string, ids []string) (int64, error) {
	group, ctx := errgroup.WithContext(r.Context())
	group.SetLimit(sizesAtOnce)
	var total atomic.Int64
	for _, id := range ids {
		request := inboxRequest(r, principalID)
		request.FileID = id
		group.Go(func() error {
			size, err := inbox.Size(ctx, request)
			total.Add(size)
			return err
		})
	}
	err := group.Wait()
	return total.Load(), err
}
