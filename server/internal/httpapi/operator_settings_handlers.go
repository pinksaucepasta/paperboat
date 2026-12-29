package httpapi

import (
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/logdays"
)

// operatorSetting registers the routes of one setting in the admin panel; refuse answers what they return.
func operatorSetting(mux *http.ServeMux, opts Options, refuse func(http.ResponseWriter, *http.Request, error)) func(string, func(http.ResponseWriter, *http.Request, principal) error) {
	return func(pattern string, run func(http.ResponseWriter, *http.Request, principal) error) {
		mux.Handle(pattern, operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := principalFromContext(r.Context())
			if err := run(w, r, p); err != nil {
				refuse(w, r, err)
			}
		})))
	}
}

// writeSettingUnavailable answers a setting that could not be read or written.
func writeSettingUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	writeError(w, r, http.StatusServiceUnavailable, "setting_unavailable", "The setting could not be read or changed. Try again in a moment.", err)
}

// registerOperatorLogDays is how long a server without plans keeps its logs.
func registerOperatorLogDays(mux *http.ServeMux, opts Options) {
	business := opts.Config.Business
	if !business.OwnTimes {
		return
	}
	admin := operatorSetting(mux, opts, func(w http.ResponseWriter, r *http.Request, err error) {
		noStore(w)
		var invalid logdays.Invalid
		switch {
		case errors.As(err, &invalid):
			writeError(w, r, http.StatusBadRequest, "invalid_request", string(invalid))
		case errors.Is(err, logdays.ErrDeletes):
			writeError(w, r, http.StatusConflict, "log_days_deletes", "A shorter time deletes older entries for good. Confirm that this is what you want.")
		default:
			writeSettingUnavailable(w, r, err)
		}
	})
	admin("GET /v1/admin/settings/logs", func(w http.ResponseWriter, r *http.Request, _ principal) error {
		out, err := logdays.Read(r.Context(), opts.SettingsStore.Pool(), business)
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("PUT /v1/admin/settings/logs", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in logdays.Input
		if !operatorSecretBody(w, r, 1024, &in) {
			return logdays.Invalid("Enter both times as whole numbers of days.")
		}
		out, err := logdays.Save(r.Context(), opts.SettingsStore, business, p.User.ID, in)
		if err != nil {
			return err
		}
		return data(w, out)
	})
}
