// Package flowlog is the network flow log (L11 part B): the native streams hosts admitted
// or refused and the server's own refusals. read.go is the read API (DESIGN B5).
package flowlog

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/logdays"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
)

// ErrInvalid and ErrExportNeedsTeam are the activity log's: both views share one Logs place and its errors.
var (
	ErrInvalid         = activity.ErrInvalid
	ErrExportNeedsTeam = activity.ErrExportNeedsTeam
	// ErrPlanRequired means the workspace's plan keeps no flow logs (its Business.FlowRetention* is 0).
	ErrPlanRequired = errors.New("network flow logs are not part of this workspace's plan")
)

const MaxLimit = 200

// Consumers is the closed set of flow_events.consumer, for ingest and the read filter: every logged peer consumer
// (peerconsumer.HealthProbe and TerminalDetails are not logged), the flow log's own two and "unknown". Migration
// 1190's CHECK holds the same set
// (TestPostgresFlowsConsumersMatchCheck).
var Consumers = []string{peerconsumer.Terminal, peerconsumer.Exec, peerconsumer.SSH, peerconsumer.FileTransfer, peerconsumer.PrivateTCP, peerconsumer.PrivateUDP,
	peerconsumer.Inspector, peerconsumer.Recording, peerconsumer.ConfigCompare, nativeflow.ExitNode, nativeflow.Files, "unknown"}

// Query filters the flow log. Every filter is optional; Since/Until bound started_at.
type Query struct {
	Cursor, MachineID, SrcAccountID, Consumer, Outcome string
	Since, Until                                       time.Time
	Limit                                              int
}

func (q Query) Validate() error {
	if q.Limit < 0 || q.Limit > MaxLimit || len(q.Cursor) > 512 || len(q.MachineID) > 128 || len(q.SrcAccountID) > 128 {
		return ErrInvalid
	}
	if q.Consumer != "" && !contains(Consumers, q.Consumer) {
		return ErrInvalid
	}
	if q.Outcome != "" && q.Outcome != "allowed" && q.Outcome != "denied" {
		return ErrInvalid
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && q.Until.Before(q.Since) {
		return ErrInvalid
	}
	return nil
}

func contains(set []string, v string) bool {
	for _, s := range set {
		if s == v {
			return true
		}
	}
	return false
}

type Source struct {
	AccountID   string `json:"account_id"`
	Email       string `json:"email"`
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
}
type Destination struct {
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	Target      string `json:"target"`
}
type Path struct {
	Mode   string `json:"mode"`
	NodeID string `json:"node_id"`
	// NodeName is what the workspace calls the node, else its region's name; empty when neither is known.
	NodeName string `json:"node_name"`
}

// Flow is one flow row in the documented shape (DESIGN B5), the same in the API, the export and the stream.
type Flow struct {
	ID              string      `json:"id"`
	StartedAt       time.Time   `json:"started_at"`
	LastSeen        time.Time   `json:"last_seen"`
	EndedAt         *time.Time  `json:"ended_at"`
	DurationMS      int64       `json:"duration_ms"`
	Open            bool        `json:"open"`
	Source          Source      `json:"source"`
	Destination     Destination `json:"destination"`
	Protocol        string      `json:"protocol"`
	Path            Path        `json:"path"`
	BytesUp         int64       `json:"bytes_up"`
	BytesDown       int64       `json:"bytes_down"`
	Outcome         string      `json:"outcome"`
	Reason          string      `json:"reason"`
	Count           int         `json:"count"`
	AccessSessionID string      `json:"access_session_id"`
}

// RowJSON encodes one flow as the B5 row object; the audit stream wraps it in its own envelope.
func RowJSON(f Flow) ([]byte, error) { return json.Marshal(f) }

// Columns is the flow_events select list ScanFlow reads, in its order.
const Columns = `id,started_at,last_seen,ended_at,coalesce(src_account_id,''),coalesce(src_email,''),coalesce(src_machine_id,''),coalesce(src_machine_name,''),
 dst_machine_id,dst_machine_name,coalesce(target,''),consumer,path_mode,coalesce(node_id,''),
 coalesce(paperboat.node_name_v1(node_id,CASE WHEN workspace_id LIKE 'team:%' THEN 'team' ELSE 'account' END,split_part(workspace_id,':',2)),
  (SELECT r.display_name FROM control_tunnel_nodes n JOIN operator_regions r ON r.id=n.region WHERE n.id=node_id),''),bytes_up,bytes_down,outcome,coalesce(reason,''),count,
 coalesce(access_session_id,''),ended_at IS NULL AND final_sequence IS NULL`

// ScanFlow reads one row selected with Columns.
func ScanFlow(row interface{ Scan(...any) error }) (Flow, error) {
	var f Flow
	var id int64
	err := row.Scan(&id, &f.StartedAt, &f.LastSeen, &f.EndedAt, &f.Source.AccountID, &f.Source.Email, &f.Source.MachineID, &f.Source.MachineName,
		&f.Destination.MachineID, &f.Destination.MachineName, &f.Destination.Target, &f.Protocol, &f.Path.Mode, &f.Path.NodeID, &f.Path.NodeName, &f.BytesUp, &f.BytesDown,
		&f.Outcome, &f.Reason, &f.Count, &f.AccessSessionID, &f.Open)
	f.ID = strconv.FormatInt(id, 10)
	end := f.LastSeen
	if f.EndedAt != nil {
		end = *f.EndedAt
	}
	f.DurationMS = end.Sub(f.StartedAt).Milliseconds()
	return f, err
}

// Page is one page of the flow log, newest first.
type Page struct {
	paging.Page[Flow]
	RetentionDays int `json:"retention_days"`
	// Dropped counts flows not logged (host caps, the per-machine hourly cap) on the workspace's machines in the window.
	Dropped int64 `json:"dropped"`
}

// Reader serves the flow log to its readers (list and export).
type Reader struct {
	db  *db.DB
	cfg config.Business
}

func NewReader(store *db.DB, cfg config.Business) *Reader { return &Reader{db: store, cfg: cfg} }

func retention(cfg config.Business, class string) time.Duration {
	switch class {
	case "team":
		return cfg.FlowRetentionTeam
	case "pro":
		return cfg.FlowRetentionPro
	}
	return cfg.FlowRetentionFree
}

// authorizeTx is the activity log's reader check and its limit (nil: everything) with the flow retention.
// A plan whose flow retention is 0 has no flow logs: ErrPlanRequired.
func (s *Reader) authorizeTx(ctx context.Context, tx *db.Tx, account string, scope workspace.Scope) (time.Duration, *audit.Own, error) {
	reader, err := activity.AuthorizeReadTx(ctx, tx, account, scope)
	if err != nil {
		return 0, nil, err
	}
	cfg, err := logdays.Current(ctx, tx, s.cfg)
	if err != nil {
		return 0, nil, err
	}
	keep := retention(cfg, reader.Class)
	if keep <= 0 {
		return 0, nil, ErrPlanRequired
	}
	return keep, reader.Own, nil
}

// position is a cursor: the last row's (started_at, id). Rows sort by started_at DESC, id ASC (the index order).
type position struct {
	at time.Time
	id int64
}

func (p position) cursor(ws string) string {
	return paging.List{Name: "flows", Owner: ws}.Cursor(strconv.FormatInt(p.at.UnixMicro(), 10), strconv.FormatInt(p.id, 10))
}

func parseCursor(ws, value string) (position, error) {
	if value == "" {
		return position{}, nil
	}
	parts, err := paging.List{Name: "flows", Owner: ws}.Position(value, 2)
	if err != nil {
		return position{}, ErrInvalid
	}
	micros, err1 := strconv.ParseInt(parts[0], 10, 64)
	n, err2 := strconv.ParseInt(parts[1], 10, 64)
	p := position{time.UnixMicro(micros), n}
	if err1 != nil || err2 != nil || n <= 0 || p.cursor(ws) != value {
		return position{}, ErrInvalid
	}
	return p, nil
}

func optionalTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// flowsWhere picks a workspace's flows: $1 workspace, $2 retention seconds, $3 cursor started_at (NULL = first page),
// $4 cursor id, $5 machine, $6 source account, $7 consumer, $8 outcome, $9 since, $10 until, and $11 is the row limit.
// The retention cutoff is the prune rule's (coalesce(ended_at,last_seen)).
const flowsWhere = ` WHERE workspace_id=$1 AND coalesce(ended_at,last_seen)>=now()-make_interval(secs=>$2)
  AND ($3::timestamptz IS NULL OR started_at<$3 OR (started_at=$3 AND id>$4))
  AND ($5='' OR dst_machine_id=$5)
  AND ($6='' OR src_account_id=$6)
  AND ($7='' OR consumer=$7)
  AND ($8='' OR outcome=$8)
  AND ($9::timestamptz IS NULL OR started_at>=$9)
  AND ($10::timestamptz IS NULL OR started_at<$10)`

const newestFlows = ` ORDER BY started_at DESC, id ASC LIMIT $11`

const flowsSQL = `SELECT ` + Columns + ` FROM flow_events` + flowsWhere + newestFlows

// ownFlowsSQL is flowsSQL for a limited reader (audit.Own): $12 the account, $13 its own machines, $14 since when each
// is theirs. The newest of the account and of each machine come from an index each; one condition over all of them read
// the whole workspace (435 ms at a million flows).
const ownFlowsSQL = `SELECT ` + Columns + ` FROM (
 (SELECT * FROM flow_events` + flowsWhere + ` AND src_account_id=$12` + newestFlows + `)
 UNION ALL
 (SELECT f.* FROM unnest($13::text[],$14::timestamptz[]) AS mine(machine,theirs_since) CROSS JOIN LATERAL (
  SELECT * FROM flow_events` + flowsWhere + ` AND dst_machine_id=mine.machine AND started_at>=mine.theirs_since AND src_account_id IS DISTINCT FROM $12` + newestFlows + `) f)
) own` + newestFlows

// limits are own as query arguments.
func limits(own *audit.Own) (account any, machines []string, since []time.Time) {
	if own == nil {
		return nil, nil, nil
	}
	return own.Account, own.Machines, own.Since
}

// scan reads flows after p, newest first, calling emit for each until it returns false. It returns the
// position of the last row emitted.
func scan(ctx context.Context, tx *db.Tx, ws string, own *audit.Own, retention time.Duration, p position, q Query, rowLimit int, emit func(Flow) bool) (position, error) {
	var at any
	if p.id != 0 {
		at = p.at
	}
	query, args := flowsSQL, []any{ws, retention.Seconds(), at, p.id, q.MachineID, q.SrcAccountID, q.Consumer, q.Outcome, optionalTime(q.Since), optionalTime(q.Until), rowLimit}
	if own != nil {
		query, args = ownFlowsSQL, append(args, own.Account, own.Machines, own.Since)
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		f, err := ScanFlow(rows)
		if err != nil {
			return p, err
		}
		if !emit(f) {
			break
		}
		p = f.position()
	}
	return p, rows.Err()
}

// droppedSQL sums the hourly counters' dropped of the workspace (or of its one filtered machine) in the window.
// $1 workspace, $2 retention seconds, $3 machine, $4 since, $5 until; $6 to $8 are ownFlowsSQL's $12 to $14, or NULL.
const droppedSQL = `SELECT coalesce(sum(h.dropped),0)::bigint FROM flow_ingest_hours h
 WHERE h.workspace_id=$1 AND ($3='' OR h.machine_id=$3)
  AND h.hour>=date_trunc('hour',now()-make_interval(secs=>$2))
  AND ($4::timestamptz IS NULL OR h.hour>=date_trunc('hour',$4::timestamptz))
  AND ($5::timestamptz IS NULL OR h.hour<$5)
  AND ($6::text IS NULL OR h.machine_id=ANY($7::text[]) AND h.hour>=($8::timestamptz[])[array_position($7::text[],h.machine_id)])`

// List returns one page of the workspace's flows, newest first.
func (s *Reader) List(ctx context.Context, account string, scope workspace.Scope, q Query) (Page, error) {
	out := Page{Page: paging.New[Flow](nil)}
	if err := q.Validate(); err != nil {
		return out, err
	}
	after, err := parseCursor(activity.WorkspaceID(account, scope), q.Cursor)
	if err != nil {
		return out, err
	}
	limit := q.Limit
	if limit == 0 {
		limit = 50
	}
	ws := activity.WorkspaceID(account, scope)
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		out = Page{Page: paging.New[Flow](nil)}
		retention, own, err := s.authorizeTx(ctx, tx, account, scope)
		if err != nil {
			return err
		}
		out.RetentionDays = int(retention / (24 * time.Hour))
		if _, err = scan(ctx, tx, ws, own, retention, after, q, limit+1, func(f Flow) bool {
			if len(out.Items) == limit {
				out.NextCursor = out.Items[limit-1].position().cursor(ws)
				return false
			}
			out.Items = append(out.Items, f)
			return true
		}); err != nil {
			return err
		}
		limited, machines, theirs := limits(own)
		return tx.QueryRow(ctx, droppedSQL, ws, retention.Seconds(), q.MachineID, optionalTime(q.Since), optionalTime(q.Until), limited, machines, theirs).Scan(&out.Dropped)
	})
	return out, err
}

func (f Flow) position() position {
	id, _ := strconv.ParseInt(f.ID, 10, 64)
	return position{f.StartedAt, id}
}
