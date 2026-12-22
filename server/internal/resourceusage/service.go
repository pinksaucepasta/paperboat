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
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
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
type Pagination struct {
	Limit      int   `json:"limit"`
	Offset     int   `json:"offset"`
	Total      int64 `json:"total"`
	NextOffset *int  `json:"next_offset"`
}

func page(limit, offset int, total int64) Pagination {
	p := Pagination{Limit: limit, Offset: offset, Total: total}
	if int64(offset)+int64(limit) < total {
		n := offset + limit
		p.NextOffset = &n
	}
	return p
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
	Paths          []Path     `json:"paths"`
	PathPagination Pagination `json:"path_pagination"`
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
	Start      time.Time  `json:"start"`
	End        time.Time  `json:"end"`
	UpdatedAt  time.Time  `json:"updated_at"`
	Coverage   Coverage   `json:"coverage"`
	Totals     Totals     `json:"totals"`
	Resources  []Resource `json:"resources"`
	Series     []Point    `json:"series"`
	Pagination Pagination `json:"pagination"`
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
		out.Coverage.Native = !q.Start.Before(now.Add(-MaxWindow)) && reported > 0 && reported >= expected && unrecorded == 0 && expired == 0 && rejected == 0 && !incomplete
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
		if err := tx.QueryRow(ctx, `SELECT greatest((SELECT max(last_seen) FROM native_usage_reporting_status WHERE workspace_id=$1),(SELECT max(interval_end) FROM resource_bandwidth_events e WHERE workspace_id=$1))`, ws).Scan(&stamp); err != nil {
			return err
		}
		if stamp.Valid {
			out.UpdatedAt = stamp.Time.UTC()
		}
		// Read the window once, sum it into the totals and the series, page its resources by key, then sum bytes and paths for the
		// page's resources only. Never group every path of the window with its names and then regroup it per resource, and never
		// re-read the events per resource: a workspace with 46,000 resources took 2.3 s (78,000 wide path rows, then 46,000
		// resources, sorted) for a page of 200.
		bucket := "hour"
		if out.End.Sub(out.Start) > 48*time.Hour {
			bucket = "day"
		}
		rows, err := tx.Query(ctx, usageQuery, append(append([]any{}, args...), q.Limit, q.Offset, q.PathLimit, q.PathOffset, bucket)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		var total int64
		sums := usageSums{out: &out, points: map[time.Time]int{}}
		out.Totals.ByPath = []PathTotal{}
		indexes := map[string]int{}
		for rows.Next() {
			var sum usageSum
			var kind, id, routeID, resourceName, machineID, machineName, mode, hosting, node, name sql.NullString
			var resourceUpload, resourceDownload, totalPaths, upload, download sql.NullInt64
			if err := rows.Scan(&total, &sum.bucket, &sum.mode, &sum.hosting, &sum.upload, &sum.download, &sum.allTime, &sum.allPaths,
				&kind, &id, &routeID, &resourceName, &machineID, &machineName, &resourceUpload, &resourceDownload, &totalPaths, &mode, &hosting, &node, &name, &upload, &download); err != nil {
				return err
			}
			if !kind.Valid {
				sums.add(sum)
				continue
			}
			key := kind.String + "\x00" + id.String + "\x00" + routeID.String + "\x00" + machineID.String
			index, ok := indexes[key]
			if !ok {
				index = len(out.Resources)
				indexes[key] = index
				out.Resources = append(out.Resources, Resource{Kind: kind.String, ID: id.String, RouteID: routeID.String, Name: resourceName.String, MachineID: machineID.String, MachineName: machineName.String,
					Bytes: Bytes{Upload: resourceUpload.Int64, Download: resourceDownload.Int64}, Paths: []Path{}, PathPagination: page(q.PathLimit, q.PathOffset, totalPaths.Int64)})
			}
			if mode.Valid {
				out.Resources[index].Paths = append(out.Resources[index].Paths, Path{Mode: mode.String, Hosting: hosting.String, NodeID: node.String, NodeName: name.String, Bytes: Bytes{Upload: upload.Int64, Download: download.Int64}})
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		out.Pagination = page(q.Limit, q.Offset, total)
		return nil
	})
	return out, err
}

// usageQuery answers the whole usage page: the window's sums (rows without a resource, first) and then the page's resources with
// their paths; every row carries the number of resources. args are the 12 filters of predicate, then limit, offset, path limit,
// path offset and the series' step. The window is read once (src); every later step works on that result, and bytes, names and
// paths are summed for the page's resources only (TestUsageQueryReadsTheWindowOncePostgres). Sums go per bucket and path first:
// grouping sets sort their input, and sorting every event spills to disk.
const usageQuery = `WITH src AS MATERIALIZED (
          SELECT resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,resource_name,machine_name,node_name,upload_bytes,download_bytes,interval_end
          FROM (` + usageSource + `) e WHERE ` + predicate + `
        ), measurements AS (
          SELECT date_trunc($17,interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' bucket,mode,hosting,sum(upload_bytes) upload_bytes,sum(download_bytes) download_bytes
          FROM src GROUP BY 1,2,3
        ), sums AS (
          SELECT bucket,mode,hosting,coalesce(sum(upload_bytes),0)::bigint upload,coalesce(sum(download_bytes),0)::bigint download,grouping(bucket)=1 all_time,grouping(mode,hosting)<>0 all_paths
          FROM measurements GROUP BY GROUPING SETS ((),(mode,hosting),(bucket),(bucket,mode,hosting))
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
        ), detail AS (
          SELECT r.resource_kind,r.resource_id,r.resource_route_id,r.resource_name,r.machine_id,r.machine_name,r.upload,r.download,r.total,p.mode,p.hosting,p.node_id,p.node_name,p.upload::bigint path_upload,p.download::bigint path_download
          FROM selected r LEFT JOIN ranked p ON p.resource_kind=r.resource_kind AND p.resource_id=r.resource_id AND p.resource_route_id=r.resource_route_id AND p.machine_id=r.machine_id
            AND p.position>$16::bigint AND p.position<=$16::bigint+$15::bigint
        ) SELECT (SELECT count(*) FROM keys),s.*,d.* FROM sums s FULL JOIN detail d ON false
        ORDER BY d.resource_kind NULLS FIRST,d.resource_id,d.resource_route_id,d.machine_id,d.mode,d.hosting,d.node_id,s.bucket NULLS FIRST,s.mode NULLS FIRST,s.hosting NULLS FIRST`

// Whole UTC days inside the window come from day rows of resource_bandwidth_hourly, the remaining whole UTC hours from its
// hour rows; a trigger keeps both current in the transaction that writes each usage report (pre-aggregated on write, as
// Stripe metering and Cloudflare analytics do). Only the partial hours at the window's edges, at most two hours of rows,
// come from the raw events, so a window that does not start or end on the hour sums exactly what it did before. Bucket rows
// report their start as interval_end, which every reader groups by: hour and day series boundaries are unchanged.
const usageFirstHour = `(date_trunc('hour',($2::timestamptz-interval '1 microsecond') AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'+interval '1 hour')`
const usageLastHour = `(date_trunc('hour',$3::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')`

// Day rows only when the series is by day (windows over 48 hours); a shorter window reads hour rows only.
const usageDaySeries = `$3::timestamptz-$2::timestamptz>interval '48 hours'`
const usageFirstDay = `(CASE WHEN ` + usageDaySeries + ` THEN date_trunc('day',($2::timestamptz-interval '1 microsecond') AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'+interval '1 day' ELSE 'infinity'::timestamptz END)`
const usageLastDay = `(CASE WHEN ` + usageDaySeries + ` THEN date_trunc('day',$3::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' ELSE 'infinity'::timestamptz END)`
const usageBucketColumns = `SELECT workspace_id,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,nullif(actor_account_id,'') actor_account_id,resource_name,machine_name,node_name,upload_bytes,download_bytes,bucket_start interval_end FROM paperboat.resource_bandwidth_hourly WHERE workspace_id=$1 AND `
const usageRawColumns = `SELECT workspace_id,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id,resource_name,machine_name,node_name,upload_bytes,download_bytes,interval_end FROM paperboat.resource_bandwidth_events WHERE workspace_id=$1 AND `
const usageSource = usageBucketColumns + `span='day' AND bucket_start>=` + usageFirstDay + ` AND bucket_start<` + usageLastDay + `
 UNION ALL ` + usageBucketColumns + `span='hour' AND bucket_start>=` + usageFirstHour + ` AND bucket_start<least(` + usageFirstDay + `,` + usageLastHour + `)
 UNION ALL ` + usageBucketColumns + `span='hour' AND bucket_start>=greatest(` + usageLastDay + `,` + usageFirstDay + `,` + usageFirstHour + `) AND bucket_start<` + usageLastHour + `
 UNION ALL ` + usageRawColumns + `interval_end>=$2 AND interval_end<least(` + usageFirstHour + `,$3::timestamptz)
 UNION ALL ` + usageRawColumns + `interval_end>=greatest(` + usageFirstHour + `,` + usageLastHour + `) AND interval_end<$3`
