package httpapi

import (
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"net/http"
)

func terminalSessionCatalog(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		query, valid := readInventoryQuery(w, r, []string{"running", "closed", "unavailable"}, true, "machine_id")
		if !valid {
			return
		}
		// machine_id: one machine's sessions (the console's machine page), counted and paged on their own.
		machineID, valid := readMachineIDFilter(w, r)
		if !valid {
			return
		}
		ctx := r.Context()
		// What is shared by email is in no workspace; a sign-in bound to one sees nothing outside it.
		if _, pinned := workspace.Pinned(ctx); pinned || query.Owner != "shared" {
			ctx = personalWorkspaceContext(ctx)
		}
		items, total, err := service.TerminalSessionInventory(ctx, account, usermachines.InventoryOptions{Limit: query.Limit, Offset: query.Offset, Q: query.Q, State: query.State, Owner: query.Owner, Closed: query.Closed, MachineID: machineID})
		if err != nil {
			writeError(w, r, 500, "internal_error", "Terminal sessions could not be loaded.", err)
			return
		}
		for i := range items {
			items[i].HideOwner()
		}
		writeJSON(w, 200, SuccessResponse{Data: paging.ByOffset(items, query.Limit, query.Offset, total)})
	}
}

// terminalSessionDetails signs grants to ask the machines of listed terminals what they show and who is attached
// (shared/terminaldetails). A person's own client asks: an API token or a cloud MCP client gets none, as neither can
// read a machine without the server in between.
func terminalSessionDetails(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		if _, token := auth.APITokenFromContext(r.Context()); token || auth.ScopedToken(r.Context()).Valid {
			writeError(w, r, http.StatusForbidden, "forbidden", "Terminal details go from the machine to pb, the app or the console only. Use pb on your own computer.")
			return
		}
		var in struct {
			SessionIDs      []string `json:"session_ids"`
			SourceMachineID string   `json:"source_machine_id"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		if len(in.SessionIDs) == 0 || len(in.SessionIDs) > 200 {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Name 1 to 200 terminal sessions.")
			return
		}
		viewer := usermachines.TerminalViewer{AccountID: account, SourceMachineID: in.SourceMachineID}
		if p, _ := principalFromContext(r.Context()); p.Client != nil {
			viewer.CLIClientSessionID = p.Client.SessionID
		}
		grants, err := service.TerminalDetailGrants(personalWorkspaceContext(r.Context()), viewer, in.SessionIDs)
		if err != nil {
			writeError(w, r, 500, "internal_error", "Terminal details could not be authorized.", err)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: map[string]any{"grants": grants}})
	}
}

// teamInboxFiles signs grants to have the caller's own machines open the sealed file lists of these sends
// (shared/terminaldetails). Like terminalSessionDetails, it is for a person's own client.
func teamInboxFiles(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		if _, token := auth.APITokenFromContext(r.Context()); token || auth.ScopedToken(r.Context()).Valid {
			writeError(w, r, http.StatusForbidden, "forbidden", "File names go from your machine to pb, the app or the console only. Use pb on your own computer.")
			return
		}
		var in struct {
			RequestIDs []string `json:"request_ids"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		if len(in.RequestIDs) == 0 || len(in.RequestIDs) > 200 {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Name 1 to 200 requests.")
			return
		}
		grants, err := service.FileListGrants(r.Context(), account, in.RequestIDs)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "File names could not be authorized.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"grants": grants}})
	}
}

func terminalSessionSharing(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		item, err := service.TerminalSessionSharing(r.Context(), account, r.PathValue("session_id"))
		if errors.Is(err, usermachines.ErrTerminalSessionNotFound) {
			writeError(w, r, 404, "terminal_session_not_found", "Terminal session was not found.")
			return
		}
		if errors.Is(err, teams.ErrSSORequired) {
			writeWorkspaceError(w, r, workspace.ErrSSORequired)
			return
		}
		if err != nil {
			writeError(w, r, 500, "internal_error", "Terminal sharing could not be loaded.", err)
			return
		}
		if auth.ScopedToken(r.Context()).Valid { // a token learns nobody's name
			item.People = nil
		}
		writeJSON(w, 200, SuccessResponse{Data: item})
	}
}
func terminalSessionGrant(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		var in struct {
			TeamID             string `json:"team_id"`
			OperationID        string `json:"operation_id"`
			ExpectedGeneration uint64 `json:"expected_generation"`
			Audience           string `json:"audience"`
			AccountID          string `json:"account_id"`
			Role               string `json:"role"`
			Active             bool   `json:"active"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		item, err := service.GrantTerminalSessionSharing(r.Context(), account, in.TeamID, r.PathValue("session_id"), teams.TerminalSessionGrantRequest{OperationID: in.OperationID, ExpectedGeneration: in.ExpectedGeneration, Audience: in.Audience, AccountID: in.AccountID, Role: in.Role, Active: in.Active})
		writeTerminalSharingMutation(w, r, item, err)
	}
}
func terminalSessionEndSharing(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		var in struct {
			OperationID        string `json:"operation_id"`
			ExpectedGeneration uint64 `json:"expected_generation"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		item, err := service.EndTerminalSessionSharing(r.Context(), account, r.PathValue("session_id"), in.OperationID, in.ExpectedGeneration)
		writeTerminalSharingMutation(w, r, item, err)
	}
}
func terminalSessionRemoveParticipant(service *usermachines.Service, gateway *browserterminal.Gateway) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		var in struct {
			OperationID        string `json:"operation_id"`
			ExpectedGeneration uint64 `json:"expected_generation"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		session := r.PathValue("session_id")
		item, err := service.RemoveTerminalParticipant(r.Context(), account, session, r.PathValue("account_id"), in.OperationID, in.ExpectedGeneration)
		if gateway != nil {
			gateway.Recheck(session)
		}
		writeTerminalSharingMutation(w, r, item, err)
	}
}
func terminalSessionParticipantRole(service *usermachines.Service, gateway *browserterminal.Gateway) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		var in struct {
			Role                     usermachines.TerminalBrowserRole `json:"role"`
			ConfirmInteractiveAccess bool                             `json:"confirm_interactive_access"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		session := r.PathValue("session_id")
		item, err := service.SetTerminalParticipantRole(r.Context(), account, session, r.PathValue("account_id"), in.Role, in.ConfirmInteractiveAccess)
		if gateway != nil { // also after a change that one share took and another did not
			gateway.Recheck(session)
		}
		writeTerminalSharingMutation(w, r, item, err)
	}
}
func writeTerminalSharingMutation(w http.ResponseWriter, r *http.Request, item usermachines.SharedTerminalSession, err error) {
	var half *usermachines.TerminalAccessHalfChangedError
	var wider *usermachines.TerminalWiderShareError
	switch {
	case errors.As(err, &half):
		writeError(w, r, http.StatusServiceUnavailable, "terminal_access_half_changed", half.Now+" Try again.", half.Err)
	case errors.As(err, &wider):
		writeError(w, r, 409, "terminal_person_in_wider_share", "Everyone in "+wider.Share+" can open this terminal, so one person can’t be removed. Change that in Share first.")
	case errors.Is(err, teams.ErrSSORequired):
		writeWorkspaceError(w, r, workspace.ErrSSORequired)
	case errors.Is(err, teams.ErrForbidden):
		writeError(w, r, 403, "forbidden", "Only the terminal session owner can change sharing.")
	case errors.Is(err, teams.ErrConflict):
		writeError(w, r, 409, "team_changed", "Team changed. Refresh before retrying.")
	case errors.Is(err, usermachines.ErrTerminalBrowserPolicyConflict):
		writeError(w, r, 409, "terminal_browser_policy_changed", "Sharing changed. Refresh before retrying.")
	case errors.Is(err, usermachines.ErrTerminalBrowserInteractionConfirmationRequired):
		writeError(w, r, 400, "interactive_confirmation_required", "Confirm that this person can run commands in this terminal.")
	case errors.Is(err, usermachines.ErrTerminalRoleHeldByPolicy):
		writeError(w, r, 409, "terminal_role_set_by_policy", "The access policy decides what this person can do in this terminal.")
	case errors.Is(err, usermachines.ErrTerminalGuestCodeExpired):
		writeError(w, r, 409, "terminal_guest_code_expired", "The join code has expired. This guest can stay as they are or be removed.")
	case errors.Is(err, usermachines.ErrTerminalParticipantGone):
		writeError(w, r, 404, "terminal_participant_not_found", "This person no longer has access to the terminal.")
	case errors.Is(err, teams.ErrInvalid), errors.Is(err, usermachines.ErrTerminalBrowserPolicyInvalid):
		writeError(w, r, 400, "invalid_request", "Check the sharing audience, member, role and operation.")
	case errors.Is(err, teams.ErrLimit):
		var limit *teams.LimitError
		if errors.As(err, &limit) {
			writeErrorDetails(w, r, 409, "team_limit", fmt.Sprintf("Team limit reached: %d of %d %s. End sharing the team no longer uses before retrying.", limit.Used, limit.Limit, limit.Noun()), map[string]any{"kind": limit.Kind, "used": limit.Used, "limit": limit.Limit})
		} else {
			writeError(w, r, 409, "terminal_session_limit", "Terminal session sharing limit reached. End unused sharing before retrying.")
		}
	case errors.Is(err, teams.ErrTerminalSharingRefused):
		writeTerminalSharingRefused(w, r)
	case errors.Is(err, usermachines.ErrTerminalSessionEnded):
		writeError(w, r, 409, "terminal_session_closed", "This terminal session has closed, so it cannot be shared. Start or choose a running session.")
	case errors.Is(err, usermachines.ErrTerminalSharingNotApplied):
		writeError(w, r, 409, "terminal_sharing_not_applied", "The session could not be shared; it may have just closed or restarted. Check `pb session list` and retry.")
	case errors.Is(err, teams.ErrNotFound), errors.Is(err, usermachines.ErrTerminalSessionNotFound):
		writeError(w, r, 404, "terminal_session_not_found", "Terminal session was not found.")
	case errors.Is(err, usermachines.ErrMachineCapabilityUnavailable):
		writeError(w, r, http.StatusConflict, "terminal_host_unavailable", "The machine running this session did not answer. Check it with `pb status`, then retry the same command.")
	case errors.Is(err, teams.ErrReceiptTooLarge):
		writeError(w, r, 500, "team_receipt_too_large", "This sharing change was not made: its result is too large to record. Make the change in smaller steps.", err)
	case err != nil:
		writeError(w, r, 500, "internal_error", "Terminal sharing could not be changed. Retry the same operation.", err)
	default:
		writeJSON(w, 200, SuccessResponse{Data: item})
	}
}
