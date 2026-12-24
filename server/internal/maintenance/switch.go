package maintenance

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	shared "github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// ErrInvalid is a text that is too long, or an expected end that has passed.
var ErrInvalid = errors.New("the text has at most 500 characters and the expected end lies ahead")

// Input is what an operator asks for. Switching it on again changes the text and the expected end.
type Input struct {
	On          bool       `json:"on"`
	Text        string     `json:"text"`
	ExpectedEnd *time.Time `json:"expected_end"`
}

// Status is the switch, and how many servers follow it.
type Status struct {
	On             bool       `json:"on"`
	Text           string     `json:"text"`
	ExpectedEnd    *time.Time `json:"expected_end,omitempty"`
	Since          *time.Time `json:"since,omitempty"`
	By             string     `json:"by,omitempty"`
	Servers        int        `json:"servers"`
	ServersOn      int        `json:"servers_on"`
	ServersOnFiles []string   `json:"servers_on_by_file"`
}

// Set stores the switch, records it and tells every server. operator is the operator's id; the command on a machine has
// none and names its host.
func Set(ctx context.Context, store *db.DB, operator, host string, in Input) error {
	text := shared.Clean(in.Text)
	if utf8.RuneCountInString(strings.TrimSpace(in.Text)) > shared.MaxText || in.On && in.ExpectedEnd != nil && !in.ExpectedEnd.After(time.Now()) {
		return ErrInvalid
	}
	return store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var was bool
		err := tx.QueryRow(ctx, `SELECT enabled FROM maintenance FOR UPDATE`).Scan(&was)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		event := "maintenance.changed"
		switch {
		case in.On && !was:
			event = "maintenance.started"
			_, err = tx.Exec(ctx, `INSERT INTO maintenance(enabled,body,expected_end,operator_id,host) VALUES(true,$1,$2,nullif($3,''),$4)
 ON CONFLICT (id) DO UPDATE SET enabled=true,body=excluded.body,expected_end=excluded.expected_end,since=now(),operator_id=excluded.operator_id,host=excluded.host`, text, in.ExpectedEnd, operator, host)
		case in.On:
			_, err = tx.Exec(ctx, `UPDATE maintenance SET body=$1,expected_end=$2`, text, in.ExpectedEnd)
		case was:
			event = "maintenance.ended"
			_, err = tx.Exec(ctx, `UPDATE maintenance SET enabled=false,ended_at=now()`)
		default:
			return nil // it was off
		}
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `SELECT pg_notify($1,'')`, channel); err != nil {
			return err
		}
		actor := audit.ActorAdmin
		if operator == "" {
			actor = audit.ActorSystem
		}
		metadata := map[string]any{}
		if host != "" {
			metadata["host"] = host
		}
		return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: operator, ActorType: actor, EventType: event,
			ResourceType: "maintenance", ResourceID: "maintenance", Metadata: metadata})
	})
}

// StoreEnd records that a machine's own maintenance ended, unless the switch is on.
func StoreEnd(ctx context.Context, store *db.DB) error {
	_, err := store.Pool().Exec(ctx, `WITH stored AS (INSERT INTO paperboat.maintenance(enabled,ended_at) VALUES(false,now())
 ON CONFLICT (id) DO UPDATE SET ended_at=now() WHERE NOT maintenance.enabled RETURNING 1) SELECT pg_notify($1,'') FROM stored`, channel)
	return err
}

// CatchUpPayments runs fetch once after every maintenance, for the payment messages nobody took meanwhile. One that keeps
// failing is given up after three days.
func CatchUpPayments(ctx context.Context, store *db.DB, fetch func(context.Context) error) error {
	var ended time.Time
	var old bool
	err := store.Pool().QueryRow(ctx, `SELECT ended_at,ended_at<now()-interval '3 days' FROM paperboat.maintenance
 WHERE NOT enabled AND ended_at IS NOT NULL AND payments_caught_up_at IS DISTINCT FROM ended_at`).Scan(&ended, &old)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = fetch(ctx); err != nil && !old {
		return err
	}
	_, markErr := store.Pool().Exec(ctx, `UPDATE paperboat.maintenance SET payments_caught_up_at=$1 WHERE ended_at=$1`, ended)
	return errors.Join(err, markErr)
}

// Set stores the switch and applies it to this server before it returns.
func (s *State) Set(ctx context.Context, operator string, in Input) (Status, error) {
	if err := Set(ctx, s.db, operator, "", in); err != nil {
		return Status{}, err
	}
	if err := s.Refresh(ctx); err != nil {
		return Status{}, err
	}
	return s.Status(ctx)
}

// Status reads the switch and counts the servers seen lately. A server that keeps no row in the list of servers (an
// installation with one) counts itself.
func (s *State) Status(ctx context.Context) (Status, error) {
	out, err := ReadStatus(ctx, s.db)
	if err == nil && out.Servers == 0 {
		out.Servers = 1
		switch s.Mark() {
		case "switch":
			out.ServersOn = 1
		case "file":
			out.ServersOn, out.ServersOnFiles = 1, []string{"this server"}
		}
	}
	return out, err
}

// ServerHealthyWithin is how recent a server's row must be to count as a running server (the list server/ee keeps).
const ServerHealthyWithin = 30 * time.Second

// ReadStatus is Status without a server of its own.
func ReadStatus(ctx context.Context, store *db.DB) (Status, error) {
	r, err := readRow(ctx, store)
	if err != nil {
		return Status{}, err
	}
	out := Status{On: r.on, ServersOnFiles: []string{}}
	if r.on {
		out.Text, out.ExpectedEnd, out.Since, out.By = r.notice.Text, r.notice.ExpectedEnd, &r.since, r.by
	}
	err = store.Pool().QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE maintenance<>''),coalesce(array_agg(id ORDER BY id) FILTER (WHERE maintenance='file'),'{}')
 FROM paperboat.control_server_nodes WHERE state='active' AND last_seen_at>now()-make_interval(secs=>$1)`, ServerHealthyWithin.Seconds()).Scan(&out.Servers, &out.ServersOn, &out.ServersOnFiles)
	return out, err
}
