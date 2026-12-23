package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/problems"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// InstallationHealthAPI is the installation's problems and machines (problems.Service).
type InstallationHealthAPI interface {
	Report(context.Context, *http.Request, []byte) (installation.ReportAnswer, error)
	List(context.Context) (problems.List, error)
	Mute(ctx context.Context, operator, id string, hours int) (problems.Entry, error)
	MainServers(context.Context) (problems.MainServers, error)
}

func registerInstallationHealth(mux *http.ServeMux, opts Options) {
	mux.Handle("POST /v1/selfhost/installation/report", installationReport(opts.InstallationHealth))
	if opts.OperatorAuth == nil {
		return
	}
	mux.Handle("GET /v1/admin/problems", operatorRoute(opts, installationProblems(opts.InstallationHealth)))
	mux.Handle("POST /v1/admin/problems/{problem_id}/mute", operatorRoute(opts, installationProblemMute(opts.InstallationHealth)))
	mux.Handle("GET /v1/admin/main-servers", operatorRoute(opts, installationMainServers(opts.InstallationHealth)))
}

// installationReport takes a machine's report. The request is signed with the key the machine joined with; there is no
// other credential.
func installationReport(service InstallationHealthAPI) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, installation.MaxSignedBody+1))
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "The report could not be read.")
			return
		}
		answer, err := service.Report(r.Context(), r, body)
		switch {
		case errors.Is(err, installation.ErrSignature):
			writeError(w, r, http.StatusUnauthorized, "installation_signature_refused", "This machine is not part of the installation. Add it again from Main servers.")
		case errors.Is(err, installation.ErrClock):
			writeError(w, r, http.StatusUnauthorized, "installation_clock_wrong", "This machine's clock is more than five minutes off. Set it to the right time.")
		case errors.Is(err, installation.ErrBodyTooLarge):
			writeError(w, r, http.StatusRequestEntityTooLarge, "validation_failed", "The report is too large.")
		case errors.Is(err, problems.ErrInvalid):
			writeError(w, r, http.StatusBadRequest, "validation_failed", "Request body must match the documented schema.")
		case errors.Is(err, problems.ErrStale):
			writeError(w, r, http.StatusConflict, "installation_report_stale", "A newer report of this machine is already stored.")
		case err != nil:
			writeError(w, r, http.StatusServiceUnavailable, "installation_report_unavailable", "The report could not be stored. It is sent again in a minute.", err)
		default:
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, SuccessResponse{Data: answer})
		}
	})
}

func installationProblems(service InstallationHealthAPI) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list, err := service.List(r.Context())
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "operator_unavailable", "The problems could not be read. Try again later.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: list})
	})
}

func installationMainServers(service InstallationHealthAPI) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list, err := service.MainServers(r.Context())
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "operator_unavailable", "The machines could not be read. Try again later.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: list})
	})
}

func installationProblemMute(service InstallationHealthAPI) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Hours *int `json:"hours"`
		}
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		if input.Hours == nil {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "Say for how many hours; 0 ends it.")
			return
		}
		p, _ := principalFromContext(r.Context())
		entry, err := service.Mute(r.Context(), p.User.ID, r.PathValue("problem_id"), *input.Hours)
		switch {
		case errors.Is(err, problems.ErrInvalid):
			writeError(w, r, http.StatusBadRequest, "validation_failed", "Hours are 0 to 720.")
		case errors.Is(err, problems.ErrNotFound):
			writeError(w, r, http.StatusNotFound, "not_found", "That problem is not open any more.")
		case err != nil:
			writeError(w, r, http.StatusServiceUnavailable, "operator_unavailable", "The result is unavailable. Check the problem and try again.", err)
		default:
			writeJSON(w, http.StatusOK, SuccessResponse{Data: entry})
		}
	})
}
