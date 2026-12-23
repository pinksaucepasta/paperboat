package activity

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// exportPageRows is how many events one export transaction reads: as many as a chunk holds, so none is opened often.
const exportPageRows = audit.ChunkEvents

// ErrExportNeedsTeam means export is a Team plan feature (PLAN F19, user decision 2026-10-23).
var ErrExportNeedsTeam = errors.New("audit log export is available in team workspaces")

// CSVHeader is the export's column order; the documented event shape flattened.
var CSVHeader = []string{"id", "occurred_at", "workspace", "action", "result", "reason", "actor_kind", "actor_id", "actor_email", "actor_token_id", "actor_recipe_id", "target_kind", "target_id", "target_name", "machine_id", "machine_name", "ip", "user_agent", "request_id", "details", "targets", "changes"}

// Export writes the workspace's events matching q (newest first, at most AuditExportMaxRows) to
// w as "csv" or "jsonl" (one JSON event a line), then records the export in the audit log. Authorization
// is re-checked for every page, in that page's short transaction: it takes the team lock, which must
// never be held while a download streams to a slow client.
func (s *Service) Export(ctx context.Context, account string, scope workspace.Scope, q Query, format string, w io.Writer) error {
	if !slices.Contains(Formats, format) {
		return ErrInvalid
	}
	q.Cursor, q.Limit = "", 0
	if err := q.Validate(); err != nil {
		return err
	}
	if scope.TeamID == "" {
		return ErrExportNeedsTeam
	}
	ws := WorkspaceID(account, scope)
	// Each page re-checks membership, what the reader may see and the retention class in its own transaction (the
	// team lock is taken there, never while a download streams), so access ended mid-export ends the export.
	// Pages of exportPageRows are read by cursor and written after the transaction ends: a slow client never pins a
	// pool slot or an old snapshot (F21-41).
	var err error
	rows := 0
	var out *Encoder // created once the first page is authorized: the CSV header is written with it (AuditExportMaxRows >= 1)
	var before int64
	for rows < s.cfg.AuditExportMaxRows {
		want := min(exportPageRows, s.cfg.AuditExportMaxRows-rows)
		var page []Event
		if err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			page = nil
			retention, own, err := s.authorizeTx(ctx, tx, account, scope)
			if err != nil {
				return err
			}
			events, err := q.read(ws, own, retention, before).PageTx(ctx, tx, want)
			if err != nil {
				return err
			}
			for _, e := range events {
				page = append(page, view(e, ws))
			}
			return NameUsersTx(ctx, tx, page)
		}); err != nil {
			return err
		}
		if out == nil {
			out = NewEncoder(format, w, false)
		}
		for _, e := range page {
			if err = out.Event(e); err != nil {
				return err
			}
			before = e.sequence
		}
		rows += len(page)
		if len(page) < want {
			break
		}
	}
	if err = out.Close(); err != nil {
		return err
	}
	return audit.NewWriter(s.db).Write(ctx, audit.Event{ActorUserID: account, ActorType: audit.ActorUser, EventType: "audit_log.exported", ResourceType: "team", ResourceID: scope.TeamID,
		Metadata: map[string]any{"format": format, "rows": rows, "action": q.Action, "since": timeText(q.Since), "until": timeText(q.Until)}})
}

func timeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// Encoder writes events as CSV, or as JSON lines: one event a line, as the API returns it.
type Encoder struct {
	csv   *csv.Writer
	json  *json.Encoder
	notes bool
}

// Formats an export can have.
var Formats = []string{"csv", "jsonl"}

// NewEncoder writes to w. notes adds the operators' own words, for Paperboat's own export.
func NewEncoder(format string, w io.Writer, notes bool) *Encoder {
	if format == "csv" {
		c := csv.NewWriter(w)
		header := CSVHeader
		if notes {
			header = append(slices.Clone(header), "note")
		}
		_ = c.Write(header)
		return &Encoder{csv: c, notes: notes}
	}
	return &Encoder{json: json.NewEncoder(w)}
}

func (e *Encoder) Event(ev Event) error {
	if e.csv == nil {
		return e.json.Encode(ev)
	}
	cell := func(v any, empty bool) string {
		if empty {
			return ""
		}
		raw, _ := json.Marshal(v)
		return string(raw)
	}
	machineID, machineName := "", ""
	if ev.Machine != nil {
		machineID, machineName = ev.Machine.ID, ev.Machine.Name
	}
	cells := []string{ev.ID, ev.OccurredAt.UTC().Format(time.RFC3339Nano), ev.Workspace, ev.Action, ev.Result, ev.Reason,
		ev.Actor.Kind, ev.Actor.ID, ev.Actor.Email, ev.Actor.TokenID, ev.Actor.RecipeID, ev.Target.Kind, ev.Target.ID, ev.Target.Name,
		machineID, machineName, ev.IP, ev.UserAgent, ev.RequestID, cell(ev.Details, false), cell(ev.Targets, len(ev.Targets) == 0), cell(ev.Changes, len(ev.Changes) == 0)}
	if e.notes {
		cells = append(cells, ev.Note)
	}
	return e.csv.Write(CSVSafe(cells))
}

// Close ends the file.
func (e *Encoder) Close() error {
	if e.csv == nil {
		return nil
	}
	e.csv.Flush()
	return e.csv.Error()
}

// CSVSafe stops spreadsheet formula injection: a cell that starts with = + - @ or a tab or carriage return, or has
// one of = + - @ after leading spaces, tabs or line breaks (spreadsheets skip them), is prefixed with an apostrophe
// (OWASP CSV injection guidance).
func CSVSafe(cells []string) []string {
	for i, c := range cells {
		t := strings.TrimLeft(c, " \t\r\n")
		if c != "" && (strings.ContainsRune("\t\r", rune(c[0])) || t != "" && strings.ContainsRune("=+-@", rune(t[0]))) {
			cells[i] = "'" + c
		}
	}
	return cells
}
