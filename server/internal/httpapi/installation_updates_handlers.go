package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/updates"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// registerInstallationUpdates adds the Updates page and the two routes by which the machines of the installation take part.
func registerInstallationUpdates(mux *http.ServeMux, opts Options) {
	service := opts.InstallationUpdates
	mux.Handle("POST /v1/selfhost/installation/update", installationRequest(func(r *http.Request, body []byte) (any, error) {
		return service.Ask(r.Context(), r, body)
	}))
	mux.Handle("POST /v1/selfhost/installation/update/start", installationRequest(func(r *http.Request, body []byte) (any, error) {
		return service.StartFromMachine(r.Context(), r, body)
	}))
	if opts.OperatorAuth == nil {
		return
	}
	mux.Handle("GET /v1/admin/updates", operatorRoute(opts, updatesAnswer(http.StatusOK, func(r *http.Request, _ string) (any, error) {
		return service.Read(r.Context())
	})))
	mux.Handle("POST /v1/admin/updates/check", operatorRoute(opts, updatesAnswer(http.StatusOK, func(r *http.Request, _ string) (any, error) {
		return service.Check(r.Context())
	})))
	mux.Handle("POST /v1/admin/updates", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Version         string `json:"version"`
			ShortStop       bool   `json:"short_stop"`
			StopAfterServer bool   `json:"stop_after_server"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		updatesAnswer(http.StatusAccepted, func(r *http.Request, operator string) (any, error) {
			return service.Start(r.Context(), updates.Start{RunID: startedBy(operator, r.Header.Get("Idempotency-Key")), Version: in.Version, ShortStop: in.ShortStop, StopAfterServer: in.StopAfterServer, By: operator})
		}).ServeHTTP(w, r)
	})))
	mux.Handle("PUT /v1/admin/updates/settings", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in updates.Settings
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		updatesAnswer(http.StatusOK, func(r *http.Request, operator string) (any, error) {
			return service.SetSettings(r.Context(), operator, in)
		}).ServeHTTP(w, r)
	})))
	mux.Handle("POST /v1/admin/updates/runs/{run_id}/retry", operatorRoute(opts, updatesAnswer(http.StatusAccepted, func(r *http.Request, operator string) (any, error) {
		return service.Retry(r.Context(), operator, r.PathValue("run_id"))
	})))
	mux.Handle("POST /v1/admin/updates/runs/{run_id}/continue", operatorRoute(opts, updatesAnswer(http.StatusAccepted, func(r *http.Request, operator string) (any, error) {
		return service.Continue(r.Context(), operator, r.PathValue("run_id"))
	})))
	mux.Handle("POST /v1/admin/updates/regions/{region}", operatorRoute(opts, updatesAnswer(http.StatusAccepted, func(r *http.Request, operator string) (any, error) {
		return service.UpdateRegion(r.Context(), operator, r.PathValue("region"))
	})))
}

// startedBy is the id of the update one press starts: the same press sent again finds it.
func startedBy(operator, key string) string {
	sum := sha256.Sum256([]byte(operator + "\n" + key))
	return "upd_" + hex.EncodeToString(sum[:16])
}

func updatesAnswer(status int, run func(r *http.Request, operator string) (any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		out, err := run(r, p.User.ID)
		if err != nil {
			installationError(w, r, err)
			return
		}
		writeJSON(w, status, SuccessResponse{Data: out})
	})
}

// updatesError answers a refused update; false for any other error.
func updatesError(w http.ResponseWriter, r *http.Request, err error) bool {
	var notReady *updates.NotReady
	var shortStop *updates.NeedsShortStop
	switch {
	case errors.As(err, &notReady):
		writeError(w, r, http.StatusConflict, "update_not_ready", notReady.Message)
	case errors.As(err, &shortStop):
		writeError(w, r, http.StatusConflict, "needs_short_stop", shortStop.Message)
	case errors.Is(err, updates.ErrRunning):
		writeError(w, r, http.StatusConflict, "update_running", "An update is running already.")
	case errors.Is(err, updates.ErrState):
		writeError(w, r, http.StatusConflict, "update_not_ready", "This update has nothing left to do. Reload the page.")
	case errors.Is(err, updates.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "This update or region was not found. Reload the page.")
	case errors.Is(err, updates.ErrInvalid):
		writeError(w, r, http.StatusBadRequest, "validation_failed", "Request body must match the documented schema.")
	default:
		return false
	}
	return true
}
