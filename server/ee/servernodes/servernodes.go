// Package servernodes keeps the shared record of control-plane server nodes: every node heartbeats its own
// row, and health is read from the rows, so no node is special and losing one breaks nothing (PLAN 3b).
package servernodes

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
)

const (
	// HeartbeatInterval is how often a node refreshes its row; HealthyWithin is how recent it must be.
	HeartbeatInterval = 10 * time.Second
	HealthyWithin     = maintenance.ServerHealthyWithin
)

// Node is this process's identity in the record.
type Node struct {
	ID, Region, Version, Commit string
	StartedAt                   time.Time
	// Maintenance, when set, is what this node says about maintenance mode (maintenance.State.Mark), and MaintenanceChanged
	// closes when that changes: the node then beats at once.
	Maintenance        func() string
	MaintenanceChanged func() <-chan struct{}
}

// Status is one node as any node's panel sees it.
type Status struct {
	ID            string    `json:"id"`
	Region        string    `json:"region"`
	State         string    `json:"state"`
	PublicAddress string    `json:"public_address,omitempty"`
	Version       string    `json:"version"`
	Commit        string    `json:"commit"`
	StartedAt     time.Time `json:"started_at"`
	LastSeenAt    time.Time `json:"last_seen_at"`
	Healthy       bool      `json:"healthy"`
}

// ErrRemoved means an operator removed this node; it must not rejoin by heartbeating.
var ErrRemoved = errors.New("this server node was removed")

// ErrDraining means an operator drains this node: the beat is recorded, and the node shuts down gracefully.
var ErrDraining = errors.New("this server node is draining")

// Heartbeat records the node as seen now. A removed node is never brought back by its own heartbeat. A draining
// node's beat does not advance last_seen_at: the drain is then dated by the last beat before it, which is what
// Resume measures (a node that has beaten since the drain has seen it and is shutting down).
func Heartbeat(ctx context.Context, d *db.DB, n Node) error {
	var state, maintenance string
	if n.Maintenance != nil {
		maintenance = n.Maintenance()
	}
	err := d.Pool().QueryRow(ctx, `INSERT INTO paperboat.control_server_nodes (id, region, version, commit, started_at, maintenance, last_seen_at)
VALUES ($1,$2,$3,$4,$5,$6,now())
ON CONFLICT (id) DO UPDATE SET region=excluded.region, version=excluded.version, commit=excluded.commit,
  started_at=excluded.started_at, maintenance=excluded.maintenance,
  last_seen_at=CASE WHEN control_server_nodes.state='draining' THEN control_server_nodes.last_seen_at ELSE now() END
WHERE control_server_nodes.state <> 'removed'
RETURNING state`, n.ID, n.Region, n.Version, n.Commit, n.StartedAt, maintenance).Scan(&state)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrRemoved
	case err != nil:
		return err
	case state == "draining":
		return ErrDraining
	}
	return nil
}

// Page is one page of server nodes by id, with the count of all nodes that are not removed.
type Page = paging.Page[Status]

// List pages the nodes that are not removed by id (after the id `after`, at most limit): healthy when seen within
// HealthyWithin and not draining.
func List(ctx context.Context, pool *db.Pool, after string, limit int) (Page, error) {
	out := paging.New[Status](nil)
	cursors := paging.List{Name: "admin-server-nodes"}
	after, cursorErr := cursors.Key(after)
	if cursorErr != nil || limit < 1 || limit > paging.MaximumLimit || len(after) > 128 {
		return Page{}, ErrInvalidPage
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM paperboat.control_server_nodes WHERE state <> 'removed'`).Scan(&out.Total); err != nil {
		return Page{}, err
	}
	rows, err := pool.Query(ctx, `SELECT id, region, state, coalesce(public_address, ''), version, commit, started_at, last_seen_at,
  state='active' AND last_seen_at > now() - make_interval(secs => $1)
FROM paperboat.control_server_nodes WHERE state <> 'removed' AND id > $2 ORDER BY id LIMIT $3`, HealthyWithin.Seconds(), after, limit+1)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var s Status
		if err := rows.Scan(&s.ID, &s.Region, &s.State, &s.PublicAddress, &s.Version, &s.Commit, &s.StartedAt, &s.LastSeenAt, &s.Healthy); err != nil {
			return Page{}, err
		}
		if len(out.Items) == limit {
			out.NextCursor = cursors.Cursor(out.Items[len(out.Items)-1].ID)
			break
		}
		out.Items = append(out.Items, s)
	}
	return out, rows.Err()
}

// ErrInvalidPage is a page size outside 1..200 or a foreign cursor.
var ErrInvalidPage = errors.New("server node page is invalid")

// Run heartbeats until ctx ends. Every node runs it (not a leader job). A failed beat is retried at the next
// tick; a removed node stops beating; drained is called once when an operator drains the node. result receives each
// beat's outcome: nil for a recorded beat, else the failure (ErrRemoved last).
func Run(ctx context.Context, d *db.DB, n Node, result func(error), drained func()) {
	ticker := time.NewTicker(HeartbeatInterval)
	defer ticker.Stop()
	var drainOnce sync.Once
	for {
		var changed <-chan struct{}
		if n.MaintenanceChanged != nil {
			changed = n.MaintenanceChanged()
		}
		beat, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := Heartbeat(beat, d, n)
		cancel()
		switch {
		case errors.Is(err, ErrRemoved):
			result(err)
			return
		case errors.Is(err, ErrDraining):
			drainOnce.Do(drained)
		case err == nil:
			result(nil)
		case ctx.Err() == nil:
			result(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-ticker.C:
		}
	}
}

var (
	ErrNotFound = errors.New("server node not found")
	ErrState    = errors.New("server node is not in a state this action applies to")
)

// Drain takes a node out of the region map and its region's DNS at once (no new clients); it keeps serving
// the connections it holds. Remove also refuses its heartbeat, so it cannot rejoin. The row is kept, so the
// region's DNS is still reconciled (to empty) after its last node leaves; the slot can be enrolled again.
func Drain(ctx context.Context, d *db.DB, actor, id string) (Status, error) {
	return setState(ctx, d, actor, id, "node.draining", "draining", "active", "registered")
}

// ResumeWindow is how long after its last beat before the drain a node can still be resumed: its next beat is
// due one HeartbeatInterval later and finds the drain, after which the process shuts down and cannot be called back.
// A little shorter than the interval, so a resume never lands after the beat that would have seen the drain.
const ResumeWindow = HeartbeatInterval - 2*time.Second

// ErrStale means the drain can no longer be cancelled: the node has had its next beat since (it has seen the
// drain and is shutting down or gone). The operator removes the node and enrols the slot again.
var ErrStale = errors.New("server node already saw the drain")

// Resume cancels a drain: the node goes back to active, so the region map and DNS list it again and its next beat
// reports no drain. It only works in the first ResumeWindow after the drain; a node's process exits as soon as
// a beat reports the drain, and nothing can undo that.
func Resume(ctx context.Context, d *db.DB, actor, id string) (Status, error) {
	s, err := change(ctx, d, actor, "node.resumed", `UPDATE paperboat.control_server_nodes SET state='active'
WHERE id=$1 AND state='draining' AND last_seen_at > now() - make_interval(secs => $2)
RETURNING id, region, state, coalesce(public_address, ''), version, commit, started_at, last_seen_at`, id, ResumeWindow.Seconds())
	if err == nil {
		return s, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Status{}, err
	}
	var state string
	if err := d.Pool().QueryRow(ctx, `SELECT state FROM paperboat.control_server_nodes WHERE id=$1`, id).Scan(&state); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Status{}, ErrNotFound
		}
		return Status{}, err
	}
	if state == "draining" {
		return Status{}, ErrStale
	}
	return Status{}, ErrState
}

func Remove(ctx context.Context, d *db.DB, actor, id string) (Status, error) {
	return setState(ctx, d, actor, id, "node.removed", "removed", "active", "registered", "draining")
}

// change runs one update of a node and writes its event with it.
func change(ctx context.Context, d *db.DB, actor, event, update string, args ...any) (s Status, err error) {
	err = d.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := tx.QueryRow(ctx, update, args...).
			Scan(&s.ID, &s.Region, &s.State, &s.PublicAddress, &s.Version, &s.Commit, &s.StartedAt, &s.LastSeenAt); err != nil {
			return err
		}
		return record(ctx, tx, audit.Event{ActorUserID: actor, EventType: event, ResourceID: s.ID})
	})
	return s, err
}

func record(ctx context.Context, tx *db.Tx, event audit.Event) error {
	event.ActorType, event.ResourceType, event.TargetName = audit.ActorAdmin, "node", event.ResourceID
	return audit.NewWriter(nil).WriteTx(ctx, tx, event)
}

func setState(ctx context.Context, d *db.DB, actor, id, event, to string, from ...string) (Status, error) {
	s, err := change(ctx, d, actor, event, `UPDATE paperboat.control_server_nodes SET state=$2 WHERE id=$1 AND state = ANY($3)
RETURNING id, region, state, coalesce(public_address, ''), version, commit, started_at, last_seen_at`, id, to, from)
	if err == nil {
		return s, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Status{}, err
	}
	var exists bool
	if err := d.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.control_server_nodes WHERE id=$1)`, id).Scan(&exists); err != nil {
		return Status{}, err
	}
	if !exists {
		return Status{}, ErrNotFound
	}
	return Status{}, ErrState
}
