package auditstream

import (
	"context"
	"database/sql"
	"strconv"
	"time"
)

// flowLine is one streamed network flow row: the GET /v1/flows row object (L11 B5) plus the log
// kind and the workspace. Only final rows are streamed, so open is always false.
type flowLine struct {
	Log             string          `json:"log"`
	WorkspaceID     string          `json:"workspace_id"`
	ID              string          `json:"id"`
	StartedAt       time.Time       `json:"started_at"`
	LastSeen        time.Time       `json:"last_seen"`
	EndedAt         *time.Time      `json:"ended_at"`
	DurationMS      int64           `json:"duration_ms"`
	Open            bool            `json:"open"`
	Source          flowSource      `json:"source"`
	Destination     flowDestination `json:"destination"`
	Protocol        string          `json:"protocol"`
	Path            flowPath        `json:"path"`
	BytesUp         int64           `json:"bytes_up"`
	BytesDown       int64           `json:"bytes_down"`
	Outcome         string          `json:"outcome"`
	Reason          string          `json:"reason,omitempty"`
	Count           int             `json:"count"`
	AccessSessionID string          `json:"access_session_id,omitempty"`
	sequence        int64
}

type flowSource struct {
	AccountID   string `json:"account_id,omitempty"`
	Email       string `json:"email,omitempty"`
	MachineID   string `json:"machine_id,omitempty"`
	MachineName string `json:"machine_name,omitempty"`
}

type flowDestination struct {
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	Target      string `json:"target,omitempty"`
}

type flowPath struct {
	Mode   string `json:"mode"`
	NodeID string `json:"node_id,omitempty"`
}

// flowsSince returns up to limit final flow rows of one workspace after the cursor, oldest first.
// Rows finalized within settle are left for a later tick, as Since does for audit events.
func (s *Service) flowsSince(ctx context.Context, ws string, after int64, limit int, settle time.Duration) ([]flowLine, error) {
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT id,started_at,last_seen,ended_at,coalesce(src_account_id,''),coalesce(src_email,''),
  coalesce(src_machine_id,''),coalesce(src_machine_name,''),dst_machine_id,dst_machine_name,coalesce(target,''),consumer,path_mode,
  coalesce(node_id,''),bytes_up,bytes_down,outcome,coalesce(reason,''),count,coalesce(access_session_id,''),final_sequence
 FROM paperboat.flow_events WHERE workspace_id=$1 AND final_sequence>$2 AND finalized_at<now()-make_interval(secs=>$3)
 ORDER BY final_sequence LIMIT $4`, ws, after, settle.Seconds(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []flowLine
	for rows.Next() {
		f := flowLine{Log: "flow", WorkspaceID: ws}
		var id int64
		var ended sql.NullTime
		if err := rows.Scan(&id, &f.StartedAt, &f.LastSeen, &ended, &f.Source.AccountID, &f.Source.Email, &f.Source.MachineID,
			&f.Source.MachineName, &f.Destination.MachineID, &f.Destination.MachineName, &f.Destination.Target, &f.Protocol, &f.Path.Mode,
			&f.Path.NodeID, &f.BytesUp, &f.BytesDown, &f.Outcome, &f.Reason, &f.Count, &f.AccessSessionID, &f.sequence); err != nil {
			return nil, err
		}
		f.ID = strconv.FormatInt(id, 10)
		end := f.LastSeen
		if ended.Valid {
			f.EndedAt, end = &ended.Time, ended.Time
		}
		f.DurationMS = end.Sub(f.StartedAt).Milliseconds()
		out = append(out, f)
	}
	return out, rows.Err()
}
