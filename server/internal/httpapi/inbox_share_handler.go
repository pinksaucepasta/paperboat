package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/inboxdispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
)

// userMachineInboxShare shares one Inbox file or folder as a temporary tunnel: the machine serves it itself at the
// tunnel's address (target scheme "file", address the Inbox file id), so the server never carries its
// bytes. It needs both the Inbox authority (404 otherwise, as the listing) and the tunnel authority
// of POST /v1/tunnels, and answers like it. It must be at most maxBytes, a folder all together: the machine answers the size, not a name.
func userMachineInboxShare(machines inboxAuthority, inbox InboxAPI, leases TunnelLeaseAPI, maxBytes int64) http.HandlerFunc {
	type request struct {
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
		requestContext, ok := tunnelRequestFromHTTP(w, r)
		if !ok || !authorizeInbox(w, r, machines, requestContext.Actor.AccountID, true) {
			return
		}
		size, err := inbox.Size(r.Context(), inboxRequest(r, requestContext.Actor.AccountID))
		if err != nil && !errors.Is(err, inboxdispatch.ErrFileTooLarge) {
			writeInboxDispatchError(w, r, err)
			return
		}
		if err != nil || size > maxBytes {
			writeError(w, r, http.StatusRequestEntityTooLarge, "file_too_large", fmt.Sprintf("A file or folder up to %d MB can be shared as a link. Send a larger one with pb send.", maxBytes>>20))
			return
		}
		// inbox:share (the app's narrow scope, admitted on this route only) stands for tunnels:write in this one
		// create, whose target is the authorized Inbox file and nothing else.
		if scopes := requestContext.Actor.Scopes; slices.Contains(scopes, "inbox:share") && !slices.Contains(scopes, "tunnels:write") {
			requestContext.Actor.Scopes = append(scopes, "tunnels:write")
		}
		// The owner session is derived from the Idempotency-Key, so a retry with the same key replays the
		// same create instead of conflicting with it.
		session := sha256.Sum256([]byte(key))
		result, err := leases.Create(r.Context(), requestContext, tunnellease.CreateRequest{
			OwnerMachineID: r.PathValue("machine_id"), OwnerSessionID: "console_" + hex.EncodeToString(session[:16]), OwnerSessionKind: "foreground",
			Target: tunnellease.Target{Scheme: "file", Address: r.PathValue("file_id")}, AccessMode: body.AccessMode, ExpiresAt: body.ExpiresAt,
			Domains: []string{}, IdempotencyKey: key,
		})
		if err != nil {
			writeTunnelError(w, r, err)
			return
		}
		writeLeaseCreateResult(w, result)
	}
}
