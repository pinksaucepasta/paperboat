// Package runtimeattachment owns the automatic installed-machine runtime route.
// Admissions bind existing runtime routes to authenticated, expiring carriers;
// they never create a product tunnel or grant arbitrary loopback access.
package runtimeattachment

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"io"
	"log/slog"
	"net"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeplacement"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/keyedlock"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/machinelatency"
	"github.com/pinksaucepasta/paperboat/server/internal/previewattachment"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

var ErrInvalid = errors.New("invalid runtime carrier request")
var ErrUnavailable = errors.New("runtime carrier unavailable")
var ErrStale = errors.New("stale runtime carrier binding")
var errInvalidMachineIdentityKeySize = errors.New("runtime machine identity key has invalid size")

type staticFailure struct {
	message string
	cause   error
}

func (e staticFailure) Error() string { return e.message }

func (e staticFailure) Unwrap() error { return e.cause }

// DefaultAdmissionLifetime bounds carrier dial handshakes, independently of signed credentials.
const DefaultAdmissionLifetime = 10 * time.Minute

// connectedDeadline is the stored deadline of a carrier that is up. The edge that holds it says when it ends, and an edge
// that no longer reports loses its carriers (carriers_reported_at), so the machine has nothing to renew; the deadline counts
// again from the moment the edge reports the carrier down. NetBird and Headscale likewise keep a connected peer connected
// until its stream ends (~/ref/netbird management/server/store/sql_store_peer_connection.go, ~/ref/headscale
// hscontrol/poll.go).
var connectedDeadline = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

type Service struct {
	DB                *db.DB
	AdmissionLifetime time.Duration
	// Events wakes held endpoint pulls; nil answers every pull at once.
	Events *machineevents.Hub
	// CarrierDown, when set, recomputes the summary of the tunnels whose edge routes a lost carrier just
	// made not ready, in its own transaction after the report commits, so the console stops showing Healthy within one report
	// instead of waiting for the next route observation (tunnelv1.RefreshHealth; injected to avoid an import cycle).
	CarrierDown func(ctx context.Context, tx *db.Tx, accountID string, tunnelIDs []string) error
	pulls       heldPulls
}

func validRequest(p previewattachment.MachineProof, r runtimewire.Request) bool {
	return p.Validate() == nil && runtimewire.ValidCapabilities(r.Capabilities) && r.OperationID == p.OperationID && connectorprotocol.ValidateOpaqueEpoch(r.ProcessID) == nil && r.WorkerGeneration > 0 && r.WorkerGeneration <= 1<<62 && r.InstallationGeneration == p.InstallationGeneration && r.RuntimeListenPort >= 1024 && r.RuntimeListenPort <= 65535 && ((r.ActiveEdgeNodeID == "" && r.ActiveEdgeProcessEpoch == "") || (connectorprotocol.ValidateIdentifier(r.ActiveEdgeNodeID) == nil && connectorprotocol.ValidateOpaqueEpoch(r.ActiveEdgeProcessEpoch) == nil))
}

// admissionLifetime is the unsigned carrier admission's lifetime.
func (s *Service) admissionLifetime() time.Duration {
	if s.AdmissionLifetime == 0 {
		return DefaultAdmissionLifetime
	}
	return s.AdmissionLifetime
}

func (s *Service) Attach(ctx context.Context, proof previewattachment.MachineProof, request runtimewire.Request) (runtimewire.HostAdmission, error) {
	var out runtimewire.HostAdmission
	if !validRequest(proof, request) {
		return out, ErrInvalid
	}
	// The machine's write lock, before the transaction: two attaches of one machine, or an attach and a preview create,
	// queue instead of failing with 40001 on its carrier row and route assignments.
	unlock, lockErr := endpoints.LockMachine(ctx, proof.MachineID)
	if lockErr != nil {
		return runtimewire.HostAdmission{}, lockErr
	}
	defer unlock()
	diagnostics.Stage(ctx, "attach_machine_lock")
	if err := s.ensureEdgeSet(ctx, proof); err != nil {
		return out, err
	}
	diagnostics.Stage(ctx, "attach_edge_set")
	// READ COMMITTED with explicit row locks (NetBird's model, management/server/store): every read the attach decides on
	// is either locked (the machine and route FOR UPDATE, its account and environment FOR SHARE, its own carrier rows FOR
	// UPDATE) or this machine's own rows, which LockMachine orders. Under SERIALIZABLE, 50 machines of one account
	// attaching at once aborted each other on index-page predicate locks over rows they did not share (211 retries).
	err := s.DB.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var route, environment, host, managedHost, publicKey, mode string
		var revision int64
		var teamID sql.NullString
		// Serialize attachment renewal/replacement with machine generation changes and revocation (m), and with other
		// attaches of the route from any server process (r); a suspension of the account or an environment change waits
		// for the attach, or the attach for it, and then sees it (u, e).
		err := tx.QueryRow(ctx, `SELECT r.id,r.environment_id,r.public_host,r.desired_revision,m.public_identity_key,m.owner_team_id,r.managed_public_host,paperboat.workspace_edge_mode(m.user_id,m.owner_team_id)
FROM user_machines m JOIN users u ON u.id=m.user_id JOIN control_environments e ON e.id=m.environment_id
JOIN control_routes r ON r.environment_id=e.id AND r.connector_id='runtime' AND r.kind='runtime_https_wss'
WHERE m.id=$1 AND m.user_id=$2 AND m.installation_generation=$3 AND m.worker_generation=$4
AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state='occupied' AND u.status='active'
AND e.desired_state='active' AND r.desired_state IN ('attached','replacing')
ORDER BY r.id LIMIT 1 FOR UPDATE OF m,r FOR SHARE OF u,e`, proof.MachineID, proof.UserID, proof.InstallationGeneration, request.WorkerGeneration).Scan(&route, &environment, &host, &revision, &publicKey, &teamID, &managedHost, &mode)
		if errors.Is(err, pgx.ErrNoRows) {
			// Another worker generation is registered (a pb update overlap): a state the worker retries, not an outage.
			var otherWorker bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_machines WHERE id=$1 AND user_id=$2 AND installation_generation=$3 AND worker_generation<>$4 AND revoked_at IS NULL AND deleted_at IS NULL)`, proof.MachineID, proof.UserID, proof.InstallationGeneration, request.WorkerGeneration).Scan(&otherWorker); err != nil {
				return err
			}
			if otherWorker {
				return ErrStale
			}
			return ErrUnavailable
		}
		if err != nil {
			return err
		}
		// The machine owns its loopback listener. Keep the route record accurate
		// for diagnostics; the edge never dials this target directly.
		if _, err := tx.Exec(ctx, `UPDATE control_routes SET target_port=$2 WHERE id=$1 AND target_port<>$2`, route, request.RuntimeListenPort); err != nil {
			return err
		}
		key, err := base64url.Decode(publicKey)
		if err != nil {
			return staticFailure{message: ErrUnavailable.Error(), cause: errors.Join(ErrUnavailable, err)}
		}
		if len(key) != 32 {
			return staticFailure{message: ErrUnavailable.Error(), cause: errors.Join(ErrUnavailable, errInvalidMachineIdentityKeySize)}
		}
		previous := map[string]runtimewire.Admission{}
		previousCapabilities := map[string][]string{}
		connected := map[string]bool{} // the edge says the carrier is up
		previewSessions := map[string]string{}
		var generation uint64
		var activeNode, activeEpoch string
		// This route's own carrier row; Attach holds endpoints.LockMachine, so a second attach waits instead of failing
		// here with 40001 (prod 2026-11-20: 10 in 30 min).
		previousRows, err := tx.Query(ctx, `SELECT edge_node_id,admission,expires_at,process_id,generation,active,ready,preview_session_id,agent_capabilities FROM runtime_carrier_attachments WHERE route_id=$1 FOR UPDATE`, route)
		if err != nil {
			return err
		}
		for previousRows.Next() {
			var nodeID, processID, previewSessionID string
			var raw []byte
			var expiresAt time.Time
			var priorGeneration uint64
			var active, ready bool
			var priorCapabilities []string
			if err = previousRows.Scan(&nodeID, &raw, &expiresAt, &processID, &priorGeneration, &active, &ready, &previewSessionID, &priorCapabilities); err != nil {
				break
			}
			var a runtimewire.Admission
			if err = json.Unmarshal(raw, &a); err != nil {
				break
			}
			if a.Binding.ProcessGeneration == request.WorkerGeneration && a.Binding.InstallationGeneration == request.InstallationGeneration && processID != request.ProcessID {
				err = ErrStale
				break
			}
			a.ExpiresAt = expiresAt.UTC() // a renewal moves only the column
			previous[nodeID], connected[nodeID] = a, ready
			previousCapabilities[nodeID] = priorCapabilities
			previewSessions[nodeID] = previewSessionID
			if priorGeneration > generation {
				generation = priorGeneration
			}
			if active {
				activeNode, activeEpoch = nodeID, a.Binding.EdgeProcessEpoch
			}
		}
		previousRows.Close()
		if err == nil {
			err = previousRows.Err()
		}
		if err != nil {
			return err
		}
		scope := edgeset.Scope{Kind: "account", ID: proof.UserID, Account: proof.UserID}
		if teamID.Valid {
			scope.Kind, scope.ID = "team", teamID.String
		}
		if err := edgeset.EnsureTx(ctx, tx, scope, time.Now().UTC()); err != nil {
			return err
		}
		candidates, err := edgeplacement.Candidates(ctx, tx, proof.UserID, teamID, time.Now().UTC())
		if err != nil {
			return err
		}
		if request.EdgePreference != nil {
			if _, err := edgeplacement.Save(ctx, tx, proof.UserID, proof.MachineID, request.InstallationGeneration, request.WorkerGeneration, *request.EdgePreference, candidates, time.Now().UTC()); err != nil {
				return err
			}
		}
		// Latency is display data: a bad sample never fails an attachment.
		if err := machinelatency.SaveEdgesTx(ctx, tx, proof.MachineID, request.EdgeLatency, candidates, time.Now().UTC()); err != nil && !errors.Is(err, machinelatency.ErrInvalid) {
			return err
		}
		type edgeRow struct {
			node, epoch, region, endpoint, browserHost, pin, chain string
			// tunnelHost is the node's published carrier-tunnel name, empty when it has none (selfhost.TunnelHostSQL).
			tunnelHost string
			tcp, quic  int64
			address    string // verified, of a workspace's own edge
			// terminal: browser terminals may use this carrier, which only Paperboat's managed edges allow.
			terminal bool
		}
		// pick reads up to limit live edges, the machine's preferred first, then the workspace's primary region before
		// its backup, that satisfy eligible. A machine holds a carrier to every one of them: edges do not forward, so a
		// visitor may land on any serving node of the pair's regions (edgeset.ServingNodes).
		pick := func(eligible string, limit int, terminal bool) ([]edgeRow, error) {
			rows, err := tx.Query(ctx, edgeSelectQuery(eligible), proof.UserID, activeNode, proof.MachineID, request.InstallationGeneration, request.WorkerGeneration, teamID)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			var picked []edgeRow
			for rows.Next() {
				edge := edgeRow{terminal: terminal}
				if err = rows.Scan(&edge.node, &edge.epoch, &edge.region, &edge.endpoint, &edge.browserHost, &edge.tcp, &edge.quic, &edge.pin, &edge.chain, &edge.tunnelHost, &edge.address); err != nil {
					return nil, err
				}
				if edge.tcp < 1 || edge.tcp > 65535 || edge.quic < 1 || edge.quic > 65535 || connectorprotocol.ValidateOpaqueEpoch(edge.epoch) != nil {
					continue
				}
				picked = append(picked, edge)
				if len(picked) == limit {
					break
				}
			}
			return picked, rows.Err()
		}
		// The workspace's edges carry its tunnels and previews. Whatever the mode, browser terminals use one of
		// Paperboat's managed edges at its own domain, never a customer-run one: in a self-hosted-only workspace
		// that is up to MaximumManagedTerminalCarriers extra carriers, on managed nodes of different regions (the best
		// placed node of each), first so the first is the machine's active (terminal) edge and the second its failover.
		selected, err := pick(`paperboat.node_workspace_edge_eligible(n.id,$1,$6)`, runtimewire.MaximumRegionCarriers, mode == "managed-only")
		if err != nil {
			return err
		}
		if mode == "self-hosted-only" {
			managed, err := pick(`paperboat.node_managed_edge_eligible(n.id,$1,$6)`, runtimewire.MaximumEdgeCandidates, true)
			if err != nil {
				return err
			}
			var terminal []edgeRow
			regions := map[string]bool{}
			for _, edge := range managed {
				if len(terminal) < runtimewire.MaximumManagedTerminalCarriers && !(edge.region != "" && regions[edge.region]) {
					terminal = append(terminal, edge)
					regions[edge.region] = true
				}
			}
			selected = append(terminal, selected...)
		}
		if len(selected) == 0 {
			return ErrUnavailable
		}

		// The route's host is Paperboat's in every mode: terminals and the rest of the runtime route never use a customer's.
		nextHost := managedHost
		if nextHost == "" || (mode != "managed-only" && mode != "self-hosted-only") {
			return ErrUnavailable
		}
		if nextHost != host {
			if err := tx.QueryRow(ctx, `UPDATE control_routes SET public_host=$2,desired_revision=desired_revision+1 WHERE id=$1 RETURNING desired_revision`, route, nextHost).Scan(&revision); err != nil {
				return err
			}
			host = nextHost
		}
		capabilities := append([]string{}, request.Capabilities...)
		digest := sha256.Sum256(key)
		thumb := "sha256:" + base64.RawURLEncoding.EncodeToString(digest[:])
		out.EdgeCandidates = candidates
		out.TerminalEdgeNodeIDs = []string{}
		for i, edge := range selected {
			if edge.terminal {
				out.TerminalEdgeNodeIDs = append(out.TerminalEdgeNodeIDs, edge.node)
			}
			prior := previous[edge.node]
			same := prior.Binding.InstallationGeneration == request.InstallationGeneration && prior.Binding.ProcessGeneration == request.WorkerGeneration && prior.Binding.EdgeProcessEpoch == edge.epoch && prior.Binding.MachineIdentityPublicKey == publicKey && prior.RouteRevision == uint64(revision) && prior.Binding.EdgeCarrierServerSPKISHA256 == edge.pin
			rowGeneration := prior.AttachmentGeneration
			if !same {
				generation++
				rowGeneration = generation
			}
			sessionID := prior.Binding.SessionID
			if !same {
				sessionID, err = newCarrierSessionID(rand.Reader)
				if err != nil {
					return err
				}
			}
			previewSessionID := previewSessions[edge.node]
			if prior.Binding.InstallationGeneration != request.InstallationGeneration || prior.Binding.ProcessGeneration != request.WorkerGeneration || prior.Binding.MachineIdentityPublicKey != publicKey {
				previewSessionID, err = newCarrierSessionID(rand.Reader)
				if err != nil {
					return err
				}
			}
			binding := runtimewire.Binding{AccountID: proof.UserID, HostID: proof.MachineID, TunnelID: route, ConnectorID: proof.MachineID, SessionID: sessionID, ProcessGeneration: request.WorkerGeneration, ConfigGeneration: uint64(revision), RouteID: route, RouteGeneration: uint64(revision), InstallationGeneration: request.InstallationGeneration, EdgeNodeID: edge.node, EdgeProcessEpoch: edge.epoch, EdgeCarrierServerSPKISHA256: edge.pin, EdgeCarrierServerCertificateChainPEM: edge.chain, MachineIdentityPublicKey: publicKey, MachineIdentityThumbprint: thumb}
			encoded, _ := json.Marshal(binding)
			hash := sha256.Sum256(encoded)
			admission := runtimewire.Admission{Schema: runtimewire.Schema, Binding: binding, AttachmentGeneration: rowGeneration, ConfigContentHash: "sha256:" + hex.EncodeToString(hash[:]), EdgeEndpoints: edgeEndpoints(edge.endpoint, edge.tcp, edge.quic, edge.tunnelHost), EdgeAddress: edge.address, Hostname: host, RouteKind: "runtime_https_wss", RouteRevision: uint64(revision), ExpiresAt: admission.Deadline(time.Now(), s.admissionLifetime())}
			if same && connected[edge.node] {
				admission.ExpiresAt = connectedDeadline
			}
			encoded, err = json.Marshal(admission)
			if err != nil {
				return err
			}
			// While the stored admission is the same apart from its deadline, return it. A carrier that is up needs no new
			// one (connectedDeadline); one that is not up yet gets one when less than 60 % is left, and only the deadline is
			// written (the whole row is 3 KB, half of it certificates). A machine asks again 4 to 5 minutes later
			// (runtimeattachment/pacing.go in cli), with 5 to 6 of the 10 minutes left, so that check renews; at half, most
			// renewed nothing and a second one followed. Every edge answer sets its own deadline on the stored admission.
			if same && slices.Equal(previousCapabilities[edge.node], capabilities) {
				kept := admission
				kept.ExpiresAt = prior.ExpiresAt
				keptJSON, keptErr := json.Marshal(kept)
				priorJSON, priorErr := json.Marshal(prior)
				if keptErr == nil && priorErr == nil && bytes.Equal(keptJSON, priorJSON) {
					if !prior.ExpiresAt.After(time.Now().Add(s.admissionLifetime() * 6 / 10)) {
						if _, err = tx.Exec(ctx, `UPDATE runtime_carrier_attachments SET expires_at=$3 WHERE route_id=$1 AND edge_node_id=$2`, route, edge.node, admission.ExpiresAt); err != nil {
							return err
						}
						prior = admission
					}
					out.Place(i, prior)
					continue
				}
			}
			_, err = tx.Exec(ctx, `INSERT INTO runtime_carrier_attachments(route_id,machine_id,account_id,installation_generation,worker_generation,process_id,generation,edge_node_id,edge_process_epoch,public_identity_key,route_revision,session_id,preview_session_id,admission,expires_at,agent_capabilities)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$17)
ON CONFLICT(route_id,edge_node_id) DO UPDATE SET drain_until=NULL,machine_id=EXCLUDED.machine_id,account_id=EXCLUDED.account_id,installation_generation=EXCLUDED.installation_generation,worker_generation=EXCLUDED.worker_generation,process_id=EXCLUDED.process_id,generation=EXCLUDED.generation,edge_process_epoch=EXCLUDED.edge_process_epoch,public_identity_key=EXCLUDED.public_identity_key,route_revision=EXCLUDED.route_revision,session_id=EXCLUDED.session_id,preview_session_id=EXCLUDED.preview_session_id,admission=EXCLUDED.admission,expires_at=EXCLUDED.expires_at,agent_capabilities=EXCLUDED.agent_capabilities,ready=CASE WHEN $16 THEN runtime_carrier_attachments.ready ELSE false END,observed_at=CASE WHEN $16 THEN runtime_carrier_attachments.observed_at ELSE NULL END,attached_at=CASE WHEN $16 THEN runtime_carrier_attachments.attached_at ELSE now() END,ever_ready=CASE WHEN $16 THEN runtime_carrier_attachments.ever_ready ELSE false END,
previous_admission=CASE WHEN runtime_carrier_attachments.session_id<>EXCLUDED.session_id AND runtime_carrier_attachments.ready AND runtime_carrier_attachments.expires_at>now() AND runtime_carrier_attachments.edge_process_epoch=EXCLUDED.edge_process_epoch AND runtime_carrier_attachments.public_identity_key=EXCLUDED.public_identity_key AND runtime_carrier_attachments.installation_generation=EXCLUDED.installation_generation THEN runtime_carrier_attachments.admission ELSE runtime_carrier_attachments.previous_admission END,
previous_until=CASE WHEN runtime_carrier_attachments.session_id<>EXCLUDED.session_id AND runtime_carrier_attachments.ready AND runtime_carrier_attachments.expires_at>now() AND runtime_carrier_attachments.edge_process_epoch=EXCLUDED.edge_process_epoch AND runtime_carrier_attachments.public_identity_key=EXCLUDED.public_identity_key AND runtime_carrier_attachments.installation_generation=EXCLUDED.installation_generation THEN LEAST(runtime_carrier_attachments.expires_at,now()+$18::interval) ELSE runtime_carrier_attachments.previous_until END`, route, proof.MachineID, proof.UserID, request.InstallationGeneration, request.WorkerGeneration, request.ProcessID, rowGeneration, edge.node, edge.epoch, publicKey, revision, binding.SessionID, previewSessionID, encoded, admission.ExpiresAt, same, capabilities, previousCarrierGrace.String())
			if err != nil {
				return err
			}
			out.Place(i, admission)
		}
		// Keep a working active carrier during replacement, but immediately
		// retire one whose authority is no longer valid.
		if activeNode != "" {
			var valid bool
			if err = tx.QueryRow(ctx, `SELECT paperboat.runtime_carrier_valid($1,$2,$3,false)`, route, activeNode, activeEpoch).Scan(&valid); err != nil {
				return err
			}
			// An active carrier on an edge that cannot carry terminals (a customer-run one) is retired too, and so is one
			// on a node in Drain: it keeps serving what runs on it, but new terminals go to another edge.
			var terminalEdge bool
			if err = tx.QueryRow(ctx, `SELECT paperboat.node_managed_edge_eligible($1,$2,$3) AND NOT EXISTS(SELECT 1 FROM control_tunnel_nodes WHERE id=$1 AND state='draining')`, activeNode, proof.UserID, teamID).Scan(&terminalEdge); err != nil {
				return err
			}
			if !valid || !terminalEdge {
				if _, err = tx.Exec(ctx, `UPDATE runtime_carrier_attachments SET active=false WHERE route_id=$1 AND active`, route); err != nil {
					return err
				}
				activeNode, activeEpoch = "", ""
			}
		}
		// The active carrier is the route's terminal edge, so only a terminal-capable (managed) edge may be it; a
		// self-hosted-only workspace with no managed edge ready has none, and its terminals are unavailable.
		if activeNode == "" {
			for _, edge := range selected {
				if edge.terminal {
					activeNode, activeEpoch = edge.node, edge.epoch
					if _, err = tx.Exec(ctx, `UPDATE runtime_carrier_attachments SET active=true WHERE route_id=$1 AND edge_node_id=$2`, route, activeNode); err != nil {
						return err
					}
					break
				}
			}
		}
		readyAt := func(node, epoch string) (bool, error) {
			var ready bool
			err := tx.QueryRow(ctx, `SELECT paperboat.runtime_carrier_valid($1,$2,$3,true)`, route, node, epoch).Scan(&ready)
			return ready, err
		}
		activate := func(node, epoch string) error {
			if _, err := tx.Exec(ctx, `UPDATE runtime_carrier_attachments SET active=false WHERE route_id=$1 AND active`, route); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE runtime_carrier_attachments SET active=true WHERE route_id=$1 AND edge_node_id=$2 AND edge_process_epoch=$3`, route, node, epoch); err != nil {
				return err
			}
			activeNode, activeEpoch = node, epoch
			if _, err := tx.Exec(ctx, `UPDATE control_connector_generations SET state='admitted',edge_node_id=$2,version=version+1,updated_at=now() WHERE environment_id=$1 AND connector_id='runtime'`, environment, activeNode); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE control_routes SET applied_node_id=$2,applied_revision=desired_revision,applied_generation=(SELECT generation FROM control_connector_generations WHERE environment_id=$3 AND connector_id='runtime'),version=version+1,updated_at=now() WHERE id=$1`, route, activeNode, environment)
			return err
		}
		if request.ActiveEdgeNodeID != "" && (request.ActiveEdgeNodeID != activeNode || request.ActiveEdgeProcessEpoch != activeEpoch) {
			for _, edge := range selected {
				if edge.terminal && edge.node == request.ActiveEdgeNodeID && edge.epoch == request.ActiveEdgeProcessEpoch {
					ready, err := readyAt(edge.node, edge.epoch)
					if err != nil {
						return err
					}
					if ready {
						if err = activate(edge.node, edge.epoch); err != nil {
							return err
						}
					}
					break
				}
			}
		}
		// An active carrier its edge reports not ready gives way to the pair's other edge when that
		// one is ready; otherwise the machine is unreachable although one of its edges serves it.
		activeReady := false
		if activeNode != "" {
			if activeReady, err = readyAt(activeNode, activeEpoch); err != nil {
				return err
			}
		}
		if activeReady {
			// Its edge reported it before it became the active one, or before these rows were rewritten, and says it once.
			if err = syncActiveCarrier(ctx, tx, route, true); err != nil {
				return err
			}
		} else if activeNode != "" {
			for _, edge := range selected {
				if edge.node == activeNode || !edge.terminal {
					continue
				}
				other, err := readyAt(edge.node, edge.epoch)
				if err != nil {
					return err
				}
				if other {
					if err = activate(edge.node, edge.epoch); err != nil {
						return err
					}
					break
				}
			}
		}
		kept := make([]string, 0, len(selected))
		for _, edge := range selected {
			kept = append(kept, edge.node)
		}
		if err = releaseMovedCarriers(ctx, tx, route, kept); err != nil {
			return err
		}
		out.ActiveEdgeNodeID, out.ActiveEdgeProcessEpoch = activeNode, activeEpoch
		// Endpoints (previews, tunnels) ride the workspace's own edges, not the managed one that only carries terminals.
		nodes, epochs := []string{}, []string{}
		for _, edge := range selected {
			if mode == "managed-only" || !edge.terminal {
				nodes, epochs = append(nodes, edge.node), append(epochs, edge.epoch)
			}
		}
		if len(capabilities) != 0 {
			if out.EndpointsServed, err = endpoints.EdgesServeTx(ctx, tx, nodes, epochs, false); err != nil {
				return err
			}
		}
		if runtimewire.HasCapability(capabilities, runtimewire.CapabilityTunnelEndpoints) {
			if out.TunnelEndpointsServed, err = endpoints.EdgesServeTx(ctx, tx, nodes, epochs, true); err != nil {
				return err
			}
		}
		return endpoints.SyncAgentTunnelsTx(ctx, tx, proof.MachineID)
	})
	diagnostics.Stage(ctx, "attach_tx")
	return out, err
}

// releaseMovedCarriers ends a route's carriers on edges the machine no longer uses (kept are the ones it does). A
// serving one drains: its admission says so, and what is open there may finish within DrainLimit, while every
// check that ends a live carrier (revoked, removed, suspended) still ends it at once. The others go now. A node in its own
// Drain keeps its carriers unmarked until its deadline.
func releaseMovedCarriers(ctx context.Context, tx *db.Tx, route string, kept []string) error {
	const moved = ` WHERE a.route_id=$1 AND NOT a.active AND a.edge_node_id<>ALL($2::text[])
 AND NOT EXISTS (SELECT 1 FROM control_tunnel_nodes n WHERE n.id=a.edge_node_id AND n.state='draining' AND n.drain_deadline>now())`
	if _, err := tx.Exec(ctx, `UPDATE runtime_carrier_attachments a SET drain_until=now()+$3::interval,expires_at=now()+$3::interval,
 admission=jsonb_set(a.admission,'{draining}','true')`+moved+` AND a.drain_until IS NULL AND a.ready
 AND paperboat.runtime_carrier_valid(a.route_id,a.edge_node_id,a.edge_process_epoch,false)`, route, kept, runtimewire.DrainLimit.String()); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM runtime_carrier_attachments a`+moved+`
 AND (a.drain_until IS NULL OR NOT paperboat.runtime_carrier_valid(a.route_id,a.edge_node_id,a.edge_process_epoch,false))`, route, kept)
	return err
}

// refuseWhileReconnecting answers ErrUnavailable (503, retryable: the edge keeps what it holds) to a pull that
// arrived before the reconnecting edge process's heartbeat. The request verifier only lets a ready node with a
// heartbeat under 2 minutes old this far; runtime_carrier_valid and the endpoint admissions want it under 30 s,
// so in between they would answer the edge without its carriers (or as removals) and it would drop serving
// routes (L42, staging drill F21-17). The refusal ends with the edge's next heartbeat, or at the verifier's
// 2 minutes, after which the edge is refused as unknown until it heartbeats again.
//
// draining says that anything but a plain ready node asked: one whose carriers end at a moment nothing writes.
func (s *Service) refuseWhileReconnecting(ctx context.Context, edge previewattachment.PreviewEdgeIdentity) (draining bool, err error) {
	var serving, fresh, registered bool
	err = s.DB.Pool().QueryRow(ctx, `SELECT coalesce(bool_and(n.state='ready' AND n.ready AND n.drain_deadline IS NULL),false),coalesce(bool_and(n.last_heartbeat_at>now()-interval '30 seconds'),false),coalesce(bool_and(n.registry_expires_at>now()),false)
 FROM control_tunnel_nodes n WHERE n.id=$1 AND n.process_epoch=$2`, edge.NodeID, edge.ProcessEpoch).Scan(&serving, &fresh, &registered)
	if err != nil {
		return false, err
	}
	if serving && !fresh {
		return false, ErrUnavailable
	}
	return !serving || !registered, nil
}

// beginPull checks a carrier pull and records what the edge serves.
func (s *Service) beginPull(ctx context.Context, edge previewattachment.PreviewEdgeIdentity, capabilities []string) (draining bool, err error) {
	if !runtimewire.ValidEdgeCapabilities(capabilities) {
		return false, ErrInvalid
	}
	if draining, err = s.refuseWhileReconnecting(ctx, edge); err != nil || len(capabilities) == 0 {
		return draining, err
	}
	return draining, endpoints.RecordEdgeServes(ctx, s.DB.Pool(), edge.NodeID, edge.ProcessEpoch, runtimewire.HasCapability(capabilities, runtimewire.CapabilityTunnelEndpoints))
}

// Pull returns the edge's complete runtime snapshot: the runtime route admissions and, for an edge
// that advertised runtimewire.CapabilityEndpoints, the endpoint routes riding on those carriers.
func (s *Service) Pull(ctx context.Context, edge previewattachment.PreviewEdgeIdentity, capabilities []string) ([]runtimewire.Admission, error) {
	if _, err := s.beginPull(ctx, edge, capabilities); err != nil {
		return nil, err
	}
	rows, err := s.DB.Pool().Query(ctx, `SELECT admission FROM runtime_carrier_attachments WHERE edge_node_id=$1 AND edge_process_epoch=$2 AND route_id IN (SELECT paperboat.runtime_carriers_valid($1,$2,false)) ORDER BY route_id`, edge.NodeID, edge.ProcessEpoch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []runtimewire.Admission{}
	totalBytes := 0
	for rows.Next() {
		var raw []byte
		var a runtimewire.Admission
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		totalBytes += len(raw)
		if totalBytes > connectorprotocol.MaximumSnapshotBytes {
			return nil, ErrUnavailable
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		a.ExpiresAt = admission.Deadline(time.Now(), s.admissionLifetime())
		out = append(out, a)
	}
	// An edge taking endpoint deltas gets its endpoint routes only from the endpoint pull.
	if err := rows.Err(); err != nil || len(capabilities) == 0 || runtimewire.HasCapability(capabilities, runtimewire.CapabilityEndpointDeltas) {
		return out, err
	}
	routes, err := endpoints.EdgeAdmissions(ctx, s.DB.Pool(), edge.NodeID, edge.ProcessEpoch, admission.Deadline(time.Now(), s.admissionLifetime()))
	if err != nil {
		return nil, err
	}
	return append(out, routes...), nil
}

// previousCarrierGrace bounds how long a carrier a worker handover replaced stays authorized next to the new one,
// the edge's own bound for it (tunnel datacarrier supersededGrace): the old worker serves until the new one does.
const previousCarrierGrace = 30 * time.Second

// PullEndpoints returns the endpoint route admissions of the edge's snapshot (the routes of the
// agents' runtime carriers on this edge). An edge with CapabilityEndpointDeltas gets them grouped by
// carrier in pages of endpointPageRows (page continues one answer), and given a cursor only what
// changed since it; every answer carries the next cursor. Other edges get the full set as before.
// A delta pull with wait > 0 and nothing to report is held up to wait for a write to one of the edge's
// assignments (migration 376 notifies 'edge:<node>'), so a new route reaches every edge at once instead
// of at each edge's next poll. Prior art: headscale hscontrol/poll.go serveLongPoll.
func (s *Service) PullEndpoints(ctx context.Context, edge previewattachment.PreviewEdgeIdentity, capabilities []string, since, page string, wait time.Duration) (runtimewire.Snapshot, error) {
	if !runtimewire.HasCapability(capabilities, runtimewire.CapabilityEndpoints) || !runtimewire.ValidEdgeCapabilities(capabilities) {
		return runtimewire.Snapshot{}, ErrInvalid
	}
	if _, err := s.refuseWhileReconnecting(ctx, edge); err != nil {
		return runtimewire.Snapshot{}, err
	}
	out := runtimewire.Snapshot{Schema: runtimewire.Schema}
	if !runtimewire.HasCapability(capabilities, runtimewire.CapabilityEndpointDeltas) {
		if page != "" {
			return runtimewire.Snapshot{}, ErrInvalid
		}
		if err := endpoints.RecordEdgeServes(ctx, s.DB.Pool(), edge.NodeID, edge.ProcessEpoch, runtimewire.HasCapability(capabilities, runtimewire.CapabilityTunnelEndpoints)); err != nil {
			return runtimewire.Snapshot{}, err
		}
		routes, err := endpoints.EdgeAdmissions(ctx, s.DB.Pool(), edge.NodeID, edge.ProcessEpoch, admission.Deadline(time.Now(), s.admissionLifetime()))
		if err != nil {
			return runtimewire.Snapshot{}, err
		}
		out.Complete, out.Admissions = true, &routes
		return out, nil
	}
	var watch *machineevents.Watch
	if wait > 0 && page == "" && s.Events != nil {
		// Subscribe before reading, so a write between the read and the wait still wakes it.
		watch = s.Events.Watch(EdgeEventKey(edge.NodeID))
		defer watch.Close()
	}
	answer, err := s.endpointDelta(ctx, edge, capabilities, since, page, endpointDeltaOverlap)
	deadline := time.Now().Add(wait)
	for {
		if watch == nil || err != nil || answer.Complete {
			return answer, err
		}
		hold, overlapOnly := time.Until(deadline), false
		if !quietEndpointAnswer(answer) {
			// The answer re-reads the last endpointDeltaOverlap for transactions that committed late, so a recent
			// change repeats in every answer for 10 s. Without the overlap, nothing new: hold briefly (a new write
			// still wakes it at once) instead of answering back to back.
			exact, exactErr := s.endpointDelta(ctx, edge, capabilities, since, page, 0)
			if exactErr != nil || exact.Complete || !quietEndpointAnswer(exact) {
				return answer, exactErr
			}
			hold, overlapOnly = min(hold, endpointOverlapHold), true
		}
		if hold <= 0 {
			return answer, nil
		}
		woken, waitErr := watch.Wait(ctx, hold)
		if waitErr != nil {
			return runtimewire.Snapshot{}, waitErr
		}
		if !woken && overlapOnly {
			// Nothing written during the brief overlap hold: the answer read before still holds (a third read per
			// 500 ms would triple the endpoint pull's queries in the 10 s after every change).
			return answer, nil
		}
		// Read again after a timeout too: the answer carries a fresh cursor and expiry. A wake that finds nothing
		// for this edge yet (the notified write is not visible to this read) goes back to waiting.
		answer, err = s.endpointDelta(ctx, edge, capabilities, since, page, endpointDeltaOverlap)
		if !woken {
			return answer, err
		}
	}
}

// EdgeEventKey is the machineevents key an edge's held endpoint pull waits on (migration 376).
func EdgeEventKey(nodeID string) string { return "edge:" + nodeID }

// quietEndpointAnswer reports whether a delta answer carries nothing for the edge to act on.
func quietEndpointAnswer(a runtimewire.Snapshot) bool {
	return len(a.RemovedRouteIDs) == 0 && a.TunnelsChangedAt == "" && a.Next == "" && (a.Carriers == nil || len(*a.Carriers) == 0)
}

// endpointDelta answers one endpoint pull of an edge with CapabilityEndpointDeltas: a page of the full set, or
// the changes since the cursor minus overlap.
func (s *Service) endpointDelta(ctx context.Context, edge previewattachment.PreviewEdgeIdentity, capabilities []string, since, page string, overlap time.Duration) (runtimewire.Snapshot, error) {
	// Every read, including the one after a held wait: a heartbeat that lapsed meanwhile would turn the edge's own
	// carriers into removals.
	if _, err := s.refuseWhileReconnecting(ctx, edge); err != nil {
		return runtimewire.Snapshot{}, err
	}
	expires := admission.Deadline(time.Now(), s.admissionLifetime())
	out := runtimewire.Snapshot{Schema: runtimewire.Schema}
	after, err := decodeEndpointPage(page)
	if err != nil {
		return runtimewire.Snapshot{}, ErrInvalid
	}
	var now time.Time
	if err := s.DB.Pool().QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return runtimewire.Snapshot{}, err
	}
	out.Cursor = now.UTC().Format(time.RFC3339Nano)
	cursor, parseErr := time.Parse(time.RFC3339Nano, since)
	var routes []runtimewire.Admission
	var removed []string
	var last endpoints.Position
	if parseErr != nil || now.Sub(cursor) >= endpointDeltaWindow {
		if page == "" {
			if err := endpoints.RecordEdgeServes(ctx, s.DB.Pool(), edge.NodeID, edge.ProcessEpoch, runtimewire.HasCapability(capabilities, runtimewire.CapabilityTunnelEndpoints)); err != nil {
				return runtimewire.Snapshot{}, err
			}
		}
		out.Complete = true
		routes, last, err = endpoints.EdgeAdmissionsPage(ctx, s.DB.Pool(), edge.NodeID, edge.ProcessEpoch, after, expires, endpointPageRows-1)
	} else {
		routes, removed, last, err = endpoints.EdgeAdmissionsChanged(ctx, s.DB.Pool(), edge.NodeID, edge.ProcessEpoch, cursor.Add(-overlap), after, expires, endpointPageRows-1)
		out.RemovedRouteIDs, out.ExpiresAt = removed, &expires
		if err == nil && len(removed) != 0 {
			logRemovals(ctx, s.DB.Pool(), edge, removed)
		}
		if err == nil && page == "" {
			var changed time.Time
			if changed, err = endpoints.TunnelsChangedAt(ctx, s.DB.Pool(), edge.NodeID, edge.ProcessEpoch, cursor.Add(-overlap)); !changed.IsZero() {
				out.TunnelsChangedAt = changed.UTC().Format(time.RFC3339Nano)
			}
		}
	}
	if err != nil {
		return runtimewire.Snapshot{}, err
	}
	// The queries return at most endpointPageRows rows: a full page may continue.
	if len(routes)+len(removed) >= endpointPageRows {
		out.Next = encodeEndpointPage(last)
	}
	carriers := runtimewire.GroupEndpointAdmissions(routes)
	if carriers == nil {
		carriers = []runtimewire.EndpointCarrier{}
	}
	out.Carriers = &carriers
	return out, nil
}

// endpointPageRows bounds one endpoint answer page: even with every row on its own carrier (~2 KB
// each) a page stays near 1 MB. A variable only so a test can page small sets.
var endpointPageRows = 500

func encodeEndpointPage(p endpoints.Position) string {
	return base64.RawURLEncoding.EncodeToString([]byte(p.Session + "\x00" + p.Route))
}

func decodeEndpointPage(page string) (endpoints.Position, error) {
	if page == "" {
		return endpoints.Position{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(page)
	if err != nil || len(raw) > 512 {
		return endpoints.Position{}, ErrInvalid
	}
	session, route, ok := strings.Cut(string(raw), "\x00")
	if !ok || session == "" || route == "" {
		return endpoints.Position{}, ErrInvalid
	}
	return endpoints.Position{Session: session, Route: route}, nil
}

const (
	// endpointDeltaOverlap re-reads changes committed by transactions still open at the previous
	// answer: a row's changed_at is taken when it is written, not when it commits.
	endpointDeltaOverlap = 10 * time.Second
	// endpointDeltaWindow: an older cursor gets a full answer.
	endpointDeltaWindow = 10 * time.Minute
	// endpointOverlapHold is how long a pull whose answer only repeats the overlap is held: the old poll rate.
	endpointOverlapHold = 500 * time.Millisecond
)

// StaleObservations is an Observe whose other observations were stored: these routes' were not, because their carrier or
// assignment was replaced or is not valid yet. The edge reports them again. It is ErrStale.
type StaleObservations struct{ Routes []string }

func (e StaleObservations) Error() string        { return "runtime carrier observations are stale" }
func (e StaleObservations) Is(target error) bool { return target == ErrStale }

// Observe stores what an edge says about its carriers and endpoint routes. An edge sends what changed since its last report
// (and everything now and then), so an empty report only says that it still reports.
func (s *Service) Observe(ctx context.Context, edge previewattachment.PreviewEdgeIdentity, observations []runtimewire.Observation) error {
	// A stale observation (its carrier was replaced) must not roll back the
	// report of the edge's other carriers: those commit, then the edge hears which were not stored.
	// Read committed: every write below is fenced by its own WHERE (generation,
	// session, edge epoch, active), and serializable predicate locks on these hot
	// rows made reports from both edges fail against heartbeats and attachments.
	var stale []string
	if _, err := s.DB.Pool().Exec(ctx, `UPDATE control_tunnel_nodes SET carriers_reported_at=now() WHERE id=$1 AND process_epoch=$2 AND carriers_reported_at<now()-interval '30 seconds'`, edge.NodeID, edge.ProcessEpoch); err != nil {
		return err
	}
	if len(observations) == 0 {
		return nil
	}
	var down map[string][]string // account -> tunnels a lost carrier just made not ready
	err := s.DB.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		stale, down = nil, nil
		seen := map[string]bool{}
		ids := make([]string, 0, len(observations))
		for _, o := range observations {
			if connectorprotocol.ValidateIdentifier(o.RouteID) != nil || connectorprotocol.ValidateIdentifier(o.SessionID) != nil || o.AttachmentGeneration == 0 || seen[o.RouteID] {
				return ErrInvalid
			}
			seen[o.RouteID] = true
			ids = append(ids, o.RouteID)
		}
		// Two reads for the whole page instead of two per observation (F21-45): which routes are
		// endpoint routes, and each carrier's stored state. Writes below stay fenced by their own WHERE.
		endpointRoutes, err := endpointRouteSet(ctx, tx, ids)
		if err != nil {
			return err
		}
		states, err := carrierStates(ctx, tx, edge, observations)
		if err != nil {
			return err
		}
		for _, o := range observations {
			if endpointRoutes[o.RouteID] {
				continue
			}
			// An unchanged one is only read; that its edge still reports is the node's carriers_reported_at.
			state, found := states[o.RouteID]
			if !found {
				stale = append(stale, o.RouteID)
				continue
			}
			active, unchanged := state.active, state.set && state.ready == o.Ready && (!o.Ready || state.everReady)
			if !unchanged {
				err := tx.QueryRow(ctx, `UPDATE runtime_carrier_attachments SET ready=$6,ever_ready=ever_ready OR $6,observed_at=now(),expires_at=CASE WHEN drain_until IS NOT NULL THEN expires_at WHEN $6 THEN $7 ELSE $8 END WHERE route_id=$1 AND generation=$2 AND session_id=$3 AND edge_node_id=$4 AND edge_process_epoch=$5 AND (NOT $6 OR paperboat.runtime_carrier_valid(route_id,edge_node_id,edge_process_epoch,false)) RETURNING active`, o.RouteID, o.AttachmentGeneration, o.SessionID, edge.NodeID, edge.ProcessEpoch, o.Ready, connectedDeadline, admission.Deadline(time.Now(), s.admissionLifetime())).Scan(&active)
				if errors.Is(err, pgx.ErrNoRows) {
					stale = append(stale, o.RouteID)
					continue
				}
				if err != nil {
					return err
				}
			}
			if !o.Ready {
				// The carrier to this edge is down: no endpoint route rides on it until it is back.
				if down, err = markCarrierDown(ctx, tx, edge, o.SessionID, down); err != nil {
					return err
				}
			}
			if !active || unchanged && !state.drifted {
				continue
			}
			// The route and connector rows follow the active attachment's readiness.
			if err := syncActiveCarrier(ctx, tx, o.RouteID, o.Ready); err != nil {
				return err
			}
		}
		// After the carriers: an endpoint route is ready only on a carrier that is.
		for _, o := range observations {
			if !endpointRoutes[o.RouteID] {
				continue
			}
			_, stored, err := endpoints.ObserveTx(ctx, tx, edge.NodeID, edge.ProcessEpoch, o, 0)
			if err != nil {
				return err
			}
			if !stored {
				stale = append(stale, o.RouteID)
			}
		}
		return nil
	})
	if err == nil {
		s.refreshDownTunnels(ctx, down)
	}
	if err == nil && len(stale) != 0 {
		return StaleObservations{stale}
	}
	return err
}

// syncActiveCarrier makes a route's connector and route rows say what its active carrier's readiness is; they are written
// only when they differ (a route recreated by an update starts unapplied while its carrier is already ready).
// Existing browser consumers retain their generation checks. Their queries additionally require a current observed
// attachment, so legacy observation writers cannot create readiness without a real carrier.
func syncActiveCarrier(ctx context.Context, tx *db.Tx, route string, ready bool) error {
	if _, err := tx.Exec(ctx, `UPDATE control_connector_generations c SET state=CASE WHEN $2 THEN 'admitted' ELSE 'pending' END,edge_node_id=CASE WHEN $2 THEN a.edge_node_id ELSE NULL END,version=c.version+1,updated_at=now() FROM runtime_carrier_attachments a,control_routes r WHERE a.route_id=$1 AND a.active AND r.id=a.route_id AND c.environment_id=r.environment_id AND c.connector_id='runtime' AND c.machine_id=a.machine_id
 AND (c.state,c.edge_node_id) IS DISTINCT FROM (CASE WHEN $2 THEN 'admitted' ELSE 'pending' END,CASE WHEN $2 THEN a.edge_node_id ELSE NULL END)`, route, ready); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE control_routes r SET applied_node_id=CASE WHEN $2 THEN a.edge_node_id ELSE NULL END,applied_revision=CASE WHEN $2 THEN a.route_revision ELSE 0 END,applied_generation=CASE WHEN $2 THEN c.generation ELSE 0 END,version=r.version+1,updated_at=now() FROM runtime_carrier_attachments a,control_connector_generations c WHERE r.id=$1 AND a.route_id=r.id AND a.active AND c.environment_id=r.environment_id AND c.connector_id='runtime' AND c.machine_id=a.machine_id
 AND (r.applied_node_id,r.applied_revision,r.applied_generation) IS DISTINCT FROM (CASE WHEN $2 THEN a.edge_node_id ELSE NULL END,CASE WHEN $2 THEN a.route_revision ELSE 0 END,CASE WHEN $2 THEN c.generation ELSE 0 END)`, route, ready)
	return err
}

// markCarrierDown clears the edge readiness of every endpoint route riding on the lost carrier session
// and adds the affected tunnels to down (account -> tunnel ids).
func markCarrierDown(ctx context.Context, tx *db.Tx, edge previewattachment.PreviewEdgeIdentity, sessionID string, down map[string][]string) (map[string][]string, error) {
	rows, err := tx.Query(ctx, `WITH down AS (
UPDATE endpoint_edge_assignments SET observed_ready=false,observed_at=now() WHERE edge_node_id=$1 AND edge_process_epoch=$2 AND carrier_session_id=$3 AND observed_ready RETURNING endpoint_id
) SELECT DISTINCT e.account_id,e.tunnel_id FROM down d JOIN endpoints e ON e.id=d.endpoint_id WHERE e.kind='tunnel' AND e.tunnel_id IS NOT NULL ORDER BY 1,2`, edge.NodeID, edge.ProcessEpoch, sessionID)
	if err != nil {
		return down, err
	}
	defer rows.Close()
	for rows.Next() {
		var account, tunnel string
		if err := rows.Scan(&account, &tunnel); err != nil {
			return down, err
		}
		if down == nil {
			down = map[string][]string{}
		}
		down[account] = append(down[account], tunnel)
	}
	return down, rows.Err()
}

// refreshDownTunnels recomputes the summary of tunnels a lost carrier made not ready, so the console stops
// showing Healthy within one edge report. It runs in its own transaction after the observation committed:
// RefreshHealth locks tunnels then operations, the reverse of the observation's assignment rows, and a
// tunnel mutation takes tunnels before assignments, so doing it inside the observe tx could deadlock.
// A failure is only logged; the periodic sweep and the next route observation refresh it anyway.
func (s *Service) refreshDownTunnels(ctx context.Context, down map[string][]string) {
	if s.CarrierDown == nil || len(down) == 0 {
		return
	}
	accounts := make([]string, 0, len(down))
	for account := range down {
		accounts = append(accounts, account)
	}
	sort.Strings(accounts)
	for _, account := range accounts {
		tunnels := down[account]
		sort.Strings(tunnels)
		if err := s.DB.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			return s.CarrierDown(ctx, tx, account, tunnels)
		}); err != nil {
			slog.Warn("carrier_down_health_refresh_failed", "account_id", account, "tunnels", len(tunnels), "error", err.Error())
		}
	}
}

type carrierState struct{ active, ready, set, everReady, drifted bool }

func endpointRouteSet(ctx context.Context, tx *db.Tx, ids []string) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `SELECT id FROM endpoint_routes WHERE id=ANY($1::text[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// carrierStates reads the stored state of every reported carrier; a missing route is stale. drifted says that the
// connector or route row of an active carrier does not match the readiness reported for it.
func carrierStates(ctx context.Context, tx *db.Tx, edge previewattachment.PreviewEdgeIdentity, observations []runtimewire.Observation) (map[string]carrierState, error) {
	ids, generations, sessions, ready := make([]string, len(observations)), make([]int64, len(observations)), make([]string, len(observations)), make([]bool, len(observations))
	for i, o := range observations {
		ids[i], generations[i], sessions[i], ready[i] = o.RouteID, int64(o.AttachmentGeneration), o.SessionID, o.Ready
	}
	rows, err := tx.Query(ctx, `SELECT a.route_id,a.active,coalesce(a.ready,false),a.ready IS NOT NULL,a.ever_ready,
 a.active AND EXISTS(SELECT 1 FROM control_routes r JOIN control_connector_generations c ON c.environment_id=r.environment_id AND c.connector_id='runtime' AND c.machine_id=a.machine_id WHERE r.id=a.route_id
  AND CASE WHEN o.ready THEN (c.state,c.edge_node_id,r.applied_node_id,r.applied_revision,r.applied_generation) IS DISTINCT FROM ('admitted',a.edge_node_id,a.edge_node_id,a.route_revision,c.generation)
   ELSE (c.state,c.edge_node_id,r.applied_node_id,r.applied_revision,r.applied_generation) IS DISTINCT FROM ('pending',NULL,NULL,0,0) END)
FROM unnest($1::text[],$2::bigint[],$3::text[],$6::bool[]) o(route_id,generation,session_id,ready)
JOIN runtime_carrier_attachments a ON a.route_id=o.route_id AND a.generation=o.generation AND a.session_id=o.session_id AND a.edge_node_id=$4 AND a.edge_process_epoch=$5`, ids, generations, sessions, edge.NodeID, edge.ProcessEpoch, ready)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]carrierState{}
	for rows.Next() {
		var id string
		var st carrierState
		if err := rows.Scan(&id, &st.active, &st.ready, &st.set, &st.everReady, &st.drifted); err != nil {
			return nil, err
		}
		out[id] = st
	}
	return out, rows.Err()
}

func newCarrierSessionID(random io.Reader) (string, error) {
	id, err := uuid.NewRandomFromReader(random)
	if err != nil {
		return "", err
	}
	return "session_" + id.String(), nil
}

// Tunnels returns the calling machine's tunnels on the endpoint engine with their active config
// snapshots: what its agent serves on its runtime carriers.
func (s *Service) Tunnels(ctx context.Context, proof previewattachment.MachineProof, request runtimewire.TunnelsRequest) ([]runtimewire.EngineTunnel, error) {
	if proof.Validate() != nil || request.OperationID != proof.OperationID {
		return nil, ErrInvalid
	}
	rows, err := s.DB.Pool().Query(ctx, `SELECT g.tunnel_id,g.generation,'sha256:'||encode(g.content_hash,'hex'),convert_from(g.snapshot,'UTF8'),
 COALESCE((SELECT jsonb_object_agg(r.id,r.generation) FROM tunnel_routes r WHERE r.tunnel_id=t.id AND r.desired_state='active' AND r.deleted_at IS NULL),'{}'::jsonb)::text
FROM endpoints e JOIN tunnel_config_generations g ON g.tunnel_id=e.tunnel_id AND g.activation_state='active'
JOIN tunnels t ON t.id=e.tunnel_id AND t.account_id=$2 AND t.created_by_host_id=$1
WHERE e.kind='tunnel' AND e.agent_machine_id=$1 AND e.desired_state='active'
ORDER BY g.tunnel_id`, proof.MachineID, proof.UserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []runtimewire.EngineTunnel{}
	for rows.Next() {
		var tunnel runtimewire.EngineTunnel
		var generation int64
		var snapshot, routeGenerations string
		if err := rows.Scan(&tunnel.TunnelID, &generation, &tunnel.ConfigContentHash, &snapshot, &routeGenerations); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(routeGenerations), &tunnel.RouteGenerations); err != nil {
			return nil, err
		}
		tunnel.ConfigGeneration, tunnel.Snapshot = uint64(generation), json.RawMessage(snapshot)
		out = append(out, tunnel)
	}
	return out, rows.Err()
}

// edgeSelectQuery reads up to 32 live edges for a machine, its preferred ones first, then its workspace's primary
// region before the backup, then spread by machine so one region's nodes share a fleet. Managed edges are limited to the
// serving set (edgeset.ServingNodes), the same nodes the wildcard DNS names publish, so a visitor never lands on a node
// this machine holds no carrier to; the order only decides which carrier is first. It locks no node row: every edge
// heartbeats its row every few seconds, and a serializable transaction that locks (FOR SHARE) a row changed after its
// snapshot fails with 40001, so attaches lost to heartbeats (13 of the 70 serialization failures in 30 min on prod,
// 2026-11-20). A node that drains or goes offline right after it is chosen is the case of an edge failing after an
// attach: the drain grace and the machine's carrier failover re-attach it. Prior art: Teleport agents pick proxies
// from heartbeat records without locking them (lib/reversetunnel/agentpool.go); Headscale clients choose a DERP region
// from the map it serves (hscontrol/derp/derp.go).
func edgeSelectQuery(eligible string) string {
	return `SELECT n.id,n.process_epoch,coalesce(n.region,''),n.carrier_endpoint_host,coalesce(n.endpoint_host,''),n.carrier_endpoint_tcp_port,n.carrier_endpoint_quic_port,n.carrier_server_spki_sha256,n.carrier_server_certificate_chain_pem,` + selfhost.TunnelHostSQL("n") + `,paperboat.own_edge_address_v1(n.id)
FROM control_tunnel_nodes n LEFT JOIN machine_edge_placements p ON p.machine_id=$3 AND p.account_id=$1
AND p.installation_generation=$4 AND p.worker_generation=$5 AND p.observed_at>now()-interval '2 minutes'
LEFT JOIN workspace_edge_sets ws ON ws.scope_kind=CASE WHEN $6::text IS NULL THEN 'account' ELSE 'team' END AND ws.scope_id=COALESCE($6::text,$1)
WHERE n.ready AND n.state='ready' AND n.roles @> ARRAY['edge']::text[]
AND n.transports @> ARRAY['http2','http3']::text[] AND n.last_heartbeat_at>now()-interval '30 seconds' AND n.registry_expires_at>now()
AND n.capacity_observed_at>now()-interval '30 seconds'
AND (n.drain_deadline IS NULL OR n.drain_deadline>now()) AND ` + eligible + ` AND ` + edgeset.ServingOnly + `
AND n.carrier_endpoint_host IS NOT NULL AND n.carrier_endpoint_tcp_port IS NOT NULL AND n.carrier_endpoint_quic_port IS NOT NULL
AND n.carrier_server_spki_sha256 IS NOT NULL AND n.carrier_server_certificate_chain_pem IS NOT NULL
ORDER BY CASE WHEN n.id=p.primary_node_id AND n.process_epoch=p.primary_process_epoch THEN 0
WHEN n.id=p.secondary_node_id AND n.process_epoch=p.secondary_process_epoch THEN 1
WHEN n.id=$2 THEN 2 ELSE 3 END,coalesce(array_position(ws.regions,n.region),9),hashtextextended($3||n.id,0),n.id LIMIT 32`
}

// edgeSetBuilders lets one attach per workspace build the workspace's edge set; the rest wait in memory.
var edgeSetBuilders keyedlock.Locks

// ensureEdgeSet makes the workspace's edge set exist before the attach transaction, one builder at a time. Building it
// reads every usable edge's eligibility, which the other machines' attaches write: inside the attach, and when every
// attach of a new fleet built it at once, builders and attaches aborted each other (50 machines at once: 328
// serialization failures, 214 of them on usableEdgesSQL, and one attach out of retries). The waiters then find the
// set with one read.
func (s *Service) ensureEdgeSet(ctx context.Context, proof previewattachment.MachineProof) error {
	var team sql.NullString
	var exists bool
	// One read for the common case, a workspace whose set exists: no transaction and no builder lock, so the attaches of
	// one account do not queue behind each other (the attach p95 rose 88 -> 127 ms with a transaction per attach).
	err := s.DB.SQL().QueryRowContext(ctx, `SELECT m.owner_team_id,
EXISTS(SELECT 1 FROM workspace_edge_sets s WHERE s.scope_kind=CASE WHEN m.owner_team_id IS NULL THEN 'account' ELSE 'team' END AND s.scope_id=COALESCE(m.owner_team_id,m.user_id))
FROM user_machines m WHERE m.id=$1 AND m.user_id=$2`, proof.MachineID, proof.UserID).Scan(&team, &exists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // the attach transaction reports the machine
	}
	if err != nil || exists {
		return err
	}
	scope := edgeset.Scope{Kind: "account", ID: proof.UserID, Account: proof.UserID}
	if team.Valid {
		scope.Kind, scope.ID = "team", team.String
	}
	unlock, err := edgeSetBuilders.Lock(ctx, scope.Kind+":"+scope.ID)
	if err != nil {
		return err
	}
	defer unlock()
	return s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return edgeset.EnsureTx(ctx, tx, scope, time.Now().UTC())
	})
}

// logRemovals logs why each route a delta answers as removed is not live (diagnosis of a preview
// that went 404 right after it was ready, 2026-11-21). A failed lookup is logged, never returned. Every stopped preview and
// tunnel is a removal, so both the lines and the query behind them are for debugging only.
func logRemovals(ctx context.Context, q endpoints.Querier, edge previewattachment.PreviewEdgeIdentity, removed []string) {
	if !slog.Default().Enabled(ctx, slog.LevelDebug) {
		return
	}
	reasons, err := endpoints.RemovalReasons(ctx, q, edge.NodeID, edge.ProcessEpoch, removed)
	if err != nil {
		slog.Warn("endpoint_removal_reason_failed", "edge_node_id", edge.NodeID, "error", err.Error())
		return
	}
	// The first removalLogDetail with ids, then one summary: an edge restart can remove thousands.
	counts := map[string]int{}
	for i, route := range removed {
		reason := reasons[route]
		if reason == "" {
			reason = "assignment_gone" // the row was deleted: nothing left to evaluate
		}
		counts[reason]++
		if i < removalLogDetail {
			slog.Debug("endpoint_route_removed", "edge_node_id", edge.NodeID, "route_id", route, "reason", reason)
		}
	}
	if len(removed) > removalLogDetail {
		slog.Debug("endpoint_route_removed", "edge_node_id", edge.NodeID, "removed_count", len(removed), "reasons", counts)
	}
}

// removalLogDetail is how many removals of one pull are logged with their ids.
const removalLogDetail = 10

// edgeEndpoints are the carrier URLs of one edge: h2 and h3 at its carrier endpoint, then, for an edge with a published
// carrier-tunnel name, the HTTPS tunnel (carriertunnel.URL) a machine falls back to when a TLS-inspecting firewall
// blocks the other two. The tunnel carries the same pinned mTLS, so it adds no trust.
func edgeEndpoints(host string, tcp, quic int64, tunnelHost string) []string {
	out := []string{"h2://" + net.JoinHostPort(host, fmt.Sprint(tcp)), "h3://" + net.JoinHostPort(host, fmt.Sprint(quic))}
	if tunnelHost == "" {
		return out
	}
	tunnel, err := carriertunnel.URL(tunnelHost, carriertunnel.TargetEdge)
	if err != nil {
		slog.Warn("runtime attachment omits an invalid carrier tunnel name", "host", tunnelHost, "error", err)
		return out
	}
	return append(out, tunnel)
}
