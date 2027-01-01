package httpapi

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"net/http"
	"slices"

	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

type teamAPI interface {
	Create(context.Context, string, teams.CreateRequest) (teams.Team, error)
	Machine(context.Context, string, string, teams.MachineRequest) (teams.Team, error)
	GrantMachine(context.Context, string, string, teams.MachineGrantRequest) (teams.Team, error)
	ChangeMachineAccess(context.Context, string, string, teams.MachineAccessChange) (teams.Team, error)
	MachineAccess(context.Context, string, string, string, []string) (teams.MachineAccessDetail, error)
	MachineAccessList(context.Context, string, string, string, int) (paging.Page[teams.MachineAccess], error)
	List(context.Context, string) ([]teams.Team, error)
	Get(context.Context, string, string) (teams.Team, error)
	Members(context.Context, string, string, string, bool, string, int) (paging.Page[teams.Member], error)
	Grants(context.Context, string, string, string, int) (paging.Page[teams.Grant], error)
	Machines(context.Context, string, string, string, int) (paging.Page[teams.MachineBinding], error)
	Mutate(context.Context, string, string, teams.MutationRequest) (teams.Team, error)
	Invite(context.Context, string, string, teams.InviteRequest) (teams.Invitation, error)
	CheckInvitations(context.Context, string, string, teams.InvitationCheckRequest) ([]teams.InvitationCheck, error)
	Accept(context.Context, string, string, teams.AcceptRequest) (teams.Team, error)
	CancelInvite(context.Context, string, string, string, teams.MutationRequest) (teams.Team, error)
	Grant(context.Context, string, string, teams.GrantRequest) (teams.Team, error)
	Attach(context.Context, string, string, teams.AttachRequest) (teams.Team, error)
}

const teamSuspendedMessage = "This team is suspended. Contact support."

func registerTeamRoutes(mux *http.ServeMux, service teamAPI, read, write func(http.Handler) http.Handler) {
	registerTeamInvitationRoutes(mux, service, read, write)
	handle := func(pattern, action string, mutation bool) {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			account, ok := vaultScopePrincipal(w, r)
			if !ok {
				return
			}
			team := r.PathValue("team_id")
			limitEnvironmentJSON(w, r, 16<<10)
			var out any
			var err error
			switch action {
			case "list":
				var list []teams.Team
				list, err = service.List(r.Context(), account)
				if pin := teamPin(r.Context()); pin != "" {
					list = slices.DeleteFunc(list, func(t teams.Team) bool { return t.TeamID != pin })
				}
				out = list
			case "roles":
				out = teams.Matrix()
			case "members", "grants", "machines", "machine_access":
				var limit int
				if limit, err = paging.Limit(r.URL.Query()); err != nil {
					err = teams.ErrInvalid
					break
				}
				cursor := r.URL.Query().Get("cursor")
				switch action {
				case "members":
					out, err = service.Members(r.Context(), account, team, r.URL.Query().Get("q"), r.URL.Query().Get("active") == "true", cursor, limit)
				case "machine_access":
					out, err = service.MachineAccessList(r.Context(), account, team, cursor, limit)
				case "grants":
					out, err = service.Grants(r.Context(), account, team, cursor, limit)
				default:
					out, err = service.Machines(r.Context(), account, team, cursor, limit)
				}
			case "get":
				out, err = service.Get(r.Context(), account, team)
			case "mutate":
				var in teams.MutationRequest
				if !decodeStrictJSON(w, r, &in) {
					return
				}
				if !tokenTeamAction(w, r, in.Action) {
					return
				}
				out, err = service.Mutate(r.Context(), account, team, in)
			case "invite":
				var in teams.InviteRequest
				if !decodeStrictJSON(w, r, &in) {
					return
				}
				out, err = service.Invite(r.Context(), account, team, in)
			case "invite_check":
				var in teams.InvitationCheckRequest
				if !decodeStrictJSON(w, r, &in) {
					return
				}
				var checks []teams.InvitationCheck
				checks, err = service.CheckInvitations(r.Context(), account, team, in)
				out = invitationChecks(checks)
			case "accept":
				var in teams.AcceptRequest
				if !decodeStrictJSON(w, r, &in) {
					return
				}
				out, err = service.Accept(r.Context(), account, r.PathValue("invitation_id"), in)
			case "cancel":
				var in teams.MutationRequest
				if !decodeStrictJSON(w, r, &in) {
					return
				}
				out, err = service.CancelInvite(r.Context(), account, team, r.PathValue("invitation_id"), in)
			case "grant":
				var in teams.GrantRequest
				if !decodeStrictJSON(w, r, &in) {
					return
				}
				out, err = service.Grant(r.Context(), account, team, in)
			case "machine":
				var in teams.MachineRequest
				if !decodeStrictJSON(w, r, &in) {
					return
				}
				out, err = service.Machine(r.Context(), account, team, in)
			case "machine_grant":
				var in teams.MachineGrantRequest
				if !decodeStrictJSON(w, r, &in) {
					return
				}
				out, err = service.GrantMachine(r.Context(), account, team, in)
			case "machine_access_detail":
				out, err = service.MachineAccess(r.Context(), account, team, r.PathValue("machine_id"), r.URL.Query()["account_id"])
			case "machine_access_change":
				var in teams.MachineAccessChange
				if !decodeStrictJSON(w, r, &in) {
					return
				}
				out, err = service.ChangeMachineAccess(r.Context(), account, team, in)
			case "attach":
				var in teams.AttachRequest
				if !decodeStrictJSON(w, r, &in) {
					return
				}
				out, err = service.Attach(r.Context(), account, team, in)
			}
			if err == nil {
				out = teamViewFor(out, account)
			}
			if writeEmailPolicyError(w, r, err) {
				return
			}
			var refused *teams.PolicyInvalidError
			switch {
			case errors.As(err, &refused):
				writePolicyRefusal(w, r, refused)
			case expectedHTTPErrorOnly(err, teams.ErrReservedSlug):
				writeError(w, r, http.StatusBadRequest, "team_id_reserved", teams.ErrReservedSlug.Error())
			case expectedHTTPErrorOnly(err, teams.ErrSuspended):
				writeError(w, r, http.StatusConflict, "team_suspended", teamSuspendedMessage)
			case expectedHTTPErrorOnly(err, teams.ErrForbidden):
				writeError(w, r, http.StatusForbidden, "forbidden", "Current team role and exact resource permission are required.")
			case expectedHTTPErrorOnly(err, teams.ErrNotFound):
				writeError(w, r, http.StatusNotFound, "not_found", "Team or resource is unavailable.")
			case expectedHTTPErrorOnly(err, teams.ErrBillingActive):
				writeError(w, r, http.StatusConflict, "team_subscription_active", "Cancel the team subscription or resolve its pending checkout before deleting the team.")
			case writeMachineNameTaken(w, r, err):
			case expectedHTTPErrorOnly(err, teams.ErrMachinePublication):
				writeError(w, r, http.StatusConflict, "machine_publication_active", teams.ErrMachinePublication.Error())
			case expectedHTTPErrorOnly(err, teams.ErrMachineTeamResources):
				writeError(w, r, http.StatusConflict, "machine_team_resources_active", teams.ErrMachineTeamResources.Error())
			case expectedHTTPErrorOnly(err, teams.ErrMachineOtherTeam):
				writeError(w, r, http.StatusConflict, "machine_team_resources_active", teams.ErrMachineOtherTeam.Error())
			case expectedHTTPErrorOnly(err, teams.ErrMachineOwnerLeft):
				writeError(w, r, http.StatusConflict, "machine_owner_not_member", teams.ErrMachineOwnerLeft.Error())
			case expectedHTTPErrorOnly(err, teams.ErrAlreadyMember):
				writeError(w, r, http.StatusConflict, "already_member", alreadyMemberMessage)
			case expectedHTTPErrorOnly(err, teams.ErrConflict):
				writeError(w, r, http.StatusConflict, "team_changed", "Team changed. Refresh its current state before retrying.")
			case expectedHTTPErrorOnly(err, teams.ErrExpired):
				writeError(w, r, http.StatusConflict, "invitation_unavailable", "Invitation expired, was cancelled or has already been accepted.")
			case expectedHTTPErrorOnly(err, teams.ErrInvalid):
				writeError(w, r, http.StatusBadRequest, "invalid_request", "Check the team action, resource permission and confirmation.")
			case expectedHTTPErrorOnly(err, teams.ErrDirectoryManaged):
				writeError(w, r, http.StatusConflict, "directory_managed", teams.ErrDirectoryManaged.Error())
			case expectedHTTPErrorOnly(err, teams.ErrDomainNotVerified):
				writeError(w, r, http.StatusBadRequest, "invitation_domain_not_verified", teams.ErrDomainNotVerified.Error())
			case expectedHTTPErrorOnly(err, teams.ErrSeatRequired):
				writeError(w, r, http.StatusConflict, "seat_required", teams.ErrSeatRequired.Error())
			case expectedHTTPErrorOnly(err, teams.ErrLimit):
				writeTeamLimit(w, r, err)
			case expectedHTTPErrorOnly(err, teams.ErrReceiptTooLarge):
				writeError(w, r, http.StatusInternalServerError, "team_receipt_too_large", "This team change was not made: its result is too large to record. Make the change in smaller steps.", err)
			case err != nil:
				writeError(w, r, http.StatusInternalServerError, "internal_error", "Team operation could not be confirmed. Retry the same operation to reconcile its result.", err)
			default:
				writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
			}
		})
		if mutation {
			mux.Handle(pattern, write(h))
		} else {
			mux.Handle(pattern, read(h))
		}
	}
	handle("POST /v1/teams/{team_id}/machines", "machine", true)
	handle("POST /v1/teams/{team_id}/machine-grants", "machine_grant", true)
	handle("GET /v1/teams/{team_id}/machine-access", "machine_access", false)
	handle("GET /v1/teams/{team_id}/machine-access/{machine_id}", "machine_access_detail", false)
	handle("POST /v1/teams/{team_id}/machine-access", "machine_access_change", true)
	handle("GET /v1/teams", "list", false)
	handle("GET /v1/team-roles", "roles", false)
	handle("GET /v1/teams/{team_id}", "get", false)
	handle("GET /v1/teams/{team_id}/members", "members", false)
	handle("GET /v1/teams/{team_id}/grants", "grants", false)
	handle("GET /v1/teams/{team_id}/machines", "machines", false)
	handle("POST /v1/teams/{team_id}/actions", "mutate", true)
	handle("POST /v1/teams/{team_id}/invitations", "invite", true)
	handle("POST /v1/teams/{team_id}/invitations/check", "invite_check", true)
	handle("POST /v1/team-invitations/{invitation_id}/accept", "accept", true)
	handle("POST /v1/teams/{team_id}/invitations/{invitation_id}/cancel", "cancel", true)
	handle("POST /v1/teams/{team_id}/grants", "grant", true)
	handle("POST /v1/teams/{team_id}/resources", "attach", true)
}

// writePolicyRefusal answers a team change the access policy does not take, mostly because one of its own tests expects
// otherwise: the caller changes the test first, or asks who may.
func writePolicyRefusal(w http.ResponseWriter, r *http.Request, refused *teams.PolicyInvalidError) {
	first := refused.Errors[0]
	message := "The access policy refuses this change, so nothing changed: " + first.Message
	if first.Path != "" {
		message += " (" + first.Path + " in the policy file)"
	}
	if more := len(refused.Errors) - 1; more > 0 {
		message += fmt.Sprintf(", and %d more", more)
	}
	writeErrorDetails(w, r, http.StatusUnprocessableEntity, "policy_refuses_change", message+".", map[string]any{"errors": refused.Errors})
}

// teamViewFor shows a caller only the machine requests they may see.
func teamViewFor(out any, account string) any {
	switch value := out.(type) {
	case teams.Team:
		return teams.ViewFor(value, account)
	case []teams.Team:
		views := make([]teams.Team, len(value))
		for i, team := range value {
			views[i] = teams.ViewFor(team, account)
		}
		return views
	}
	return out
}

func writeTeamLimit(w http.ResponseWriter, r *http.Request, err error) {
	var limit *teams.LimitError
	if errors.As(err, &limit) {
		writeErrorDetails(w, r, http.StatusConflict, "team_limit", teamLimitMessage(limit), map[string]any{"kind": limit.Kind, "used": limit.Used, "limit": limit.Limit})
	} else {
		writeError(w, r, http.StatusConflict, "team_limit", "Team capacity reached. Remove unused entries before retrying.")
	}
}

func teamLimitMessage(limit *teams.LimitError) string {
	return fmt.Sprintf("Team limit reached: %d of %d %s. Remove one the team no longer uses before retrying.", limit.Used, limit.Limit, limit.Noun())
}
