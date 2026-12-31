// Package resourceusage projects accepted transport measurements for workspace
// users. It never debits quota or stores payloads, targets, or credentials.
package resourceusage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/posthogcapture"
	"github.com/pinksaucepasta/paperboat/server/internal/productusage"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/paging"
)

const MaxWindow = config.ResourceBandwidthWindow
const MaxResources = 200
const MaxPaths = 32

var ErrInvalid = errors.New("invalid usage window or filter")

type Query struct {
	ActorAccountID                          string
	Start, End                              time.Time
	ResourceID, ResourceKind, Mode, Hosting string
	RouteID, MachineID                      *string
	Limit, Offset, PathLimit, PathOffset    int
}
type Bytes struct {
	Upload   int64 `json:"upload_bytes"`
	Download int64 `json:"download_bytes"`
}
type Path struct {
	Mode     string `json:"mode"`
	Hosting  string `json:"hosting"`
	NodeID   string `json:"node_id"`
	NodeName string `json:"node_name"`
	Bytes
}
type Resource struct {
	Kind        string `json:"resource_kind"`
	ID          string `json:"resource_id"`
	RouteID     string `json:"resource_route_id,omitempty"`
	Name        string `json:"resource_name"`
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	Bytes
	Paths          []Path            `json:"paths"`
	PathPagination paging.Pagination `json:"path_pagination"`
}
type PathTotal struct {
	Mode    string `json:"mode"`
	Hosting string `json:"hosting"`
	Bytes
}
type Totals struct {
	Bytes
	ByPath []PathTotal `json:"by_path"`
}
type Point struct {
	Start time.Time `json:"start"`
	Totals
}
type Coverage struct {
	Edge   bool   `json:"edge"`
	Native bool   `json:"native"`
	Note   string `json:"note"`
}
type Result struct {
	Start      time.Time         `json:"start"`
	End        time.Time         `json:"end"`
	UpdatedAt  time.Time         `json:"updated_at"`
	Coverage   Coverage          `json:"coverage"`
	Totals     Totals            `json:"totals"`
	Resources  []Resource        `json:"items"`
	Series     []Point           `json:"series"`
	Pagination paging.Pagination `json:"pagination"`
	Total      int               `json:"total"`
}

// BandwidthDebiter charges hosted relay bytes to the workspace's pool (the same allowance as edge traffic) inside the transaction that
// records them; billing.WorkspaceService is the owner.
type BandwidthDebiter interface {
	DebitWorkspaceBandwidthTx(ctx context.Context, tx *db.Tx, workspaceID string, bytes int64, at time.Time) (granted int64, exhausted bool, err error)
}

type Service struct {
	Store *db.DB
	Now   func() time.Time
	// Debiter is optional: without it native usage is history only.
	Debiter BandwidthDebiter
	// Analytics is optional (nil: off): first uses of a feature go to product analytics.
	Analytics *posthogcapture.Client
	// Uses counts the same in the server's own database.
	Uses *productusage.Recorder
}

func New(store *db.DB) *Service { return &Service{Store: store} }
func (q Query) Validate(now time.Time) error {
	if len(q.ActorAccountID) > 256 || strings.TrimSpace(q.ActorAccountID) != q.ActorAccountID || !utf8.ValidString(q.ActorAccountID) {
		return ErrInvalid
	}
	if q.Start.IsZero() || !q.End.After(q.Start) || q.End.Sub(q.Start) > MaxWindow || q.End.After(now.Add(time.Minute)) || len(q.ResourceID) > 256 {
		return ErrInvalid
	}
	if q.Limit < 0 || q.Limit > MaxResources || q.Offset < 0 || q.Offset > 2147483647 || q.PathLimit < 0 || q.PathLimit > MaxPaths || q.PathOffset < 0 || q.PathOffset > 2147483647 {
		return ErrInvalid
	}
	for _, v := range []string{q.ResourceID, q.ResourceKind} {
		if len(v) > 256 || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			return ErrInvalid
		}
	}
	for _, v := range []*string{q.RouteID, q.MachineID} {
		if v != nil && (len(*v) > 256 || !utf8.ValidString(*v) || strings.ContainsRune(*v, 0)) {
			return ErrInvalid
		}
	}
	switch q.Mode {
	case "", "direct", "relay", "edge":
	default:
		return ErrInvalid
	}
	switch q.Hosting {
	case "", "managed", "self_hosted", "none", "unknown":
	default:
		return ErrInvalid
	}
	return nil
}

const predicate = ` e.workspace_id=$1 AND e.interval_end>=$2 AND e.interval_end<$3 AND ($4='' OR e.resource_id=$4) AND ($5='' OR e.mode=$5) AND ($6='' OR e.hosting=$6) AND ($7='' OR e.resource_kind=$7) AND (NOT $8::boolean OR e.resource_route_id=$9) AND (NOT $10::boolean OR e.machine_id=$11) AND ($12='' OR e.actor_account_id=$12) `

func (s *Service) Get(ctx context.Context, account string, scope workspace.Scope, q Query) (Result, error) {
	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	out := Result{Start: q.Start.UTC(), End: q.End.UTC(), Resources: []Resource{}, Series: []Point{}, Coverage: Coverage{Edge: true, Native: true, Note: "History covers the past 90 days. Native traffic appears after a machine is updated; some earlier traffic may be missing. Traffic is grouped by the time each report ended."}}
	if q.ActorAccountID != "" {
		out.Coverage.Note += " Member totals include only traffic with a retained actor."
	}
	if err := q.Validate(now); err != nil {
		return out, err
	}
	ws := "personal:" + account
	if scope.TeamID != "" {
		ws = "team:" + scope.TeamID
	}
	if q.Limit == 0 {
		q.Limit = 50
	}
	if q.PathLimit == 0 {
		q.PathLimit = MaxPaths
	}
	route, machine := "", ""
	if q.RouteID != nil {
		route = *q.RouteID
	}
	if q.MachineID != nil {
		machine = *q.MachineID
	}
	args := []any{ws, q.Start, q.End, q.ResourceID, q.Mode, q.Hosting, q.ResourceKind, q.RouteID != nil, route, q.MachineID != nil, machine, q.ActorAccountID}
	start := out
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		out = start
		if err := workspace.ValidateTx(ctx, tx, account, scope); err != nil {
			return err
		}
		if scope.TeamID != "" {
			// Other members see their own traffic: the rest names machines and services they may not reach.
			if all, err := teams.SeesUsageTx(ctx, tx, account, scope.TeamID); err != nil {
				return err
			} else if !all {
				args[len(args)-1] = account
				if q.ActorAccountID != "" && q.ActorAccountID != account {
					return workspace.ErrForbidden
				}
				out.Coverage.Note += " Only your own traffic is shown; owners, admins and billing managers see the whole team's."
			}
		}
		var reported, expected int64
		var unrecorded, expired, rejected int64
		var incomplete bool
		if err := tx.QueryRow(ctx, `SELECT count(status.machine_id),count(machine.id),
 coalesce(sum(status.unrecorded_bytes),0)::bigint,
 coalesce(sum(status.expired_bytes),0)::bigint,
 coalesce(sum(status.rejected_reports),0)::bigint,
 coalesce(bool_or(status.recording_incomplete),false)
 FROM user_machines machine LEFT JOIN native_usage_reporting_status status
 ON status.machine_id=machine.id AND status.installation_generation=machine.installation_generation
 AND status.workspace_id=$1
 WHERE coalesce('team:'||machine.owner_team_id,'personal:'||machine.user_id)=$1
 AND machine.deleted_at IS NULL AND machine.revoked_at IS NULL`, ws).Scan(&reported, &expected, &unrecorded, &expired, &rejected, &incomplete); err != nil {
			return err
		}
		out.Coverage.Edge = !q.Start.Before(now.Add(-MaxWindow))
		out.Coverage.Native = !q.Start.Before(now.Add(-MaxWindow)) && unrecorded == 0 && expired == 0 && rejected == 0 && !incomplete
		if !out.Coverage.Native {
			out.Coverage.Note += fmt.Sprintf(" Reporting %d of %d machines; %d bytes were not recorded and %d bytes expired before reporting.", reported, expected, unrecorded, expired)
			if incomplete {
				out.Coverage.Note += " Recording was interrupted; some traffic may be missing."
			}
			if rejected > 0 {
				out.Coverage.Note += " Some traffic reports could not be accepted."
			}
		}

		var stamp sql.NullTime
		if err := tx.QueryRow(ctx, `SELECT greatest((SELECT max(last_seen) FROM native_usage_reporting_status WHERE workspace_id=$1),(SELECT max(b.last_end) FROM bandwidth_hourly b JOIN bandwidth_paths p ON p.id=b.path_id AND p.workspace_id=$1
 WHERE b.workspace_hash=hashtextextended($1,0) AND b.is_day AND b.bucket_start=(SELECT max(bucket_start) FROM bandwidth_hourly WHERE workspace_hash=hashtextextended($1,0) AND is_day)))`, ws).Scan(&stamp); err != nil {
			return err
		}
		if stamp.Valid {
			out.UpdatedAt = stamp.Time.UTC()
		}
		// Planned for this window and workspace: the plan for any of them, which PostgreSQL may choose from the sixth use on,
		// took over 8 s where this one takes 0.2 s (TestLargeHistoryFullPageAnswersWithinTheConsoleDeadlinePostgres). Only here:
		// the other statements keep their plan.
		if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode=force_custom_plan`); err != nil {
			return err
		}
		bucket := "hour"
		if out.End.Sub(out.Start) > 48*time.Hour {
			bucket = "day"
		}
		// Read the window once, page its resources by key, then sum bytes and paths for the page's resources only. Never group
		// every path of the window with its names and then regroup it per resource, and never re-read the events per resource:
		// a workspace with 46,000 resources took 2.3 s (78,000 wide path rows, then 46,000 resources, sorted) for a page of 200.
		detailArgs := append(append([]any{}, args...), q.Limit, q.Offset, q.PathLimit, q.PathOffset, bucket)
		rows, err := tx.Query(ctx, detailQuery, detailArgs...)
		if err != nil {
			return err
		}
		var total int64
		indexes := map[string]int{}
		for rows.Next() {
			var r Resource
			var totalPaths int64
			var mode, hosting, node, name sql.NullString
			var upload, download sql.NullInt64
			var found bool
			var sums []byte
			if err := rows.Scan(&sums, &found, &r.Kind, &r.ID, &r.RouteID, &r.Name, &r.MachineID, &r.MachineName, &r.Upload, &r.Download, &totalPaths, &mode, &hosting, &node, &name, &upload, &download, &total); err != nil {
				rows.Close()
				return err
			}
			if sums != nil {
				if err := addSums(sums, &out); err != nil {
					rows.Close()
					return err
				}
			}
			if !found {
				continue
			}
			// Legacy unmatched route rows stored route_<uuid> in resource_name; never expose a route id.
			if r.Kind == "route" {
				r.Name = ""
			}
			key := r.Kind + "\x00" + r.ID + "\x00" + r.RouteID + "\x00" + r.MachineID
			index, ok := indexes[key]
			if !ok {
				index = len(out.Resources)
				indexes[key] = index
				r.Paths = []Path{}
				r.PathPagination = *paging.Offsets(q.PathLimit, q.PathOffset, q.PathLimit, int(totalPaths))
				out.Resources = append(out.Resources, r)
			}
			if mode.Valid {
				out.Resources[index].Paths = append(out.Resources[index].Paths, Path{Mode: mode.String, Hosting: hosting.String, NodeID: node.String, NodeName: name.String, Bytes: Bytes{Upload: upload.Int64, Download: download.Int64}})
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		out.Pagination, out.Total = *paging.Offsets(q.Limit, q.Offset, q.Limit, int(total)), int(total)
		return nil
	})
	return out, err
}

// detailQuery sums the window and pages its resources and their paths: args are the 12 filters of predicate, then limit, offset, path
// limit, path offset and the bucket of the series. The first row carries the sums (addSums), also when the page has no resource. The window is read once (src); every later step works on that result, and bytes, names and paths are summed
// for the page's resources only (TestUsageDetailQueryReadsTheWindowOncePostgres).
var detailQuery = `WITH src AS MATERIALIZED (
          SELECT resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,resource_name,machine_name,node_name,upload_bytes,download_bytes,interval_end
          FROM (` + usageSource + `) e WHERE ` + predicate + `
        ), measurements AS ( -- per bucket and path first: grouping sets sort their input, and sorting every row spills to disk
          SELECT date_trunc($17,interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' bucket,mode,hosting,sum(upload_bytes) upload,sum(download_bytes) download FROM src GROUP BY 1,2,3
        ), sums AS (
          SELECT json_agg(s ORDER BY bucket NULLS FIRST,mode NULLS FIRST,hosting NULLS FIRST) sums FROM (
            SELECT bucket,mode,hosting,coalesce(sum(upload),0)::bigint upload,coalesce(sum(download),0)::bigint download,grouping(bucket) all_time,grouping(mode,hosting) all_paths
            FROM measurements GROUP BY GROUPING SETS ((),(mode,hosting),(bucket),(bucket,mode,hosting))) s
        ), keys AS (
          SELECT resource_kind,resource_id,resource_route_id,machine_id FROM src GROUP BY resource_kind,resource_id,resource_route_id,machine_id
        ), page AS (
          SELECT * FROM keys ORDER BY resource_kind,resource_id,resource_route_id,machine_id LIMIT $13 OFFSET $14
        ), paths AS (
          SELECT e.resource_kind,e.resource_id,e.resource_route_id,e.machine_id,e.mode,e.hosting,e.node_id,max(e.resource_name) resource_name,max(e.machine_name) machine_name,max(e.node_name) node_name,sum(e.upload_bytes) upload,sum(e.download_bytes) download
          FROM src e JOIN page USING (resource_kind,resource_id,resource_route_id,machine_id)
          GROUP BY e.resource_kind,e.resource_id,e.resource_route_id,e.machine_id,e.mode,e.hosting,e.node_id
        ), selected AS (
          SELECT resource_kind,resource_id,resource_route_id,machine_id,max(resource_name) resource_name,max(machine_name) machine_name,sum(upload)::bigint upload,sum(download)::bigint download,count(*) total
          FROM paths GROUP BY resource_kind,resource_id,resource_route_id,machine_id
        ), ranked AS (
          SELECT paths.*,row_number() OVER (PARTITION BY resource_kind,resource_id,resource_route_id,machine_id ORDER BY mode,hosting,node_id) position
          FROM paths
        ) SELECT CASE WHEN row_number() OVER (ORDER BY r.resource_kind,r.resource_id,r.resource_route_id,r.machine_id,p.mode,p.hosting,p.node_id)=1 THEN sums.sums END,r.resource_kind IS NOT NULL,
          coalesce(r.resource_kind,''),coalesce(r.resource_id,''),coalesce(r.resource_route_id,''),coalesce(r.resource_name,''),coalesce(r.machine_id,''),coalesce(r.machine_name,''),coalesce(r.upload,0),coalesce(r.download,0),coalesce(r.total,0),
          p.mode,p.hosting,p.node_id,p.node_name,p.upload::bigint,p.download::bigint,(SELECT count(*) FROM keys)
        FROM sums LEFT JOIN selected r ON true LEFT JOIN ranked p ON p.resource_kind=r.resource_kind AND p.resource_id=r.resource_id AND p.resource_route_id=r.resource_route_id AND p.machine_id=r.machine_id
          AND p.position>$16::bigint AND p.position<=$16::bigint+$15::bigint
        ORDER BY r.resource_kind,r.resource_id,r.resource_route_id,r.machine_id,p.mode,p.hosting,p.node_id`

// Whole UTC days inside the window come from day rows of bandwidth_hourly, the remaining whole UTC hours from its hour rows;
// a trigger keeps both current in the transaction that writes each usage report (pre-aggregated on write, as Stripe metering
// and Cloudflare analytics do). Only the partial hours at the window's edges, at most two hours of rows, come from the reports
// themselves, so a window that does not start or end on the hour is exact. Reports are kept for ResourceBandwidthExactWindow;
// a partial hour before that is its whole hour row, placed by its last report (last_end). Bucket rows report their start as
// interval_end, which every reader groups by. The hashes find a workspace's rows; its id on the path decides.
const usageFirstHour = `(date_trunc('hour',($2::timestamptz-interval '1 microsecond') AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'+interval '1 hour')`
const usageLastHour = `(date_trunc('hour',$3::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')`

// Day rows only when the series is by day (aggregateUsage: windows over 48 hours); a shorter window reads hour rows only.
const usageDaySeries = `$3::timestamptz-$2::timestamptz>interval '48 hours'`
const usageFirstDay = `(CASE WHEN ` + usageDaySeries + ` THEN date_trunc('day',($2::timestamptz-interval '1 microsecond') AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'+interval '1 day' ELSE 'infinity'::timestamptz END)`
const usageLastDay = `(CASE WHEN ` + usageDaySeries + ` THEN date_trunc('day',$3::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' ELSE 'infinity'::timestamptz END)`
const usagePathColumns = `SELECT p.workspace_id,p.resource_kind,p.resource_id,p.resource_route_id,p.machine_id,p.mode,p.hosting,p.node_id,p.actor_account_id,p.resource_name,p.machine_name,p.node_name,b.upload_bytes,b.download_bytes,`
const usagePathJoin = ` b JOIN paperboat.bandwidth_paths p ON p.id=b.path_id AND p.workspace_id=$1 WHERE b.workspace_hash=hashtextextended($1,0) AND `
const usageBucketColumns = usagePathColumns + `b.bucket_start interval_end FROM paperboat.bandwidth_hourly` + usagePathJoin

var usageOldEdgeColumns = usagePathColumns + `b.last_end interval_end FROM paperboat.bandwidth_hourly` + usagePathJoin + `NOT b.is_day AND b.bucket_start<` + usageExactSince + ` AND b.last_end<$3 AND `
var usageRawColumns = usagePathColumns + `b.interval_end FROM paperboat.bandwidth_reports` + usagePathJoin + `b.bucket_start>=` + usageExactSince + ` AND `

// The hours whose reports are certainly all kept: retention keeps them an hour longer than this.
var usageExactSince = fmt.Sprintf(`(now()-interval '%d hours')`, int(config.ResourceBandwidthExactWindow.Hours()))
var usageSource = usageBucketColumns + `b.is_day AND b.bucket_start>=` + usageFirstDay + ` AND b.bucket_start<` + usageLastDay + `
 UNION ALL ` + usageBucketColumns + `NOT b.is_day AND b.bucket_start>=` + usageFirstHour + ` AND b.bucket_start<least(` + usageFirstDay + `,` + usageLastHour + `)
 UNION ALL ` + usageBucketColumns + `NOT b.is_day AND b.bucket_start>=greatest(` + usageLastDay + `,` + usageFirstDay + `,` + usageFirstHour + `) AND b.bucket_start<` + usageLastHour + `
 UNION ALL ` + usageOldEdgeColumns + `b.bucket_start=` + usageFirstHour + `-interval '1 hour' AND b.last_end>=$2
 UNION ALL ` + usageOldEdgeColumns + `b.bucket_start=` + usageLastHour + ` AND ` + usageLastHour + `>=` + usageFirstHour + `
 UNION ALL ` + usageRawColumns + `b.bucket_start=` + usageFirstHour + `-interval '1 hour' AND b.interval_end>=$2 AND b.interval_end<least(` + usageFirstHour + `,$3::timestamptz)
 UNION ALL ` + usageRawColumns + `b.bucket_start=` + usageLastHour + ` AND b.interval_end>=greatest(` + usageFirstHour + `,` + usageLastHour + `) AND b.interval_end<$3`
