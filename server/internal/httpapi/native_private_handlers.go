package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/nativeprivateaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func nativePrivateGrant(service *nativeprivateaccess.Service) http.HandlerFunc {
	type request struct {
		OperationID  string `json:"operation_id"`
		ResourceKind string `json:"resource_kind"`
		ResourceID   string `json:"resource_id"`
		RouteID      string `json:"route_id"`
		Protocol     string `json:"protocol"`
		// machine_lan_service: the published service and the LAN host:port inside it; machine_exit: the destination.
		ServiceID     string `json:"service_id,omitempty"`
		TargetAddress string `json:"target_address,omitempty"`
		Workspace     string `json:"workspace,omitempty"` // machine_exit: whose offer is used
	}
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		var body request
		decoder := json.NewDecoder(io.LimitReader(r.Body, 4097))
		if decoder.Decode(&body) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Native private access request is invalid.")
			return
		}
		if body.OperationID == "" || strings.TrimSpace(body.OperationID) != body.OperationID || (body.ResourceKind != "machine_service" && body.ResourceKind != "machine_lan_service" && body.ResourceKind != "machine_exit") || body.ResourceID == "" || body.RouteID == "" || (body.Protocol != "tcp" && body.Protocol != "udp") {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Native private access request is invalid.")
			return
		}
		r = withSSONamed(r, p.User.ID, usermachines.SSOSubject{Machine: body.ResourceID})
		grant, err := service.Issue(r.Context(), nativeprivateaccess.Request{AccountID: p.User.ID, UserID: p.User.ID, CLIClientSessionID: p.Client.SessionID, OperationID: body.OperationID, ResourceKind: body.ResourceKind, ResourceID: body.ResourceID, RouteID: body.RouteID, Protocol: body.Protocol, ServiceID: body.ServiceID, TargetAddress: body.TargetAddress, Workspace: body.Workspace})
		if writeSDKLimitError(w, r, err) {
			return
		}
		switch {
		case err == nativeprivateaccess.ErrInvalid:
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Native private access request is invalid.")
		case err == machineservices.ErrTeamPrivateAccessOff:
			writeError(w, r, http.StatusForbidden, "team_private_access_off", "The team has not allowed private access to its shared machines. Ask a team owner or admin to turn it on.")
		case err == machineservices.ErrPortBlockedByOwner:
			writeError(w, r, http.StatusForbidden, "port_blocked_by_owner", "An access rule blocks this port on this machine; the machine's owner can change that.")
		case err == machineservices.ErrPortBlockedByTeam:
			writeError(w, r, http.StatusForbidden, "port_blocked_by_team", "An access rule blocks this port on this machine; a team admin can change that.")
		case err == nativeprivateaccess.ErrServiceNotAnnounced:
			w.Header().Set("Retry-After", "2")
			writeError(w, r, http.StatusConflict, "service_not_announced", "The machine has not announced this port yet. It is retried automatically; check that the service is listening.")
		case err == nativeprivateaccess.ErrMachineOffline:
			writeError(w, r, http.StatusConflict, "machine_offline", "The machine is offline. Start it, then try again.")
		case err == nativeprivateaccess.ErrServiceNotPublished:
			writeError(w, r, http.StatusConflict, "service_not_published", "That service is not published on this machine. List services with pb service ls.")
		case err == nativeprivateaccess.ErrPortNotAllowed:
			writeError(w, r, http.StatusForbidden, "port_not_allowed", "No access to this port of the service. An access rule must allow it.")
		case err == nativeprivateaccess.ErrDeniedByRule:
			writeError(w, r, http.StatusForbidden, "denied_by_rule", "An access rule blocks this host. Ask a workspace admin.")
		case err == teams.ErrSSORequired:
			writeWorkspaceError(w, r, workspace.ErrSSORequired)
		case err == nativeprivateaccess.ErrDenied:
			writeError(w, r, http.StatusForbidden, "forbidden", "Native private access is not allowed.")
		case err != nil:
			writeError(w, r, http.StatusServiceUnavailable, "native_private_unavailable", "Native private access is temporarily unavailable.", err)
		default:
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, SuccessResponse{Data: grant})
		}
	}
}
