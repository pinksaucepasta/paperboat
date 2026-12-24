package httpapi

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/clientupdate"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/nodemetrics"
)

// UpdateCheck is pbh's check-in (its node's runtime credential): it reports its own version and learns the update
// that was asked for, if any, and what it is to run. A pbh below its update floor is told so (426) with how to update.
func (h *SelfhostHandlers) UpdateCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	credential, ok := bearerToken(r)
	if !ok || len(r.Header.Values("Authorization")) != 1 {
		writeError(w, r, 401, "runtime_unauthorized", "Supply this node's runtime credential.", nil)
		return
	}
	var in struct {
		Version string                 `json:"version"`
		Usage   *nodemetrics.HostUsage `json:"usage"`
		// The key the node signs its usage reports with, and the public key that is to replace it.
		UsageKeyID   string `json:"usage_key_id"`
		NextUsageKey string `json:"next_usage_key"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in) != nil {
		writeError(w, r, 400, "invalid_request", `Send {"version": <this pbh release>}.`, nil)
		return
	}
	check, err := h.Service.UpdateCheck(r.Context(), credential, in.Usage)
	switch {
	case errors.Is(err, selfhost.ErrUnauthorized):
		writeError(w, r, 401, "runtime_unauthorized", "This node's credential is no longer accepted; contact its operator.", nil)
		return
	case err != nil:
		writeError(w, r, 503, "update_check_unavailable", "The update check is unavailable; retry shortly.", err)
		return
	}
	if in.UsageKeyID != "" {
		// A renewal that fails is asked for again in a minute, months before the key ends: it never holds back an update.
		if check.UsageKey, err = h.Service.UsageKeyCheck(r.Context(), credential, in.UsageKeyID, in.NextUsageKey); err != nil {
			slog.Warn("usage_key_not_renewed", "key", in.UsageKeyID, "error", err)
		}
	}
	// An operator's update request comes first: it is how a node below the floor gets current.
	if check.Update == nil {
		if floor := h.Floors["pbh"]; floor != nil {
			if _, release := clientupdate.ParseVersion(in.Version); release {
				if policy, err := floor.Get(r.Context()); err == nil && clientupdate.RequiresUpdate(policy, in.Version, time.Now()) {
					writeErrorDetails(w, r, http.StatusUpgradeRequired, "update_required", controlplane.UpdateRequiredMessage("pbh", in.Version, policy), map[string]any{"minimum_version": policy.MinimumVersion, "reason": policy.Reason})
					return
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, SuccessResponse{Data: check})
}

// UpdateReport records one step of the node's running update, with the exact failure and its support reference.
func (h *SelfhostHandlers) UpdateReport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	credential, ok := bearerToken(r)
	if !ok || len(r.Header.Values("Authorization")) != 1 {
		writeError(w, r, 401, "runtime_unauthorized", "Supply this node's runtime credential.", nil)
		return
	}
	var in struct {
		ID               string `json:"id"`
		State            string `json:"state"`
		Detail           string `json:"detail"`
		SupportReference string `json:"support_reference"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in) != nil {
		writeError(w, r, 400, "invalid_request", "Send the update id, its state, and an optional detail and support reference.", nil)
		return
	}
	err := h.Service.UpdateReport(r.Context(), credential, in.ID, in.State, in.Detail, in.SupportReference)
	switch {
	case errors.Is(err, selfhost.ErrUnauthorized):
		writeError(w, r, 401, "runtime_unauthorized", "This node's credential is no longer accepted; contact its operator.", nil)
	case errors.Is(err, selfhost.ErrInvalid):
		writeError(w, r, 400, "invalid_request", "Use a known step, a detail of at most 1024 bytes and a support reference of at most 128.", nil)
	case errors.Is(err, selfhost.ErrUpdateNotRunning):
		writeError(w, r, 409, "update_not_running", "This update is not running on this node (finished, replaced or another node's).", nil)
	case err != nil:
		writeError(w, r, 503, "update_report_unavailable", "The update report is unavailable; retry shortly.", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
