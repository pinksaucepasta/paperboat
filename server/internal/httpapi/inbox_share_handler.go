package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
	"github.com/pinksaucepasta/paperboat/server/internal/inboxdispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
	"golang.org/x/sync/errgroup"
)

// sizesAtOnce bounds the size questions one share has open to the machine.
const sizesAtOnce = 8

// userMachineInboxShare shares 1 to 100 files and folders of a machine's Inbox as one temporary tunnel: the machine
// serves them itself at the tunnel's address (target scheme "file", address their ids joined by commas), so the server
// never carries their bytes. It needs both the Inbox authority (404 otherwise, as the listing) and the tunnel authority
// of POST /v1/tunnels, and answers like it. allowed_emails lets these people open a private link after signing in, saved
// with it so that every client, also the app with its narrow scope, sets it in one request. All together must be at most maxBytes: the machine answers sizes, not names.
func userMachineInboxShare(machines inboxAuthority, inbox InboxAPI, leases TunnelLeaseAPI, viewers viewerPolicySetter, maxBytes int64) http.HandlerFunc {
	type request struct {
		FileIDs    []string   `json:"file_ids"`
		AccessMode string     `json:"access_mode"`
		ExpiresAt  *time.Time `json:"expires_at"`
		// AllowedEmails is a viewer policy's: addresses and "*@domain".
		AllowedEmails []string `json:"allowed_emails"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		raw, ok := readTunnelRequestBody(w, r)
		if !ok {
			return
		}
		hash, err := tunnelapi.RequestHash(raw)
		if err != nil {
			writeTunnelError(w, r, fmt.Errorf("%w: %v", tunnellease.ErrInvalidInput, err))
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
		viewer := ""
		if len(body.AllowedEmails) > 0 {
			allowed, err := viewerallow.Canonical(body.AllowedEmails)
			if err != nil || body.AccessMode != "private" || viewers == nil {
				writeTunnelError(w, r, fmt.Errorf("%w: allowed_emails takes 1 to %d email addresses or *@domain entries, with access_mode private", tunnellease.ErrInvalidInput, viewerallow.MaxEntries))
				return
			}
			body.AllowedEmails = allowed
			if viewer, ok = viewerPolicyActor(w, r); !ok { // as on the policy's own route: only a person lets people in
				return
			}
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
		// The machine is the one in the path, which this account may use; pb's sign-in session is no machine the lease
		// could belong to (ensureCreateOwner compares them).
		requestContext.Actor.MachineID = ""
		size, err := sharedSize(r, inbox, requestContext.Actor.AccountID, ids)
		if err != nil && !errors.Is(err, inboxdispatch.ErrFileTooLarge) {
			writeInboxDispatchError(w, r, err)
			return
		}
		if err != nil || size < 0 || size > maxBytes {
			writeError(w, r, http.StatusRequestEntityTooLarge, "file_too_large", connectorprotocol.SharedTooLarge(maxBytes))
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
			Domains: []string{}, IdempotencyKey: key, RequestHash: hash, // the same key with another list is refused
		})
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		if viewer != "" {
			// The link is private, so until this is saved only its owner can open it. A replay finds the list it saved.
			_, err := viewers.SetViewerPolicy(r.Context(), browseraccess.SetViewerPolicyRequest{
				ActorAccountID: viewer, ResourceKind: "tunnel", ResourceID: result.Tunnel.ID,
				Audience: browseraccess.AudienceSpecificEmails, AllowedEmails: body.AllowedEmails,
			})
			if err != nil && !(result.Replayed && errors.Is(err, browseraccess.ErrPolicyConflict)) {
				// A link without its people would hold one of the plan's tunnels, and nobody was told its address.
				stopCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
				defer cancel()
				_, _ = leases.Stop(stopCtx, requestContext, result.Tunnel.ID, tunnellease.MutationRequest{
					ExpectedGeneration: result.Tunnel.Generation, IdempotencyKey: "stop_" + hex.EncodeToString(session[:16]),
				})
				browserViewerPolicyError(w, r, err)
				return
			}
		}
		writeLeaseCreateResult(w, result)
	}
}

// viewerPolicySetter saves who can open a tunnel in a browser (browseraccess.Service).
type viewerPolicySetter interface {
	SetViewerPolicy(context.Context, browseraccess.SetViewerPolicyRequest) (browseraccess.ViewerPolicy, error)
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
