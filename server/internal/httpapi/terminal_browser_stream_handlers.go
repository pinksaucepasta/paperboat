package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
	"net/http"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/server/internal/peeridentity"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

type browserMachineSignerReader interface {
	MachineTransportSigner(context.Context, string, string, time.Time) (peeridentity.AccountKey, error)
}

func terminalBrowserTicket(gateway *browserterminal.Gateway, signer browserMachineSignerReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Session.ID == "" || p.Client != nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "A browser sign-in is required.")
			return
		}
		var input struct {
			BrowserPublicKeySHA256 string `json:"browser_public_key_sha256"`
		}
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		ticket, streamURL, decision, err := gateway.Issue(r.Context(), p.User.ID, p.Session.ID, r.PathValue("session_id"), r.Header.Get("Origin"), input.BrowserPublicKeySHA256)
		writeTerminalBrowserTicket(w, r, signer, ticket, streamURL, decision, err)
	}
}
func writeTerminalBrowserTicket(w http.ResponseWriter, r *http.Request, signer browserMachineSignerReader, ticket browserterminal.Ticket, streamURL string, decision browserterminal.Decision, err error) {
	if writePlanLimitReached(w, r, err) {
		return
	}
	var pending browserterminal.TooManyPendingTicketsError
	switch {
	case errors.Is(err, teams.ErrSSORequired):
		writeWorkspaceError(w, r, workspace.ErrSSORequired)
	case expectedHTTPErrorOnly(err, browserterminal.ErrBrowserKeyInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_browser_key", "This connection's key is not valid. Open the terminal again.")
	case expectedHTTPErrorOnly(err, browserterminal.ErrSessionInactive):
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Your sign-in has ended. Sign in again.")
	case errors.As(err, &pending) && expectedHTTPErrorOnly(err, pending):
		w.Header().Set("Retry-After", strconv.Itoa(int(pending.RetryAfter/time.Second)))
		writeError(w, r, http.StatusTooManyRequests, "too_many_pending_tickets", "Too many of your terminal connections are starting at once. Try again shortly.")
	case expectedHTTPErrorOnly(err, browserterminal.ErrSessionClosed):
		writeError(w, r, http.StatusConflict, "terminal_session_closed", "This terminal has closed or is unavailable.")
	case expectedHTTPErrorOnly(err, browserterminal.ErrMachineEdgeUnavailable):
		writeError(w, r, http.StatusConflict, "machine_edge_unavailable", "This machine's edge connection is down. It reconnects on its own; check that Paperboat is running on the machine.")
	case expectedHTTPErrorOnly(err, browserterminal.ErrForbidden, browserterminal.ErrTicketInvalid):
		writeError(w, r, http.StatusNotFound, "terminal_session_not_found", "This terminal doesn't exist or isn't shared with you.")
	case err != nil:
		writeError(w, r, http.StatusServiceUnavailable, "terminal_unavailable", "This terminal is temporarily unavailable. Retry shortly.", err)
	default:
		if signer == nil {
			writeError(w, r, http.StatusServiceUnavailable, "terminal_unavailable", "Machine identity is temporarily unavailable.")
			return
		}
		machineKey, keyErr := signer.MachineTransportSigner(r.Context(), decision.OwnerAccountID, decision.MachineID, time.Now().UTC())
		if keyErr != nil {
			writeError(w, r, http.StatusServiceUnavailable, "terminal_unavailable", "Machine identity is temporarily unavailable.", keyErr)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"stream_url": streamURL, "subprotocols": []string{browserterminal.Subprotocol, terminalprotocol.BrowserTicketPrefix + ticket.Value}, "expires_at": ticket.ExpiresAt, "role": ticket.Role, "machine_id": decision.MachineID, "edge_node_id": decision.EdgeNodeID, "owner_account_id": decision.OwnerAccountID, "root_key_id": machineKey.KeyID, "root_public_key": base64.RawURLEncoding.EncodeToString(machineKey.PublicKey), "root_fingerprint": hex.EncodeToString(machineKey.Fingerprint[:])}})
	}
}

// inspectorBrowserTicket admits a console inspector channel (F17) for one of
// the caller's own inspector credentials. Captures never pass through here:
// the ticket only opens the E2E browser channel to the temporary tunnel's machine.
func inspectorBrowserTicket(gateway *browserterminal.Gateway, signer browserMachineSignerReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Session.ID == "" || p.Client != nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "A browser sign-in is required.")
			return
		}
		var input struct {
			CredentialID           string `json:"credential_id"`
			BrowserPublicKeySHA256 string `json:"browser_public_key_sha256"`
		}
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		ticket, streamURL, decision, err := gateway.IssueInspector(r.Context(), p.User.ID, p.Session.ID, input.CredentialID, r.Header.Get("Origin"), input.BrowserPublicKeySHA256)
		switch {
		case expectedHTTPErrorOnly(err, browserterminal.ErrBrowserKeyInvalid):
			writeError(w, r, http.StatusBadRequest, "invalid_browser_key", "Create a new browser key and retry.")
		case expectedHTTPErrorOnly(err, browserterminal.ErrForbidden, browserterminal.ErrTicketInvalid):
			writeError(w, r, http.StatusForbidden, "inspector_not_authorized", "You cannot inspect these requests. Ask the owner of the tunnel for inspect access.")
		case expectedHTTPErrorOnly(err, browserterminal.ErrHostUnavailable):
			writeError(w, r, http.StatusConflict, "machine_unavailable", "The tunnel's machine is offline. Start Paperboat on it and retry.")
		default:
			writeTerminalBrowserTicket(w, r, signer, ticket, streamURL, decision, err)
		}
	}
}

// machineBrowserTicket admits the console's end-to-end encrypted channel to one machine, for its Inbox. The server
// checks access and issues the ticket; what the machine answers never passes through here.
func machineBrowserTicket(gateway *browserterminal.Gateway, signer browserMachineSignerReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Session.ID == "" || p.Client != nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "A browser sign-in is required.")
			return
		}
		var input struct {
			BrowserPublicKeySHA256 string `json:"browser_public_key_sha256"`
		}
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		ticket, streamURL, decision, err := gateway.IssueMachine(r.Context(), p.User.ID, p.Session.ID, r.PathValue("machine_id"), r.Header.Get("Origin"), input.BrowserPublicKeySHA256)
		switch {
		case expectedHTTPErrorOnly(err, browserterminal.ErrForbidden, browserterminal.ErrTicketInvalid):
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
		case expectedHTTPErrorOnly(err, browserterminal.ErrHostUnavailable):
			writeError(w, r, http.StatusConflict, "machine_offline", "The machine is offline. Its files can be read again when it is back.")
		default:
			writeTerminalBrowserTicket(w, r, signer, ticket, streamURL, decision, err)
		}
	}
}
