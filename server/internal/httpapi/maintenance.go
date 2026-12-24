package httpapi

import (
	"maps"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	sharedmaintenance "github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// maintenanceGate refuses every request while maintenance is on, except the few servedInMaintenance names. It stands
// before sign-in, API tokens, the access log and everything that reads the database. The answer is never a 401, 403 or 404:
// computers delete their sign-in and relays shut down on those. A held request ends when maintenance goes on.
func maintenanceGate(state *maintenance.State, origins []string, next http.Handler) http.Handler {
	if state == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servedInMaintenance(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if notice, on := state.On(); on {
			RefuseForMaintenance(notice, origins).ServeHTTP(w, r)
			return
		}
		if !isStreamingRoute(r) {
			next.ServeHTTP(w, r) // it finishes within the request timeout
			return
		}
		ctx, cancel := state.Serving(r.Context())
		defer cancel()
		ours := w.Header().Clone()
		held := &heldResponse{ResponseWriter: w, refuse: func() bool {
			notice, on := state.On()
			if on {
				clear(w.Header())
				maps.Copy(w.Header(), ours)
				RefuseForMaintenance(notice, origins).ServeHTTP(w, r)
			}
			return on
		}}
		next.ServeHTTP(held, r.WithContext(ctx))
	})
}

// servedInMaintenance: the admin panel, the checks of whoever runs the servers, and what an update of pb, pbh and the nodes
// reads, which nothing may keep from being repaired.
func servedInMaintenance(path string) bool {
	switch path {
	case "/healthz", "/readyz", "/metrics", "/v1/selfhost/runtime-readiness", "/v1/selfhost/port-probe", installation.UpdatePath, installation.UpdateStartPath:
		return true
	}
	for _, prefix := range []string{"/v1/operator/", "/v1/admin/", "/v1/selfhost/update/", "/tuf/", "/helper-releases/tuf/"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// RefuseForMaintenance answers 503 with the code maintenance. Retry-After spreads the callers over two minutes, so that not
// everybody comes back in one second.
func RefuseForMaintenance(notice sharedmaintenance.Notice, origins []string) http.Handler {
	return secureHeaders(cors(origins, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", strconv.Itoa(60+rand.IntN(121)))
		details := map[string]any{}
		if notice.Text != "" {
			details["text"] = notice.Text
		}
		if notice.ExpectedEnd != nil {
			details["expected_end"] = notice.ExpectedEnd.UTC().Format(time.RFC3339)
		}
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: APIError{Code: sharedmaintenance.Code, Message: notice.Message(time.Now().UTC()),
			RequestID: requestIDFromContext(r.Context()), Details: details}})
	})))
}

// heldResponse replaces the late answer of a request that maintenance ended ("nothing changed", "the client left") by the
// refusal, unless an answer was already on its way.
type heldResponse struct {
	http.ResponseWriter
	refuse  func() bool
	once    sync.Once
	refused bool
}

func (h *heldResponse) begin() bool {
	h.once.Do(func() { h.refused = h.refuse() })
	return !h.refused
}

func (h *heldResponse) WriteHeader(status int) {
	if h.begin() {
		h.ResponseWriter.WriteHeader(status)
	}
}

func (h *heldResponse) Write(p []byte) (int, error) {
	if !h.begin() {
		return len(p), nil
	}
	return h.ResponseWriter.Write(p)
}

func (h *heldResponse) Flush() {
	if h.begin() {
		_ = http.NewResponseController(h.ResponseWriter).Flush()
	}
}

func (h *heldResponse) Unwrap() http.ResponseWriter { return h.ResponseWriter }

func registerOperatorMaintenance(mux *http.ServeMux, opts Options) {
	mux.Handle("GET /v1/admin/maintenance", operatorRoute(opts, operatorMaintenanceGet(opts.Maintenance)))
	mux.Handle("PUT /v1/admin/maintenance", operatorRoute(opts, operatorMaintenancePut(opts.Maintenance)))
}

func operatorMaintenanceGet(state *maintenance.State) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		status, err := state.Status(r.Context())
		if err != nil {
			writeError(w, r, 503, "maintenance_unavailable", "The database does not answer, so the switch cannot be read. To put this machine into maintenance, run paperboat-server maintenance on there.", err)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: status})
	}
}

func operatorMaintenancePut(state *maintenance.State) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in maintenance.Input
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		p, _ := principalFromContext(r.Context())
		status, err := state.Set(r.Context(), p.User.ID, in)
		switch {
		case expectedHTTPErrorOnly(err, maintenance.ErrInvalid):
			writeError(w, r, 400, "invalid_request", "Use a text of at most 500 characters and an expected end that lies ahead.")
		case err != nil:
			writeError(w, r, 503, "maintenance_unavailable", "The database does not answer, so the switch was not changed. To put a machine into maintenance, run paperboat-server maintenance on there.", err)
		default:
			writeJSON(w, 200, SuccessResponse{Data: status})
		}
	}
}
