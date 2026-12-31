package httpapi

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/server/internal/recordings"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// recordingShareHandler serves a recording's share to whoever may replay the recording.
func recordingShareHandler(s *recordings.Service, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		noStore(w)
		limitEnvironmentJSON(w, r, 64<<10)
		id, ctx := r.PathValue("recording_id"), r.Context()
		// A link lasts until somebody stops it, so only a person makes or widens one, as an access key.
		if (action == "create" || action == "update") && !isPerson(r) {
			writeError(w, r, http.StatusForbidden, "person_required", "Only a signed-in person can share a recording. Do it in the console, or with pb signed in as yourself.")
			return
		}
		var out any
		var err error
		switch action {
		case "state":
			out, err = s.ShareState(ctx, account, id)
		case "create":
			var in recording.ShareCreate
			if !decodeStrictJSON(w, r, &in) {
				return
			}
			out, err = s.CreateShare(ctx, account, id, in)
		case "update":
			var in recording.ShareUpdate
			if !decodeStrictJSON(w, r, &in) {
				return
			}
			out, err = s.UpdateShare(ctx, account, id, in)
		case "stop":
			err = s.StopShare(ctx, account, id)
			out = map[string]bool{"stopped": err == nil}
		}
		writeRecordingShareResult(w, r, out, err)
	}
}

func writeRecordingShareResult(w http.ResponseWriter, r *http.Request, out any, err error) {
	var refused *recordings.ShareRefusedError
	switch {
	case errors.As(err, &refused) && refused.Reason == recording.ShareRefusedPlan:
		writeError(w, r, http.StatusForbidden, "browser_public_needs_pro", "Sharing with anyone who has the link needs a paid plan. Share with chosen people instead, or upgrade.")
	case errors.As(err, &refused):
		writeError(w, r, http.StatusForbidden, "policy_refuses_change", "The workspace's policy does not allow this kind of sharing (recording_sharing).")
	case errors.Is(err, recordings.ErrShareExists):
		writeError(w, r, http.StatusConflict, "recording_already_shared", "This recording is already shared. Reload to see its link.")
	case errors.Is(err, recordings.ErrShareRunning):
		writeError(w, r, http.StatusConflict, recording.ErrorActive, "This recording is still running. Share it once it has ended.")
	case errors.Is(err, recordings.ErrShareNoKey):
		writeError(w, r, http.StatusConflict, "recording_not_shareable", "This recording was made before sharing existed, so it cannot be shared.")
	case errors.Is(err, recordings.ErrShareEnded):
		writeError(w, r, http.StatusNotFound, recording.ErrorShareEnded, "This recording isn't shared any more.")
	case errors.Is(err, recordings.ErrShareSignIn):
		writeError(w, r, http.StatusUnauthorized, recording.ErrorShareSignIn, "This recording is only for people who sign in. Sign in to see it.")
	case errors.Is(err, recordings.ErrShareNotAllowed):
		writeError(w, r, http.StatusForbidden, recording.ErrorShareNotAllowed, "This recording isn't shared with the account you are signed in with.")
	default:
		writeRecordingResult(w, r, out, err)
	}
}

// recordingShareOpen is POST /v1/recording-shares/{share_id}/open, a share's page: signed in or not. The service checks
// the share and who asks; a browser then gets the ticket for this one recording. An offline machine is an answer, not
// an error: the page names the recording and says so.
func recordingShareOpen(s *recordings.Service, authentication *auth.Service, gateway *browserterminal.Gateway, signer browserMachineSignerReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		if authentication.ValidateBrowserRequest(r) != nil {
			writeError(w, r, http.StatusForbidden, "origin_failed", "This request didn’t come from Paperboat. Open the console and try again.")
			return
		}
		var in recording.ShareOpen
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		user, session, err := authentication.AuthenticateRequest(r.Context(), r)
		if err != nil && !errors.Is(err, auth.ErrUnauthenticated) {
			writeError(w, r, http.StatusServiceUnavailable, "recordings_unavailable", "Shared recordings are unavailable. Try again.", err)
			return
		}
		share := r.PathValue("share_id")
		out, audience, err := s.OpenShare(r.Context(), user.ID, share, in)
		if err != nil || in.BrowserPublicKeySHA256 == "" {
			writeRecordingShareResult(w, r, out, err)
			return
		}
		if gateway == nil || signer == nil {
			writeError(w, r, http.StatusServiceUnavailable, "recordings_unavailable", "Shared recordings are unavailable. Try again.")
			return
		}
		userID, sessionID := user.ID, session.ID
		if audience == recording.SharePublic {
			userID, sessionID = "", "" // the link admits, not the account
		}
		ticket, streamURL, decision, err := gateway.IssueRecordingShare(r.Context(), userID, sessionID, share, out.RecordingID, r.Header.Get("Origin"), in.BrowserPublicKeySHA256)
		var pending browserterminal.TooManyPendingTicketsError
		switch {
		case err == nil:
			root, err := signer.MachineTransportSigner(r.Context(), decision.OwnerAccountID, decision.MachineID, time.Now().UTC())
			if err != nil {
				writeError(w, r, http.StatusServiceUnavailable, "recordings_unavailable", "Machine identity is temporarily unavailable. Try again.", err)
				return
			}
			out.Ticket, out.StreamURL, out.Subprotocols, out.ExpiresAt = ticket.Value, streamURL, []string{browserterminal.Subprotocol, terminalprotocol.BrowserTicketPrefix + ticket.Value}, ticket.ExpiresAt
			out.MachineID, out.OwnerAccountID = decision.MachineID, decision.OwnerAccountID
			out.RootKeyID, out.RootPublicKey, out.RootFingerprint = root.KeyID, base64.RawURLEncoding.EncodeToString(root.PublicKey), hex.EncodeToString(root.Fingerprint[:])
			writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
		case expectedHTTPErrorOnly(err, browserterminal.ErrHostUnavailable):
			writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
		case expectedHTTPErrorOnly(err, teams.ErrSSORequired):
			writeWorkspaceError(w, r, workspace.ErrSSORequired)
		case expectedHTTPErrorOnly(err, browserterminal.ErrBrowserKeyInvalid):
			writeError(w, r, http.StatusBadRequest, "invalid_browser_key", "Create a new browser key and retry.")
		case expectedHTTPErrorOnly(err, browserterminal.ErrForbidden, browserterminal.ErrTicketInvalid, browserterminal.ErrSessionInactive):
			writeRecordingShareResult(w, r, nil, recordings.ErrShareEnded)
		case errors.As(err, &pending):
			writeError(w, r, http.StatusTooManyRequests, recording.ErrorShareBusy, "Many people are opening this recording right now. Wait a moment and try again.")
		default:
			writeError(w, r, http.StatusServiceUnavailable, "recordings_unavailable", "Shared recordings are unavailable. Try again.", err)
		}
	}
}
