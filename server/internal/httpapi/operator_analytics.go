package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/pinksaucepasta/paperboat/server/internal/analytics"
	"github.com/pinksaucepasta/paperboat/server/internal/posthogquery"
	"github.com/pinksaucepasta/paperboat/server/internal/productusage"
)

// activitySeen answers POST /v1/me/activity: the console is open. The console sends it only for who shares usage statistics.
func activitySeen(uses *productusage.Recorder) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		uses.Mark(p.User.ID, productusage.Console)
		w.WriteHeader(http.StatusNoContent)
	}
}

// registerOperatorAnalytics serves the numbers of the Analytics page. All routes sit behind the operator guard, so
// every read is audited; callers pick only an app and a day range, and the PostHog key never leaves the server.
func registerOperatorAnalytics(mux *http.ServeMux, opts Options) {
	mux.Handle("GET /v1/admin/analytics/site", operatorRoute(opts, analyticsRead(opts.OperatorAnalytics, siteRead)))
	mux.Handle("GET /v1/admin/analytics/console", operatorRoute(opts, analyticsRead(opts.OperatorAnalytics, consoleRead)))
}

func siteRead(ctx context.Context, s analytics.Source, days int) (any, error) {
	return s.Site(ctx, days)
}

func consoleRead(ctx context.Context, s analytics.Source, days int) (any, error) {
	return s.Console(ctx, days)
}

func analyticsRead(sources analytics.Sources, read func(context.Context, analytics.Source, int) (any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		days := 0
		if raw := r.URL.Query().Get("days"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil {
				writeError(w, r, 400, "invalid_request", "Use days=7, 30 or 90.")
				return
			}
			days = n
		}
		source, err := sources.Current(r.Context())
		if errors.Is(err, analytics.ErrKeyLost) {
			writeError(w, r, 503, "analytics_key_refused", "The saved personal API key can no longer be read. Enter it again under Settings, Server.", err)
			return
		}
		if err != nil {
			writeSettingUnavailable(w, r, err)
			return
		}
		out, err := read(r.Context(), source, days)
		switch {
		case err == nil:
			writeJSON(w, 200, SuccessResponse{Data: out})
		case errors.Is(err, posthogquery.ErrNotConfigured):
			writeError(w, r, 503, "analytics_not_configured", "The numbers of the website need PostHog.")
		case errors.Is(err, posthogquery.ErrInvalid):
			writeError(w, r, 400, "invalid_request", "Use days=7, 30 or 90.")
		case errors.Is(err, posthogquery.ErrKeyRefused):
			writeError(w, r, 503, "analytics_key_refused", "PostHog refused the personal API key. Enter another one under Settings, Server.", err)
		case errors.Is(err, posthogquery.ErrProvider):
			writeError(w, r, 503, "analytics_unavailable", "PostHog did not answer. Try again in a minute.", err)
		default:
			writeError(w, r, 503, "analytics_read_failed", "The numbers could not be read from the server's database. Try again in a minute.", err)
		}
	})
}
