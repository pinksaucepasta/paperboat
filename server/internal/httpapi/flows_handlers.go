package httpapi

import (
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/flowlog"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// flowsRequest parses the flow log filters shared by list and export. It writes the error response and
// returns false when the request is invalid.
func flowsRequest(w http.ResponseWriter, r *http.Request, extra ...string) (string, workspace.Scope, flowlog.Query, bool) {
	p, ok := principalFromContext(r.Context())
	if !ok {
		writeError(w, r, 401, "unauthenticated", "Sign in to view network flows.")
		return "", workspace.Scope{}, flowlog.Query{}, false
	}
	scope, err := selectedWorkspace(r)
	if err != nil {
		writeWorkspaceError(w, r, err)
		return "", scope, flowlog.Query{}, false
	}
	values := r.URL.Query()
	allowed := map[string]bool{"workspace": true, "limit": true, "cursor": true, "machine_id": true, "src_account_id": true,
		"consumer": true, "outcome": true, "since": true, "until": true}
	for _, key := range extra {
		allowed[key] = true
	}
	for key, entries := range values {
		if !allowed[key] || len(entries) != 1 {
			writeError(w, r, 400, "invalid_flows_query", "Choose supported network flow filters, each once.")
			return "", scope, flowlog.Query{}, false
		}
	}
	q := flowlog.Query{Cursor: values.Get("cursor"), MachineID: values.Get("machine_id"), SrcAccountID: values.Get("src_account_id"),
		Consumer: values.Get("consumer"), Outcome: values.Get("outcome")}
	if values.Has("limit") {
		if q.Limit, err = strconv.Atoi(values.Get("limit")); err != nil || q.Limit < 1 {
			err = flowlog.ErrInvalid
		}
	}
	if err == nil {
		if q.Since, err = activityTime(values, "since"); err == nil {
			q.Until, err = activityTime(values, "until")
		}
	}
	if err != nil || q.Validate() != nil {
		writeError(w, r, 400, "invalid_flows_query", "Choose valid network flow filters (limit 1 to 200, times are RFC 3339).")
		return "", scope, q, false
	}
	return p.User.ID, scope, q, true
}

func flowsGet(reader *flowlog.Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		account, scope, q, ok := flowsRequest(w, r)
		if !ok {
			return
		}
		out, err := reader.List(r.Context(), account, scope, q)
		writeFlowsResult(w, r, err, func() { writeJSON(w, 200, SuccessResponse{Data: out}) })
	}
}

// flowsExport streams the flow log as a CSV or JSON lines file (team workspaces).
func flowsExport(reader *flowlog.Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		account, scope, q, ok := flowsRequest(w, r, "format")
		if !ok {
			return
		}
		format := r.URL.Query().Get("format")
		if !slices.Contains(activity.Formats, format) {
			writeError(w, r, 400, "invalid_flows_query", "Choose an export format: csv or jsonl.")
			return
		}
		out := &deferredHeader{w: w, format: format, team: scope.ID, log: "flows"}
		err := reader.Export(r.Context(), account, scope, q, format, out)
		if out.started {
			// The file is already streaming; a late error can only end it early.
			return
		}
		writeFlowsResult(w, r, err, func() { out.start() })
	}
}

func writeFlowsResult(w http.ResponseWriter, r *http.Request, err error, ok func()) {
	switch {
	case errors.Is(err, flowlog.ErrInvalid):
		writeError(w, r, 400, "invalid_flows_query", "Choose valid network flow filters and cursor.")
	case errors.Is(err, flowlog.ErrPlanRequired):
		writeError(w, r, 409, "plan_required", "Network flow logs are not part of this workspace's plan.")
	case errors.Is(err, flowlog.ErrExportNeedsTeam):
		writeError(w, r, 400, "flows_export_team_only", "Network flow export is available in team workspaces.")
	case err != nil && !errors.Is(err, workspace.ErrForbidden) && !errors.Is(err, workspace.ErrInvalid):
		writeError(w, r, 500, "flows_unavailable", "Network flows are unavailable. Try again.", err)
	default:
		writeActivityResult(w, r, err, ok)
	}
}
