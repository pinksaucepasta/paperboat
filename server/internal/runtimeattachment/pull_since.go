package runtimeattachment

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"maps"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/previewattachment"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// heldPulls remembers per edge node which carriers its last answer left it with, so the next one says only what changed
// (10,000 carriers are 19 MB, asked for every 5 seconds). One entry per node; a restarted server or edge starts over with
// the full set.
type heldPulls struct {
	mu    sync.Mutex
	nodes map[string]*heldPull
}

type heldPull struct {
	mu       sync.Mutex // one pull of a node at a time
	cursor   string
	carriers map[string]heldCarrier
	// changes names the routes whose carrier may have changed since the last answer; what it does not name is as it was.
	// Without a hub every pull reads the whole set.
	changes *machineevents.Journal
	fullAt  time.Time
}

// heldCarrier is the stored admission by the row version it was read from (every write makes a new one), and the moment
// it ends without a write, zero for one that is up.
type heldCarrier struct {
	version uint32
	until   time.Time
}

const (
	// carrierChanges is the notification prefix of a route's carrier; migrations 753-761 send it for everything
	// runtime_carrier_valid reads, and the prefix alone for what concerns many routes at once.
	carrierChanges = "carrier:"
	// pullRecheck is how often a pull reads the whole set although no notification asks for it.
	pullRecheck = time.Minute
)

func (s *Service) heldPull(node string) *heldPull {
	s.pulls.mu.Lock()
	defer s.pulls.mu.Unlock()
	held := s.pulls.nodes[node]
	if held == nil {
		held = &heldPull{}
		if s.Events != nil {
			held.changes = s.Events.NewJournal(carrierChanges)
		}
		if s.pulls.nodes == nil {
			s.pulls.nodes = map[string]*heldPull{}
		}
		s.pulls.nodes[node] = held
	}
	return held
}

// PullSince answers an edge's carrier pull. since is the cursor of its last answer: the answer then holds the carriers
// admitted or rewritten after it, the routes no longer valid, and the deadline of those it keeps. Without a cursor this
// server knows, it is the full set. What is valid is always read from the database, but only for the carriers that
// something changed about since the last answer: a resting edge's pull reads none. Prior art: Headscale answers a map
// request from its node snapshot and the changes to it (~/ref/headscale hscontrol/state/node_store.go, mapper/batcher.go).
func (s *Service) PullSince(ctx context.Context, edge previewattachment.PreviewEdgeIdentity, capabilities []string, since string) (runtimewire.Snapshot, error) {
	if !runtimewire.HasCapability(capabilities, runtimewire.CapabilityEndpointDeltas) {
		admissions, err := s.Pull(ctx, edge, capabilities)
		return runtimewire.Snapshot{Schema: runtimewire.Schema, Complete: true, Admissions: &admissions}, err
	}
	draining, err := s.beginPull(ctx, edge, capabilities)
	if err != nil {
		return runtimewire.Snapshot{}, err
	}
	held := s.heldPull(edge.NodeID)
	held.mu.Lock()
	defer held.mu.Unlock()
	last := held.carriers
	if since == "" || since != held.cursor {
		last = nil
	}
	// The names are taken before the read: what changes during it is in the next pull.
	var touched []string
	complete := false
	if held.changes != nil {
		touched, complete = held.changes.Take()
	}
	now := time.Now()
	// A draining node's carriers end at its deadline, all at once.
	full := last == nil || !complete || draining || now.Sub(held.fullAt) >= pullRecheck
	var routes []string // nil: all
	if !full {
		routes = append([]string{}, touched...)
		for route, carrier := range last {
			if !carrier.until.IsZero() && !carrier.until.After(now) {
				routes = append(routes, route)
			}
		}
	}
	answer, next, err := s.pullChanges(ctx, edge, last, routes)
	if err != nil {
		if held.changes != nil {
			held.changes.Lose()
		}
		return runtimewire.Snapshot{}, err
	}
	held.cursor, held.carriers = answer.Cursor, next
	if full {
		held.fullAt = now
	}
	return answer, nil
}

// pullChanges reads the valid carriers among routes (nil: of the edge) and answers how they differ from last, together
// with the carriers the edge then holds.
func (s *Service) pullChanges(ctx context.Context, edge previewattachment.PreviewEdgeIdentity, last map[string]heldCarrier, routes []string) (runtimewire.Snapshot, map[string]heldCarrier, error) {
	next, changed, removed := maps.Clone(last), []string{}, []string(nil)
	if next == nil {
		next = map[string]heldCarrier{}
	}
	if routes == nil || len(routes) != 0 {
		valid, err := s.validCarriers(ctx, edge, routes)
		if err != nil {
			return runtimewire.Snapshot{}, nil, err
		}
		for route, carrier := range valid {
			if held, ok := last[route]; !ok || held.version != carrier.version {
				changed = append(changed, route)
			}
			next[route] = carrier
		}
		gone := func(route string) {
			if _, ok := valid[route]; !ok {
				if _, held := next[route]; held {
					delete(next, route)
					removed = append(removed, route)
				}
			}
		}
		if routes == nil {
			for route := range last {
				gone(route)
			}
		}
		for _, route := range routes {
			gone(route)
		}
	}
	expires := admission.Deadline(time.Now(), s.admissionLifetime())
	admissions, err := s.admissions(ctx, edge, changed, expires)
	if err != nil {
		return runtimewire.Snapshot{}, nil, err
	}
	// A row deleted between the two reads is not in the answer, so the edge does not hold it.
	sent := make(map[string]bool, len(admissions))
	for _, a := range admissions {
		sent[a.Binding.RouteID] = true
	}
	for _, route := range changed {
		if !sent[route] {
			delete(next, route)
			if _, held := last[route]; held {
				removed = append(removed, route)
			}
		}
	}
	answer := runtimewire.Snapshot{Schema: runtimewire.Schema, Complete: last == nil, Admissions: &admissions, Cursor: rand.Text()}
	if !answer.Complete {
		answer.ExpiresAt, answer.RemovedRouteIDs = &expires, removed
	}
	if len(answer.RemovedRouteIDs) != 0 {
		// The end of a move's drain is a moment, not a write: without one, the endpoint pull would leave the routes on that
		// carrier in place until the machine's next attachment.
		if _, err := s.DB.Pool().Exec(ctx, `UPDATE endpoint_edge_assignments x SET changed_at=clock_timestamp() FROM runtime_carrier_attachments a
WHERE a.route_id=ANY($2::text[]) AND a.edge_node_id=$1 AND a.drain_until IS NOT NULL AND x.edge_node_id=a.edge_node_id AND x.carrier_session_id=a.session_id`, edge.NodeID, answer.RemovedRouteIDs); err != nil {
			return runtimewire.Snapshot{}, nil, err
		}
	}
	return answer, next, nil
}

// validCarriers reads which of the routes (nil: all of the edge's) have a valid carrier on the edge.
func (s *Service) validCarriers(ctx context.Context, edge previewattachment.PreviewEdgeIdentity, routes []string) (map[string]heldCarrier, error) {
	const columns = `route_id,version::text::bigint,CASE WHEN drain_until IS NOT NULL THEN drain_until WHEN NOT ready THEN expires_at END`
	// OFFSET 0: read this edge's rows once, not one lookup for each valid route.
	query, args := `SELECT `+columns+` FROM (SELECT route_id,xmin AS version,drain_until,ready,expires_at FROM runtime_carrier_attachments WHERE edge_node_id=$1 AND edge_process_epoch=$2 OFFSET 0) a
WHERE route_id IN (SELECT paperboat.runtime_carriers_valid($1,$2,false))`, []any{edge.NodeID, edge.ProcessEpoch}
	if routes != nil {
		query, args = `SELECT `+columns+` FROM (SELECT route_id,xmin AS version,drain_until,ready,expires_at FROM runtime_carrier_attachments WHERE edge_node_id=$1 AND edge_process_epoch=$2 AND route_id=ANY($3::text[]) OFFSET 0) a
WHERE paperboat.runtime_carrier_valid(route_id,$1,$2,false)`, append(args, routes)
	}
	rows, err := s.DB.Pool().Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	valid := map[string]heldCarrier{}
	for rows.Next() {
		var route string
		var carrier heldCarrier
		var until *time.Time
		if err := rows.Scan(&route, &carrier.version, &until); err != nil {
			return nil, err
		}
		if until != nil {
			carrier.until = *until
		}
		valid[route] = carrier
	}
	return valid, rows.Err()
}

// admissions reads the stored admissions of routes on an edge, with the deadline this answer gives them.
func (s *Service) admissions(ctx context.Context, edge previewattachment.PreviewEdgeIdentity, routes []string, expires time.Time) ([]runtimewire.Admission, error) {
	out := make([]runtimewire.Admission, 0, len(routes))
	if len(routes) == 0 {
		return out, nil
	}
	rows, err := s.DB.Pool().Query(ctx, `SELECT admission FROM runtime_carrier_attachments WHERE edge_node_id=$1 AND edge_process_epoch=$2 AND route_id=ANY($3::text[]) ORDER BY route_id`, edge.NodeID, edge.ProcessEpoch, routes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var a runtimewire.Admission
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		a.ExpiresAt = expires
		out = append(out, a)
	}
	return out, rows.Err()
}
