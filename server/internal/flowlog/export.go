package flowlog

import (
	"context"
	"encoding/csv"
	"io"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// exportPageRows is how many flows one export transaction reads.
const exportPageRows = 500

// CSVHeader is the export's column order: the documented flow shape flattened.
var CSVHeader = []string{"id", "started_at", "last_seen", "ended_at", "duration_ms", "open", "source_account_id", "source_email", "source_machine_id",
	"source_machine_name", "destination_machine_id", "destination_machine_name", "destination_target", "protocol", "path_mode", "path_node_id",
	"bytes_up", "bytes_down", "outcome", "reason", "count", "access_session_id"}

// Export writes the workspace's flows matching q (newest first, at most AuditExportMaxRows) to w as "csv" or
// "json" (one JSON array). Like the activity export, every page re-checks authorization in its own short
// transaction and is written after it ends, so a slow client pins nothing. The first page's transaction also
// writes team.flows_exported, before any byte is streamed (a failed audit write means no export, and a download
// cut short is still recorded); the row count is therefore not in the event. A personal workspace gets the plan
// check (409 plan_required) before the Team-only refusal.
func (s *Reader) Export(ctx context.Context, account string, scope workspace.Scope, q Query, format string, w io.Writer) error {
	if format != "csv" && format != "json" {
		return ErrInvalid
	}
	q.Cursor, q.Limit = "", 0
	if err := q.Validate(); err != nil {
		return err
	}
	ws := activity.WorkspaceID(account, scope)
	rows := 0
	var out *encoder // created once the first page is authorized
	var after position
	for rows < s.cfg.AuditExportMaxRows {
		want := min(exportPageRows, s.cfg.AuditExportMaxRows-rows)
		page := make([]Flow, 0, want)
		var next position
		if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			page = page[:0]
			retention, own, err := s.authorizeTx(ctx, tx, account, scope)
			if err != nil {
				return err
			}
			if scope.TeamID == "" {
				return ErrExportNeedsTeam
			}
			if out == nil {
				if err = audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: account, ActorType: audit.ActorUser, EventType: "team.flows_exported", ResourceType: "team", ResourceID: scope.TeamID,
					Metadata: map[string]any{"format": format, "machine_id": q.MachineID, "src_account_id": q.SrcAccountID, "consumer": q.Consumer, "outcome": q.Outcome, "since": timeText(q.Since), "until": timeText(q.Until)}}); err != nil {
					return err
				}
			}
			next, err = scan(ctx, tx, ws, own, retention, after, q, want, func(f Flow) bool {
				page = append(page, f)
				return true
			})
			return err
		}); err != nil {
			return err
		}
		if out == nil {
			out = newEncoder(format, w)
		}
		for _, f := range page {
			if err := out.flow(f); err != nil {
				return err
			}
		}
		rows += len(page)
		after = next
		if len(page) < want {
			break
		}
	}
	return out.close()
}

func timeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

type encoder struct {
	csv   *csv.Writer
	json  io.Writer
	first bool
}

func newEncoder(format string, w io.Writer) *encoder {
	if format == "csv" {
		c := csv.NewWriter(w)
		_ = c.Write(CSVHeader)
		return &encoder{csv: c}
	}
	return &encoder{json: w, first: true}
}

func (e *encoder) flow(f Flow) error {
	if e.csv != nil {
		ended := ""
		if f.EndedAt != nil {
			ended = f.EndedAt.UTC().Format(time.RFC3339Nano)
		}
		return e.csv.Write(activity.CSVSafe([]string{f.ID, f.StartedAt.UTC().Format(time.RFC3339Nano), f.LastSeen.UTC().Format(time.RFC3339Nano), ended,
			strconv.FormatInt(f.DurationMS, 10), strconv.FormatBool(f.Open), f.Source.AccountID, f.Source.Email, f.Source.MachineID, f.Source.MachineName,
			f.Destination.MachineID, f.Destination.MachineName, f.Destination.Target, f.Protocol, f.Path.Mode, f.Path.NodeID,
			strconv.FormatInt(f.BytesUp, 10), strconv.FormatInt(f.BytesDown, 10), f.Outcome, f.Reason, strconv.Itoa(f.Count), f.AccessSessionID}))
	}
	raw, err := RowJSON(f)
	if err != nil {
		return err
	}
	prefix := ","
	if e.first {
		prefix, e.first = "[", false
	}
	_, err = e.json.Write(append([]byte(prefix), raw...))
	return err
}

func (e *encoder) close() error {
	if e.csv != nil {
		e.csv.Flush()
		return e.csv.Error()
	}
	end := "]"
	if e.first {
		end = "[]"
	}
	_, err := io.WriteString(e.json, end+"\n")
	return err
}
