package auditstream

import (
	"context"
	"database/sql"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/flowlog"
)

// flowLine is one streamed network flow row: the GET /v1/flows row object (flowlog.Flow, L11 B5) plus the log
// kind and the workspace. Only final rows are streamed, so open is always false.
type flowLine struct {
	Log         string `json:"log"`
	WorkspaceID string `json:"workspace_id"`
	flowlog.Flow
	sequence int64
}

// withSequence reads flowlog.Columns and then the row's final_sequence.
type withSequence struct {
	rows     *sql.Rows
	sequence *int64
}

func (w withSequence) Scan(dest ...any) error { return w.rows.Scan(append(dest, w.sequence)...) }

// flowsSince returns up to limit final flow rows of one workspace after the cursor, oldest first.
// Rows finalized within settle are left for a later tick, as Since does for audit events.
func (s *Service) flowsSince(ctx context.Context, ws string, after int64, limit int, settle time.Duration) ([]flowLine, error) {
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT `+flowlog.Columns+`,final_sequence
 FROM paperboat.flow_events WHERE workspace_id=$1 AND final_sequence>$2 AND finalized_at<now()-make_interval(secs=>$3)
 ORDER BY final_sequence LIMIT $4`, ws, after, settle.Seconds(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []flowLine
	for rows.Next() {
		line := flowLine{Log: "flow", WorkspaceID: ws}
		if line.Flow, err = flowlog.ScanFlow(withSequence{rows, &line.sequence}); err != nil {
			return nil, err
		}
		out = append(out, line)
	}
	return out, rows.Err()
}
