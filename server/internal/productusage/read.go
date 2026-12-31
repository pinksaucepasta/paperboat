package productusage

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/posthogquery"
)

const (
	cacheTTL    = 5 * time.Minute
	onlineTTL   = 30 * time.Second
	readTimeout = 20 * time.Second
)

// Reader answers the Analytics page from the counters, with the numbers posthogquery.Service has. A period is as long as there,
// but starts and ends with a whole hour. Deleted accounts are in no number.
type Reader struct {
	store *db.DB
	now   func() time.Time
	cache posthogquery.Cache
}

func NewReader(store *db.DB) *Reader { return &Reader{store: store, now: time.Now} }

// Site has no source: the website sends its visits to PostHog only.
func (r *Reader) Site(context.Context, int) (posthogquery.Site, error) {
	return posthogquery.Site{}, posthogquery.ErrNotConfigured
}

func (r *Reader) Console(ctx context.Context, days int) (posthogquery.Console, error) {
	days, err := posthogquery.CheckDays(days)
	if err != nil {
		return posthogquery.Console{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	value, err := r.cache.Get("console/"+strconv.Itoa(days), cacheTTL, r.now, func() (any, error) { return r.read(ctx, days) })
	if err != nil {
		return posthogquery.Console{}, fmt.Errorf("read the usage counters: %w", err)
	}
	out := value.(posthogquery.Console)
	online, err := r.cache.Get("online", onlineTTL, r.now, func() (any, error) {
		var n int64
		since := r.now().UTC().Add(-5 * time.Minute)
		err := r.store.Pool().QueryRow(ctx, `SELECT count(DISTINCT account_id) FROM paperboat.product_usage_days WHERE feature='`+Console+`' AND day>=$1::date AND seen_at>=$2`,
			since.Format(time.DateOnly), since).Scan(&n)
		return n, err
	})
	if err != nil {
		return posthogquery.Console{}, fmt.Errorf("read who is online: %w", err)
	}
	out.Online = online.(int64)
	return out, nil
}

// within is the condition for a row that was used between two full hours at least a day apart.
func within(from, to time.Time) string {
	return fmt.Sprintf(`((day>'%[1]s' OR day='%[1]s' AND hours>>%[2]d<>0) AND (day<'%[3]s' OR day='%[3]s' AND hours&%[4]d<>0))`,
		from.Format(time.DateOnly), from.Hour(), to.Format(time.DateOnly), 1<<to.Hour()-1)
}

func (r *Reader) read(ctx context.Context, days int) (out posthogquery.Console, err error) {
	now := r.now().UTC()
	end := now.Truncate(time.Hour).Add(time.Hour)
	ago := func(days int) time.Time { return end.AddDate(0, 0, -days) }
	period, before := within(ago(days), end), within(ago(2*days), ago(days))
	since := func(t time.Time) string { return ` AND day>='` + t.Format(time.DateOnly) + `'` }
	const rows = ` FROM product_usage_days WHERE feature=`

	err = r.store.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = posthogquery.Console{ObservedAt: now, Days: days}
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE d),count(*) FILTER (WHERE pd),count(*) FILTER (WHERE w),count(*) FILTER (WHERE pw),count(*) FILTER (WHERE p) FROM (
 SELECT bool_or(`+within(ago(1), end)+`) d,bool_or(`+within(ago(2), ago(1))+`) pd,bool_or(`+within(ago(7), end)+`) w,bool_or(`+within(ago(14), ago(7))+`) pw,bool_or(`+period+`) p`+
			rows+`'`+active+`'`+since(ago(max(14, days)))+` GROUP BY account_id) a`).Scan(
			&out.DailyActive.Value, &out.DailyActive.Previous, &out.WeeklyActive.Value, &out.WeeklyActive.Previous, &out.ActiveAccounts); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(DISTINCT account_id) FILTER (WHERE `+period+`),count(DISTINCT account_id) FILTER (WHERE `+before+`)`+
			rows+`'`+paid+`'`+since(ago(2*days))).Scan(&out.Paid.Value, &out.Paid.Previous); err != nil {
			return err
		}
		perDay, err := collect[posthogquery.ActiveDay](ctx, tx, `SELECT day::text,count(*) FILTER (WHERE feature='`+active+`'),count(*) FILTER (WHERE feature='`+paid+`')
 FROM product_usage_days WHERE feature IN ('`+active+`','`+paid+`')`+since(now.AddDate(0, 0, 1-days))+` GROUP BY day`)
		if err != nil {
			return err
		}
		out.Daily = posthogquery.EveryActiveDay(now, days, perDay)
		if out.Weekly, err = collect[posthogquery.Count](ctx, tx, `SELECT date_trunc('week',day::timestamp)::date::text,count(DISTINCT account_id)`+rows+`'`+active+`'
 AND day>=date_trunc('week','`+now.AddDate(0, 0, -days).Format(time.DateOnly)+`'::timestamp)::date GROUP BY 1 ORDER BY 1`); err != nil {
			return err
		}
		if out.Adoption, err = collect[posthogquery.Count](ctx, tx, `SELECT feature,count(DISTINCT account_id)`+rows+`ANY($1) AND `+period+since(ago(days))+` GROUP BY 1 ORDER BY 2 DESC,1`,
			posthogquery.AdoptionFeatures); err != nil {
			return err
		}
		var signups, machines, used int64
		if err := tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE m),count(*) FILTER (WHERE m AND f) FROM (
 SELECT EXISTS(SELECT 1`+rows+`'`+machine+`' AND account_id=u.id) m,EXISTS(SELECT 1`+rows+`ANY($2) AND account_id=u.id) f
 FROM users u WHERE created_at>=$1 AND status NOT IN ('deleted','waiting')) a`, now.AddDate(0, 0, -days), posthogquery.ActivationFeatures).Scan(&signups, &machines, &used); err != nil {
			return err
		}
		out.Funnel = posthogquery.Funnel(signups, machines, used)
		return tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE recent),count(*) FILTER (WHERE recent AND stayed),count(*) FILTER (WHERE NOT recent),count(*) FILTER (WHERE NOT recent AND stayed) FROM (
 SELECT u.created_at>=$1 AS recent,EXISTS(SELECT 1 FROM product_usage_days d WHERE d.feature='`+active+`' AND d.account_id=u.id
  AND (d.day>w.at::date OR d.day=w.at::date AND d.hours>>extract(hour FROM w.at)::int<>0)) AS stayed
 FROM users u CROSS JOIN LATERAL (SELECT u.created_at AT TIME ZONE 'UTC'+interval '7 days' AS at) w
 WHERE u.created_at>=$2 AND u.created_at<=$3 AND u.status NOT IN ('deleted','waiting')) a`, now.AddDate(0, 0, -days), now.AddDate(0, 0, -2*days), now.AddDate(0, 0, -7)).Scan(
			&out.Retention.Size, &out.Retention.Retained, &out.Retention.PreviousSize, &out.Retention.PreviousRetained)
	})
	return out, err
}

func collect[T any](ctx context.Context, tx *db.Tx, sql string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[T])
}
