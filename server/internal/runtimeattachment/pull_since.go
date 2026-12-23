package runtimeattachment

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/previewattachment"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// heldPulls remembers per edge node which carriers its last answer left it with, so the next one says only what changed
// (10,000 carriers are 19 MB, asked for every 5 seconds). It never decides what is valid: PullSince reads that from the
// database each time. One entry per node; a restarted server or edge starts over with the full set.
type heldPulls struct {
	mu    sync.Mutex
	nodes map[string]heldPull
}

type heldPull struct {
	cursor   string
	carriers map[string]heldCarrier
}

// heldCarrier identifies one stored admission: every write of one sets a new deadline.
type heldCarrier struct {
	generation int64
	session    string
	written    time.Time
}

// PullSince answers an edge's carrier pull. since is the cursor of its last answer: the answer then holds the carriers
// admitted or rewritten after it, the routes no longer valid, and the deadline of those it keeps. Without a cursor this
// server knows, it is the full set.
func (s *Service) PullSince(ctx context.Context, edge previewattachment.PreviewEdgeIdentity, capabilities []string, since string) (runtimewire.Snapshot, error) {
	if !runtimewire.HasCapability(capabilities, runtimewire.CapabilityEndpointDeltas) {
		admissions, err := s.Pull(ctx, edge, capabilities)
		return runtimewire.Snapshot{Schema: runtimewire.Schema, Complete: true, Admissions: &admissions}, err
	}
	if err := s.beginPull(ctx, edge, capabilities); err != nil {
		return runtimewire.Snapshot{}, err
	}
	s.pulls.mu.Lock()
	last := s.pulls.nodes[edge.NodeID]
	s.pulls.mu.Unlock()
	if since == "" || since != last.cursor {
		last.carriers = nil
	}
	// OFFSET 0: read this edge's rows once, not one lookup for each valid route.
	rows, err := s.DB.Pool().Query(ctx, `SELECT route_id,generation,session_id,expires_at FROM (SELECT * FROM runtime_carrier_attachments WHERE edge_node_id=$1 AND edge_process_epoch=$2 OFFSET 0) a WHERE route_id IN (SELECT paperboat.runtime_carriers_valid($1,$2,false))`, edge.NodeID, edge.ProcessEpoch)
	if err != nil {
		return runtimewire.Snapshot{}, err
	}
	defer rows.Close()
	next, changed := heldPull{cursor: rand.Text(), carriers: make(map[string]heldCarrier, len(last.carriers))}, []string{}
	for rows.Next() {
		var route string
		var carrier heldCarrier
		if err := rows.Scan(&route, &carrier.generation, &carrier.session, &carrier.written); err != nil {
			return runtimewire.Snapshot{}, err
		}
		next.carriers[route] = carrier
		if held, ok := last.carriers[route]; !ok || held.generation != carrier.generation || held.session != carrier.session || !held.written.Equal(carrier.written) {
			changed = append(changed, route)
		}
	}
	if err := rows.Err(); err != nil {
		return runtimewire.Snapshot{}, err
	}
	expires := admission.Deadline(time.Now(), s.admissionLifetime())
	admissions, err := s.admissions(ctx, edge, changed, expires)
	if err != nil {
		return runtimewire.Snapshot{}, err
	}
	// A row deleted between the two reads is not in the answer, so the edge does not hold it.
	sent := make(map[string]bool, len(admissions))
	for _, a := range admissions {
		sent[a.Binding.RouteID] = true
	}
	for _, route := range changed {
		if !sent[route] {
			delete(next.carriers, route)
		}
	}
	answer := runtimewire.Snapshot{Schema: runtimewire.Schema, Complete: last.carriers == nil, Admissions: &admissions, Cursor: next.cursor}
	if !answer.Complete {
		answer.ExpiresAt = &expires
		for route := range last.carriers {
			if _, ok := next.carriers[route]; !ok {
				answer.RemovedRouteIDs = append(answer.RemovedRouteIDs, route)
			}
		}
	}
	if len(answer.RemovedRouteIDs) != 0 {
		// The end of a move's drain is a moment, not a write: without one, the endpoint pull would leave the routes on that
		// carrier in place until the machine's next attachment.
		if _, err := s.DB.Pool().Exec(ctx, `UPDATE endpoint_edge_assignments x SET changed_at=clock_timestamp() FROM runtime_carrier_attachments a
WHERE a.route_id=ANY($2::text[]) AND a.edge_node_id=$1 AND a.drain_until IS NOT NULL AND x.edge_node_id=a.edge_node_id AND x.carrier_session_id=a.session_id`, edge.NodeID, answer.RemovedRouteIDs); err != nil {
			return runtimewire.Snapshot{}, err
		}
	}
	s.pulls.mu.Lock()
	defer s.pulls.mu.Unlock()
	if s.pulls.nodes == nil {
		s.pulls.nodes = map[string]heldPull{}
	}
	s.pulls.nodes[edge.NodeID] = next
	return answer, nil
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
