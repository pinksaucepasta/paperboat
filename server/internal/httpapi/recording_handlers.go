package httpapi

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/server/internal/peeridentity"
	"github.com/pinksaucepasta/paperboat/server/internal/recordings"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

// Session recordings (shared/recording): a team's (Teams plan) or, for the workspace "personal", the caller's own on every plan. Team routes use the team route guards; the machine policy is read with
// the machine's runtime credential and proof, like the audit backlog.
func registerRecordingRoutes(mux *http.ServeMux, s *recordings.Service, gateway *browserterminal.Gateway, signer browserMachineSignerReader, read, write func(http.Handler) http.Handler) {
	mux.Handle("GET /v1/teams/{team_id}/recordings", read(recordingHandler(s, "list")))
	mux.Handle("GET /v1/teams/{team_id}/recording-key", read(recordingHandler(s, "key")))
	mux.Handle("POST /v1/teams/{team_id}/recording-key", write(recordingHandler(s, "create_key")))
	mux.Handle("PUT /v1/teams/{team_id}/recording-key/grants", write(recordingHandler(s, "grants")))
	mux.Handle("PUT /v1/teams/{team_id}/recording-settings", write(recordingHandler(s, "settings")))
	mux.Handle("POST /v1/recordings/{recording_id}/replay", write(recordingReplay(s, gateway, signer)))
	mux.Handle("PUT /v1/recordings/{recording_id}/name", write(recordingHandler(s, "rename")))
	mux.Handle("GET /v1/recordings/{recording_id}/share", read(recordingShareHandler(s, "state")))
	mux.Handle("POST /v1/recordings/{recording_id}/share", write(recordingShareHandler(s, "create")))
	mux.Handle("PATCH /v1/recordings/{recording_id}/share", write(recordingShareHandler(s, "update")))
	mux.Handle("DELETE /v1/recordings/{recording_id}/share", write(recordingShareHandler(s, "stop")))
}

// recordingReplay is POST /v1/recordings/{id}/replay. The service writes the replay audit event first; the browser
// form then gets its single-use browser ticket and stream URL, the CLI form its machine ticket from the service.
func recordingReplay(s *recordings.Service, gateway *browserterminal.Gateway, signer browserMachineSignerReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		var in recording.ReplayRequest
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		p, _ := principalFromContext(r.Context())
		browser := in.BrowserPublicKeySHA256 != ""
		if browser && (p.Session.ID == "" || p.Client != nil) {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "A browser sign-in is required to replay in the browser.")
			return
		}
		if browser && (gateway == nil || signer == nil) {
			writeError(w, r, 503, "recordings_unavailable", "Browser replay is unavailable. Try again.")
			return
		}
		id := r.PathValue("recording_id")
		out, err := s.Replay(r.Context(), account, id, in)
		if err != nil || !browser {
			writeRecordingResult(w, r, out, err)
			return
		}
		ticket, streamURL, decision, err := gateway.IssueRecording(r.Context(), account, p.Session.ID, id, r.Header.Get("Origin"), in.BrowserPublicKeySHA256)
		var root peeridentity.AccountKey
		if err == nil {
			// The machine owner's transport root signs the machine's certificate (writeTerminalBrowserTicket).
			if root, err = signer.MachineTransportSigner(r.Context(), decision.OwnerAccountID, decision.MachineID, time.Now().UTC()); err != nil {
				writeError(w, r, 503, "recordings_unavailable", "Machine identity is temporarily unavailable. Try again.", err)
				return
			}
		}
		var pending browserterminal.TooManyPendingTicketsError
		switch {
		case err == nil:
			out.Ticket, out.StreamURL, out.Subprotocols, out.ExpiresAt = ticket.Value, streamURL, []string{browserterminal.Subprotocol, terminalprotocol.BrowserTicketPrefix + ticket.Value}, ticket.ExpiresAt
			out.Role, out.EdgeNodeID, out.OwnerAccountID = ticket.Role, decision.EdgeNodeID, decision.OwnerAccountID
			out.RootKeyID, out.RootPublicKey, out.RootFingerprint = root.KeyID, base64.RawURLEncoding.EncodeToString(root.PublicKey), hex.EncodeToString(root.Fingerprint[:])
			writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
		case expectedHTTPErrorOnly(err, browserterminal.ErrBrowserKeyInvalid):
			writeError(w, r, http.StatusBadRequest, "invalid_browser_key", "Create a new browser key and retry.")
		case expectedHTTPErrorOnly(err, browserterminal.ErrForbidden, browserterminal.ErrTicketInvalid, browserterminal.ErrSessionInactive):
			writeError(w, r, http.StatusForbidden, recording.ErrorForbidden, "This browser cannot replay the recording. Sign in again and retry.")
		case expectedHTTPErrorOnly(err, browserterminal.ErrHostUnavailable):
			writeError(w, r, http.StatusConflict, "machine_unavailable", "The recording's machine is offline. It can be replayed when the machine is back online.")
		case errors.As(err, &pending):
			writeError(w, r, http.StatusTooManyRequests, "too_many_pending", "Too many replays are opening at once. Wait a moment and retry.")
		default:
			writeError(w, r, 503, "recordings_unavailable", "Browser replay is unavailable. Try again.", err)
		}
	}
}

func recordingHandler(s *recordings.Service, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		limitEnvironmentJSON(w, r, 2<<20)
		team, ctx := r.PathValue("team_id"), r.Context()
		var out any
		var err error
		switch action {
		case "list":
			q := r.URL.Query()
			f := recordings.Filter{MachineID: q.Get("machine"), SessionID: q.Get("session"), Kind: q.Get("kind")}
			if f.Limit, err = queryInt(r, "limit", 0); err == nil {
				f.Offset, err = queryInt(r, "offset", 0)
			}
			if err != nil {
				err = recordings.ErrInvalid
				break
			}
			out, err = s.List(ctx, account, team, f)
		case "key":
			out, err = s.KeyState(ctx, account, team)
		case "create_key":
			var in recording.KeyCreate
			if !decodeStrictJSON(w, r, &in) {
				return
			}
			out, err = s.CreateKey(ctx, account, team, in)
		case "grants":
			var in recording.GrantsPut
			if !decodeStrictJSON(w, r, &in) {
				return
			}
			err = s.PutGrants(ctx, account, team, in)
			out = map[string]bool{"granted": err == nil}
		case "settings":
			var in recording.Settings
			if !decodeStrictJSON(w, r, &in) {
				return
			}
			err = s.PutSettings(ctx, account, team, in)
			out = in
		case "rename":
			var in recording.Name
			if !decodeStrictJSON(w, r, &in) {
				return
			}
			err = s.Rename(ctx, account, r.PathValue("recording_id"), in)
			out = in
		}
		writeRecordingResult(w, r, out, err)
	}
}

func writeRecordingResult(w http.ResponseWriter, r *http.Request, out any, err error) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
	case errors.Is(err, recordings.ErrInvalid):
		writeError(w, r, 400, "invalid_request", "The recording request is invalid.")
	case errors.Is(err, recordings.ErrNotFound):
		writeError(w, r, 404, recording.ErrorNotFound, "The recording or team is unavailable.")
	case errors.Is(err, recordings.ErrForbidden):
		writeError(w, r, 403, recording.ErrorForbidden, "The team's policy does not let you do this. Ask a team admin for a recording_view rule on this machine.")
	case errors.Is(err, recordings.ErrNeedsTeam):
		writeError(w, r, 409, recording.ErrorTeamPlanRequired, "Recordings of a team's terminals need the Teams plan. Your personal recordings are free.")
	case errors.Is(err, recordings.ErrKeyUnavailable):
		writeError(w, r, 409, recording.ErrorKeyUnavailable, "The team has no recording key yet. A team admin sets it up in Settings.")
	case errors.Is(err, recordings.ErrKeyPending):
		writeError(w, r, 409, recording.ErrorKeyPending, "You have replay permission but no copy of the recording key yet. Ask a team member who can replay to open Paperboat once.")
	case errors.Is(err, recordings.ErrKeyConflict):
		writeError(w, r, 409, recording.ErrorKeyConflict, "The recording key or a viewer's vault changed. Reload and try again.")
	case errors.Is(err, recordings.ErrNoBucket):
		writeError(w, r, 409, "bucket_not_configured", "The team has no bucket for recordings.")
	case errors.Is(err, recordings.ErrNotArchived):
		writeError(w, r, 409, "recording_not_archived", "This recording was never copied to the team bucket.")
	case errors.Is(err, recordings.ErrTooMany):
		writeError(w, r, 429, "too_many_pending", "Too many replays are open at once. Wait a few minutes and retry.")
	case errors.Is(err, recordings.ErrDeleted):
		writeError(w, r, 410, recording.ErrorRecordingDeleted, "The recording was deleted from its machine.")
	case errors.Is(err, teams.ErrSSORequired):
		writeWorkspaceError(w, r, workspace.ErrSSORequired)
	default:
		writeError(w, r, 503, "recordings_unavailable", "Session recordings are unavailable. Try again.", err)
	}
}

// machineRecordingPolicy is GET /v1/machine/recording-policy for the machine named by its runtime credential.
func machineRecordingPolicy(identities machineRequestVerifier, s *recordings.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		proof, err := base64url.Decode(r.Header.Get("X-Paperboat-Machine-Proof"))
		if err != nil || len(proof) == 0 || identities == nil {
			writeError(w, r, 401, "unauthenticated", "Current signed runtime identity is required.")
			return
		}
		identity, err := identities.VerifyMachineRequest(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), proof, r.Method, r.URL.Path, nil)
		if err != nil {
			writeMachineProofFailure(w, r, err, "unauthenticated", "Current signed runtime identity is required.")
			return
		}
		policy, err := s.MachinePolicy(r.Context(), identity.MachineID)
		switch {
		case errors.Is(err, recordings.ErrMachineGone):
			writeError(w, r, 403, "machine_identity_invalid", "This machine identity is no longer current.")
		case err != nil:
			writeError(w, r, 503, "recordings_unavailable", "The recording policy is unavailable; retry.", err)
		default:
			writeJSON(w, http.StatusOK, SuccessResponse{Data: policy})
		}
	}
}
