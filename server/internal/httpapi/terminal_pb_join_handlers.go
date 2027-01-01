package httpapi

import (
	"net/http"
	"strings"
	"unicode"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// fromPB sends a request with a credential of its own to pb and every other one to browser, whose checks of origin,
// cookies and CSRF token stay as they are. Only the sign-in a person made in pb counts as one.
func fromPB(devices *auth.DeviceService, pb, browser http.Handler) http.Handler {
	if devices == nil {
		return browser
	}
	signedIn := requireBearerAuth(devices, requireScope("machines:connect", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := principalFromContext(r.Context()); !ok || p.Client == nil || p.Client.APITokenID != "" || p.Client.RecipeID != "" {
			writePBSignInRequired(w, r)
			return
		}
		pb.ServeHTTP(w, r)
	})))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Authorization")) == 0 {
			browser.ServeHTTP(w, r)
			return
		}
		// A browser says where it comes from or brings cookies: a credential beside them does not get it past its checks.
		if len(r.Header.Values("Origin")) > 0 || len(r.Header.Values("Cookie")) > 0 {
			writeError(w, r, http.StatusForbidden, "origin_failed", "This request didn’t come from Paperboat. Open the console and try again.")
			return
		}
		// An API token or a hosted agent, already known by its own check.
		if _, known := principalFromContext(r.Context()); known {
			writePBSignInRequired(w, r)
			return
		}
		signedIn.ServeHTTP(w, r)
	})
}

func writePBSignInRequired(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusForbidden, "pb_sign_in_required", "Sign in to pb as yourself to join a shared terminal. API tokens, recipes and agents cannot.")
}

// terminalPBTicket is terminalBrowserTicket for pb's own sign-in. origin is the console's, which the edge is told too.
func terminalPBTicket(gateway *browserterminal.Gateway, signer browserMachineSignerReader, origin string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		var input struct {
			BrowserPublicKeySHA256 string `json:"browser_public_key_sha256"`
		}
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		ticket, streamURL, decision, err := gateway.IssueCLI(r.Context(), p.User.ID, p.Client.SessionID, r.PathValue("session_id"), origin, input.BrowserPublicKeySHA256)
		writeTerminalBrowserTicket(w, r, signer, ticket, streamURL, decision, err)
	}
}

// terminalPBCodeJoin is terminalCodeJoin for pb: it gets the guest's token in the answer, where a browser gets a cookie.
// The account lends the guest its name and nothing else.
func terminalPBCodeJoin(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		p, _ := principalFromContext(r.Context())
		sessionID := r.PathValue("session_id")
		if !terminalGuestResourceID.MatchString(sessionID) {
			writeTerminalCodeError(w, r, usermachines.ErrTerminalCodeInvalid)
			return
		}
		var input struct {
			Code string `json:"code"`
		}
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		guest, value, ok := admitWithCode(w, r, service, sessionID, input.Code, guestName(p.User.DisplayName), p.User.DisplayName)
		if !ok {
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"session": value, "access_method": "code", "guest_token": guest.Token}})
	}
}

// guestName is the account's name as a guest may have it: without invisible characters, which names in some scripts
// hold, and never an email address.
func guestName(account string) string {
	name := strings.TrimSpace(terminaldetails.Text(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, account), 64))
	if name == "" || strings.Contains(name, "@") {
		return "Guest"
	}
	return name
}

// terminalPBGuestTicket is terminalGuestBrowserTicket for pb, which brings the guest's token in the body.
func terminalPBGuestTicket(service *usermachines.Service, gateway *browserterminal.Gateway, signer browserMachineSignerReader, origin string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var input struct {
			GuestToken             string `json:"guest_token"`
			BrowserPublicKeySHA256 string `json:"browser_public_key_sha256"`
		}
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		guest, err := service.AuthenticateTerminalGuest(r.Context(), r.PathValue("session_id"), input.GuestToken)
		if err != nil {
			writeTerminalCodeError(w, r, err)
			return
		}
		ticket, streamURL, decision, err := gateway.IssueGuest(r.Context(), guest.ID, guest.SessionID, origin, input.BrowserPublicKeySHA256)
		writeTerminalBrowserTicket(w, r, signer, ticket, streamURL, decision, err)
	}
}
