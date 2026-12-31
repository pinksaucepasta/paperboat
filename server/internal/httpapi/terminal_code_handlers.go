package httpapi

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

var terminalGuestResourceID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func terminalGuestCookieName(sessionID string) string { return "__Host-pb-terminal-" + sessionID }
func terminalGuestCookie(r *http.Request) (string, bool) {
	id := r.PathValue("session_id")
	if !terminalGuestResourceID.MatchString(id) {
		return "", false
	}
	cookies := r.CookiesNamed(terminalGuestCookieName(id))
	if len(cookies) != 1 || cookies[0].Value == "" {
		return "", false
	}
	return cookies[0].Value, true
}
func terminalCodeAccessGet(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		accountID, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		value, err := service.TerminalCodeAccess(r.Context(), accountID, r.PathValue("session_id"))
		if err != nil {
			writeTerminalCodeError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: value})
	}
}
func terminalCodeAccessPut(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		accountID, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		var input usermachines.TerminalCodeAccessMutation
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		value, err := service.SetTerminalCodeAccess(r.Context(), accountID, r.PathValue("session_id"), input)
		if err != nil {
			writeTerminalCodeError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: value})
	}
}
func terminalCodeJoin(service *usermachines.Service, authentication *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if authentication.ValidateBrowserRequest(r) != nil {
			writeError(w, r, http.StatusForbidden, "origin_failed", "This request didn’t come from Paperboat. Open the console and try again.")
			return
		}
		sessionID := r.PathValue("session_id")
		if !terminalGuestResourceID.MatchString(sessionID) {
			writeTerminalCodeError(w, r, usermachines.ErrTerminalCodeInvalid)
			return
		}
		var input struct {
			Code        string `json:"code"`
			DisplayName string `json:"display_name"`
		}
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		// An account gives its name here and nothing more: who joins with a code is a guest.
		user, _, err := authentication.AuthenticateRequest(r.Context(), r)
		if err != nil && !errors.Is(err, auth.ErrUnauthenticated) && !errors.Is(err, auth.ErrSignInUnavailable) {
			writeTerminalCodeError(w, r, err)
			return
		}
		guest, value, ok := admitWithCode(w, r, service, sessionID, input.Code, input.DisplayName, user.DisplayName)
		if !ok {
			return
		}
		http.SetCookie(w, &http.Cookie{Name: terminalGuestCookieName(sessionID), Value: guest.Token, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: guest.ExpiresAt, MaxAge: int(time.Until(guest.ExpiresAt).Seconds())})
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"session": value, "access_method": "code"}})
	}
}

// admitWithCode makes a guest of whoever has the code; on failure it has answered and left none behind.
func admitWithCode(w http.ResponseWriter, r *http.Request, service *usermachines.Service, sessionID, code, name, accountName string) (usermachines.TerminalGuestSession, usermachines.SharedTerminalSession, bool) {
	guest, err := service.JoinTerminalWithCode(r.Context(), sessionID, code, name, accountName)
	if err != nil {
		writeTerminalCodeError(w, r, err)
		return guest, usermachines.SharedTerminalSession{}, false
	}
	value, err := service.TerminalBrowserSession(r.Context(), "", guest.ID, sessionID)
	if err != nil {
		// The caller never got this newly created grant. Cleanup must still run when the failed request was cancelled.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
		defer cancel()
		if cleanupErr := service.DiscardTerminalGuest(cleanupCtx, sessionID, guest.ID); cleanupErr != nil {
			supportreport.CaptureFromContext(cleanupCtx, "paperboat-server", "http_terminal", "cleanup", "terminal_cleanup_failed", cleanupErr)
		}
		writeTerminalCodeError(w, r, err)
		return guest, value, false
	}
	return guest, value, true
}
func terminalBrowserSession(service *usermachines.Service, authentication *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		sessionID := r.PathValue("session_id")
		// Account access wins when currently authorized. No guest cookie is ever an account login.
		signInDue := false
		user, _, authErr := authentication.AuthenticateRequest(r.Context(), r)
		if authErr == nil {
			r = withSSONamed(r, user.ID, usermachines.SSOSubject{Session: sessionID})
			value, err := service.TerminalBrowserSession(r.Context(), user.ID, "", sessionID)
			if err == nil {
				writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"session": value, "access_method": "account"}})
				return
			}
			signInDue = errors.Is(err, teams.ErrSSORequired)
			if !signInDue && !errors.Is(err, usermachines.ErrTerminalSessionNotFound) {
				writeTerminalCodeError(w, r, err)
				return
			}
		} else if !errors.Is(authErr, auth.ErrUnauthenticated) && !errors.Is(authErr, auth.ErrSignInUnavailable) {
			writeTerminalCodeError(w, r, authErr)
			return
		}
		token, ok := terminalGuestCookie(r)
		if ok {
			guest, err := service.AuthenticateTerminalGuest(r.Context(), sessionID, token)
			if err == nil {
				value, err := service.TerminalBrowserSession(r.Context(), "", guest.ID, sessionID)
				if err == nil {
					writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"session": value, "access_method": "code"}})
					return
				}
				writeTerminalCodeError(w, r, err)
				return
			}
			if !errors.Is(err, usermachines.ErrTerminalCodeInvalid) {
				writeTerminalCodeError(w, r, err)
				return
			}
		}
		if signInDue { // a member of the team it is shared with
			writeWorkspaceError(w, r, workspace.ErrSSORequired)
			return
		}
		// Denial discloses neither whether the terminal exists nor its policy/metadata.
		writeError(w, r, http.StatusNotFound, "terminal_access_required", "Sign in with an allowed account or enter a valid join code.")
	}
}
func terminalGuestBrowserTicket(service *usermachines.Service, authentication *auth.Service, gateway *browserterminal.Gateway, signer browserMachineSignerReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if authentication.ValidateBrowserRequest(r) != nil {
			writeError(w, r, http.StatusForbidden, "origin_failed", "This request didn’t come from Paperboat. Open the console and try again.")
			return
		}
		var input struct {
			BrowserPublicKeySHA256 string `json:"browser_public_key_sha256"`
		}
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		token, ok := terminalGuestCookie(r)
		if !ok {
			writeTerminalCodeError(w, r, usermachines.ErrTerminalCodeInvalid)
			return
		}
		guest, err := service.AuthenticateTerminalGuest(r.Context(), r.PathValue("session_id"), token)
		if err != nil {
			writeTerminalCodeError(w, r, err)
			return
		}
		ticket, streamURL, decision, err := gateway.IssueGuest(r.Context(), guest.ID, guest.SessionID, r.Header.Get("Origin"), input.BrowserPublicKeySHA256)
		writeTerminalBrowserTicket(w, r, signer, ticket, streamURL, decision, err)
	}
}
func writeTerminalCodeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, usermachines.ErrTerminalCodeRateLimited):
		w.Header().Set("Retry-After", "60")
		writeError(w, r, http.StatusTooManyRequests, "terminal_code_rate_limited", "Too many join attempts. Wait a minute and retry.")
	case errors.Is(err, usermachines.ErrTerminalGuestCapacity):
		writeError(w, r, http.StatusConflict, "terminal_guest_capacity", "This terminal has reached its guest limit. Ask the owner to reset code access.")
	case errors.Is(err, usermachines.ErrTerminalCodeInvalid), errors.Is(err, usermachines.ErrTerminalSessionNotFound):
		writeError(w, r, http.StatusNotFound, "terminal_code_unavailable", "This code is invalid, expired, or no longer available. Ask the owner for a current code.")
	case errors.Is(err, usermachines.ErrTerminalBrowserPolicyInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_terminal_code_access", "Choose view-only or interactive access and an expiry of 1, 8, or 24 hours.")
	case errors.Is(err, teams.ErrTerminalSharingRefused):
		writeTerminalSharingRefused(w, r)
	case errors.Is(err, usermachines.ErrTerminalBrowserInteractionConfirmationRequired):
		writeError(w, r, http.StatusBadRequest, "interactive_confirmation_required", "Confirm that people with the code can run commands in this terminal.")
	case errors.Is(err, usermachines.ErrTerminalBrowserPolicyConflict):
		writeError(w, r, http.StatusConflict, "terminal_code_access_changed", "Code access changed. Refresh before retrying.")
	case errors.Is(err, usermachines.ErrTerminalBrowserSessionClosed):
		writeError(w, r, http.StatusConflict, "terminal_session_closed", "This terminal has closed or is unavailable.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "terminal_unavailable", "Terminal access is temporarily unavailable. Retry shortly.", err)
	}
}
