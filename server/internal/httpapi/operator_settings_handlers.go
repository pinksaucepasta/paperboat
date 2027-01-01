package httpapi

import (
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/analytics"
	"github.com/pinksaucepasta/paperboat/server/internal/backupplan"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/filestorage"
	"github.com/pinksaucepasta/paperboat/server/internal/links"
	"github.com/pinksaucepasta/paperboat/server/internal/logdays"
	"github.com/pinksaucepasta/paperboat/server/internal/ownstorage"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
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

// registerOperatorLinks is the support email and the addresses this server shows to everybody.
func registerOperatorLinks(mux *http.ServeMux, opts Options) {
	admin := operatorSetting(mux, opts, func(w http.ResponseWriter, r *http.Request, err error) {
		noStore(w)
		var invalid links.Invalid
		if errors.As(err, &invalid) {
			writeError(w, r, http.StatusBadRequest, "invalid_request", string(invalid))
			return
		}
		writeSettingUnavailable(w, r, err)
	})
	admin("GET /v1/admin/settings/links", func(w http.ResponseWriter, r *http.Request, _ principal) error {
		out, err := links.Read(r.Context(), opts.SettingsStore.Pool())
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("PUT /v1/admin/settings/links", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in links.Links
		if !operatorSecretBody(w, r, 8192, &in) {
			return links.Invalid("Enter the support email, the privacy policy and the status page, each as text.")
		}
		out, err := links.Save(r.Context(), opts.SettingsStore, !opts.Config.Billing.Limits.NoPlans, p.User.ID, in)
		if err != nil {
			return err
		}
		return data(w, out)
	})
}

// registerOperatorAnalyticsProject is the PostHog project events go to and the Analytics page reads.
func registerOperatorAnalyticsProject(mux *http.ServeMux, opts Options) {
	admin := operatorSetting(mux, opts, func(w http.ResponseWriter, r *http.Request, err error) {
		noStore(w)
		var invalid analytics.Invalid
		switch {
		case errors.As(err, &invalid):
			writeError(w, r, http.StatusBadRequest, "invalid_request", string(invalid))
		case errors.Is(err, analytics.ErrKeyNeeded):
			writeError(w, r, http.StatusConflict, "analytics_key_needed", "Enter the personal API key. The stored one goes only to the PostHog it was entered for.")
		case errors.Is(err, analytics.ErrKeyLost):
			writeError(w, r, http.StatusConflict, "analytics_key_needed", "The saved personal API key can no longer be read. Enter it again.")
		default:
			writeSettingUnavailable(w, r, err)
		}
	})
	admin("GET /v1/admin/settings/analytics", func(w http.ResponseWriter, r *http.Request, _ principal) error {
		out, err := analytics.Show(r.Context(), opts.SettingsStore)
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("PUT /v1/admin/settings/analytics", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in analytics.Input
		if !operatorSecretBody(w, r, 8192, &in) {
			return analytics.Invalid("Enter the addresses, the keys and the project ID, each as text.")
		}
		out, err := analytics.Save(r.Context(), opts.SettingsStore, p.User.ID, in)
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("DELETE /v1/admin/settings/analytics", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := analytics.Remove(r.Context(), opts.SettingsStore, p.User.ID); err != nil {
			return err
		}
		return done(w)
	})
}

// registerOperatorBackupPlan is when pbh backs the database up and how long it keeps the backups.
func registerOperatorBackupPlan(mux *http.ServeMux, opts Options) {
	admin := operatorSetting(mux, opts, func(w http.ResponseWriter, r *http.Request, err error) {
		noStore(w)
		var invalid backupplan.Invalid
		switch {
		case errors.As(err, &invalid):
			writeError(w, r, http.StatusBadRequest, "invalid_request", string(invalid))
		case errors.Is(err, backupplan.ErrDeletes):
			writeError(w, r, http.StatusConflict, "backups_deleted", "A shorter time deletes older backups for good. Confirm that this is what you want.")
		default:
			writeSettingUnavailable(w, r, err)
		}
	})
	admin("GET /v1/admin/settings/backups", func(w http.ResponseWriter, r *http.Request, _ principal) error {
		out, err := backupplan.Read(r.Context(), opts.SettingsStore.Pool())
		if err != nil {
			return err
		}
		if opts.Config.Environment == config.EnvironmentDevelopment { // pbh sets production
			out = out.WithoutPbh()
		}
		return data(w, out)
	})
	admin("PUT /v1/admin/settings/backups", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in backupplan.Input
		if !operatorSecretBody(w, r, 1024, &in) {
			return backupplan.Invalid("Enter the schedule as text and the days as a whole number.")
		}
		out, err := backupplan.Save(r.Context(), opts.SettingsStore, p.User.ID, in)
		if err != nil {
			return err
		}
		return data(w, out)
	})
}

// registerOperatorFileStorage is where the server keeps files.
func registerOperatorFileStorage(mux *http.ServeMux, opts Options) {
	admin := operatorSetting(mux, opts, func(w http.ResponseWriter, r *http.Request, err error) {
		noStore(w)
		var invalid filestorage.Invalid
		var left *filestorage.LeftError
		var probe *teambucket.ProbeError
		switch {
		case errors.As(err, &invalid):
			writeError(w, r, http.StatusBadRequest, "invalid_request", string(invalid))
		case errors.Is(err, filestorage.ErrKeyNeeded):
			writeError(w, r, http.StatusConflict, "storage_key_needed", "Enter the secret key. The stored one goes only to the storage it was entered for.")
		case errors.Is(err, ownstorage.ErrKeyLost):
			writeError(w, r, http.StatusConflict, "storage_key_needed", "The saved secret key can no longer be read. Enter it again.")
		case errors.As(err, &left):
			writeError(w, r, http.StatusConflict, "storage_files_left", left.Error())
		case errors.As(err, &probe):
			writeError(w, r, http.StatusUnprocessableEntity, "storage_check_failed", "A test file could not be "+map[string]string{"write": "written", "read": "read back", "delete": "deleted"}[probe.Step]+": "+probe.Message)
		default:
			writeSettingUnavailable(w, r, err)
		}
	})
	admin("GET /v1/admin/settings/storage", func(w http.ResponseWriter, r *http.Request, _ principal) error {
		out, err := opts.FileStorage.Read(r.Context())
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("PUT /v1/admin/settings/storage", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in filestorage.Input
		if !operatorSecretBody(w, r, 8192, &in) {
			return filestorage.Invalid("Enter the address, region, bucket and keys, each as text.")
		}
		out, err := opts.FileStorage.Save(r.Context(), p.User.ID, in)
		if err != nil {
			return err
		}
		return data(w, out)
	})
}
