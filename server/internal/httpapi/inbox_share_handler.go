package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/previewv1"
)

// userMachineInboxShare shares one Inbox file as a temporary tunnel: the machine serves the file itself at the
// tunnel's address (target scheme "file", address the Inbox file id), so the server never carries its
// bytes. It needs both the Inbox authority (404 otherwise, as the listing) and the tunnel authority
// of POST /v1/tunnels, and answers like it. The file must be at most maxBytes: the machine answers its size, not its name.
func userMachineInboxShare(machines inboxAuthority, inbox InboxAPI, previews PreviewLeaseAPI, maxBytes int64) http.HandlerFunc {
	type request struct {
		AccessMode string     `json:"access_mode"`
		ExpiresAt  *time.Time `json:"expires_at"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _, err := readPreviewLeaseJSON(r, true)
		if err != nil {
			writePreviewLeaseError(w, r, err)
			return
		}
		key, err := previewtunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writePreviewLeaseError(w, r, err)
			return
		}
		var body request
		if err := decodePreviewLeaseBody(raw, &body); err != nil {
			writePreviewLeaseError(w, r, err)
			return
		}
		if body.ExpiresAt == nil {
			writePreviewLeaseError(w, r, fmt.Errorf("%w: expires_at is required", previewv1.ErrInvalidInput))
			return
		}
		requestContext, ok := previewTunnelRequestContext(w, r)
		if !ok || !authorizeInbox(w, r, machines, requestContext.Actor.AccountID, true) {
			return
		}
		size, err := inbox.Size(r.Context(), inboxRequest(r, requestContext.Actor.AccountID))
		if err != nil {
			writeInboxDispatchError(w, r, err)
			return
		}
		if size > maxBytes {
			writeError(w, r, http.StatusRequestEntityTooLarge, "file_too_large", fmt.Sprintf("Files up to %d MB can be shared as a link. Send larger files with pb send.", maxBytes>>20))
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
		result, err := previews.Create(r.Context(), requestContext, previewv1.CreateRequest{
			OwnerMachineID: r.PathValue("machine_id"), OwnerSessionID: "console_" + hex.EncodeToString(session[:16]), OwnerSessionKind: "foreground",
			Target: previewv1.Target{Scheme: "file", Address: r.PathValue("file_id")}, AccessMode: body.AccessMode, ExpiresAt: body.ExpiresAt,
			Domains: []string{}, IdempotencyKey: key,
		})
		if err != nil {
			writePreviewLeaseError(w, r, err)
			return
		}
		writePreviewCreateResult(w, result)
	}
}
