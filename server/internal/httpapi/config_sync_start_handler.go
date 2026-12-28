package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/tunneldispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
)

// MachineConfigPlanner has a machine work out its config sync with its own file (*tunneldispatch.Dispatcher).
type MachineConfigPlanner interface {
	PlanConfigSync(context.Context, tunneldispatch.Request, configsync.PlanRequest) (configsync.Plan, error)
}

// configSyncStart starts config sync on one of the person's own online machines, or changes its repository or direction.
func configSyncStart(service *controlplane.ConfigAssignmentService, access *controlplane.ConfigRepositoryAccessService, machines MachineConfigPlanner) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		var in struct {
			RepositoryID    string `json:"repository_id"`
			Mode            string `json:"mode"`
			WarningRevision string `json:"warning_revision"`
			ExpectedVersion int64  `json:"expected_version"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		machine := r.PathValue("machine_id")
		item, err := service.StartSync(r.Context(), access, p.User.ID, machine, controlplane.SyncStart(in), func(ctx context.Context, document configsync.PlanRequest) (configsync.Plan, error) {
			trace := tunnelRequestContext(p, r)
			return machines.PlanConfigSync(ctx, tunneldispatch.Request{ActorID: p.User.ID, MachineID: machine, RequestID: trace.RequestID, CorrelationID: trace.CorrelationID}, document)
		})
		if err != nil {
			writeConfigSyncStartError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: assignmentResponse(item)})
	}
}

func writeConfigSyncStartError(w http.ResponseWriter, r *http.Request, err error) {
	var refusal *tunneldispatch.Refusal
	switch {
	case errors.As(err, &refusal):
		writeErrorDetails(w, r, refusal.Status, refusal.Code, refusal.Message, refusal.Details)
	case errors.Is(err, tunneldispatch.ErrMachineOffline):
		writeError(w, r, http.StatusConflict, "machine_offline", "The machine is offline. Bring it online, then try again.")
	case errors.Is(err, tunneldispatch.ErrTerminalDenied):
		writeError(w, r, http.StatusForbidden, "terminal_access_required", "You may not open a terminal on this machine, so you cannot set up its config sync here.")
	case errors.Is(err, teams.ErrSSORequired), errors.Is(err, workspace.ErrSSORequired):
		writeError(w, r, http.StatusForbidden, "team_sso_required", ssoRequiredMessage)
	case errors.Is(err, controlplane.ErrConfigSyncPlanInvalid):
		writeError(w, r, http.StatusConflict, "config_sync_refused", "The config sync files of the machine or the repository cannot be used as they are. Run `pb config sync validate` on the machine to see why.", err)
	case errors.Is(err, tunneldispatch.ErrMachineUnreachable):
		writeError(w, r, http.StatusServiceUnavailable, "machine_unreachable", "The machine did not answer. Try again; if it keeps failing, run `pb doctor` on it.", err)
	case errors.Is(err, controlplane.ErrAssignmentConflict):
		writeError(w, r, http.StatusConflict, "version_conflict", "Config sync on this machine changed meanwhile. Reload the page and try again.")
	case errors.Is(err, controlplane.ErrAssignmentForbidden):
		writeError(w, r, http.StatusNotFound, "not_found_or_forbidden", "The machine or repository was not found, or is not yours.")
	case errors.Is(err, controlplane.ErrAssignmentInvalid):
		writeError(w, r, http.StatusBadRequest, "validation_failed", "Choose a connected repository and a direction.")
	case errors.Is(err, controlplane.ErrAssignmentTeamReadOnly):
		writeConfigAssignmentFailure(w, r, err, "")
	default:
		writeConfigRepositoryReadAccessError(w, r, err)
	}
}
