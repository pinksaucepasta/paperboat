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
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/carrierauth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeplacement"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/keyedlock"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/machinelatency"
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

func validRequest(p carrierauth.MachineProof, r runtimewire.Request) bool {
	return p.Validate() == nil && runtimewire.ValidCapabilities(r.Capabilities) && r.OperationID == p.OperationID && connectorprotocol.ValidateOpaqueEpoch(r.ProcessID) == nil && r.WorkerGeneration > 0 && r.WorkerGeneration <= 1<<62 && r.InstallationGeneration == p.InstallationGeneration && r.RuntimeListenPort >= 1024 && r.RuntimeListenPort <= 65535 && ((r.ActiveEdgeNodeID == "" && r.ActiveEdgeProcessEpoch == "") || (connectorprotocol.ValidateIdentifier(r.ActiveEdgeNodeID) == nil && connectorprotocol.ValidateOpaqueEpoch(r.ActiveEdgeProcessEpoch) == nil))
}

// admissionLifetime is the unsigned carrier admission's lifetime.
func (s *Service) admissionLifetime() time.Duration {
	if s.AdmissionLifetime == 0 {
		return DefaultAdmissionLifetime
	}
	return s.AdmissionLifetime
}

func (s *Service) Attach(ctx context.Context, proof carrierauth.MachineProof, request runtimewire.Request) (runtimewire.HostAdmission, error) {
	var out runtimewire.HostAdmission
	if !validRequest(proof, request) {
		return out, ErrInvalid
	}
	// The machine's write lock, before the transaction: two attaches of one machine, or an attach and a tunnel create,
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
	if len(request.EdgeLatency) > 0 {
		if err := s.placeByFirstReport(ctx, proof, request.EdgeLatency); err != nil {
			return out, err
		}
	}
	s.ensureTeamEdgeSets(ctx, proof)
	diagnostics.Stage(ctx, "attach_edge_set")
	// READ COMMITTED with explicit row locks (NetBird's model, management/server/store): every read the attach decides on
	// is either locked (the machine and route FOR UPDATE, its account and environment FOR SHARE, its own carrier rows FOR
	// UPDATE) or this machine's own rows, which LockMachine orders. Under SERIALIZABLE, 50 machines of one account
	// attaching at once aborted each other on index-page predicate locks over rows they did not share (211 retries).
	err := s.DB.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var route, environment, host, managedHost, publicKey, mode, workspaceAccount string
		var revision int64
		var teamID sql.NullString
		// Serialize attachment renewal/replacement with machine generation changes and revocation (m), and with other
		// attaches of the route from any server process (r); a suspension of the account or an environment change waits
		// for the attach, or the attach for it, and then sees it (u, e).
		err := tx.QueryRow(ctx, `SELECT r.id,r.environment_id,r.public_host,r.desired_revision,m.public_identity_key,m.owner_team_id,r.managed_public_host,paperboat.workspace_edge_mode(m.user_id,m.owner_team_id),`+workspaceAccountSQL+`
FROM user_machines m JOIN users u ON u.id=m.user_id JOIN control_environments e ON e.id=m.environment_id
JOIN control_routes r ON r.environment_id=e.id AND r.connector_id='runtime' AND r.kind='runtime_https_wss'
WHERE m.id=$1 AND m.user_id=$2 AND m.installation_generation=$3 AND m.worker_generation=$4
AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state='occupied' AND (u.status='active' OR m.owner_team_id IS NOT NULL)
AND e.desired_state='active' AND r.desired_state IN ('attached','replacing')
ORDER BY r.id LIMIT 1 FOR UPDATE OF m,r FOR SHARE OF u,e`, proof.MachineID, proof.UserID, proof.InstallationGeneration, request.WorkerGeneration).Scan(&route, &environment, &host, &revision, &publicKey, &teamID, &managedHost, &mode, &workspaceAccount)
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
		leaseSessions := map[string]string{}
		var generation uint64
		var activeNode, activeEpoch string
		// This route's own carrier row; Attach holds endpoints.LockMachine, so a second attach waits instead of failing
		// here with 40001 (prod 2026-11-20: 10 in 30 min).
		previousRows, err := tx.Query(ctx, `SELECT edge_node_id,admission,expires_at,process_id,generation,active,ready,lease_session_id,agent_capabilities FROM runtime_carrier_attachments WHERE route_id=$1 FOR UPDATE`, route)
		if err != nil {
			return err
		}
		for previousRows.Next() {
			var nodeID, processID, leaseSessionID string
			var raw []byte
			var expiresAt time.Time
			var priorGeneration uint64
			var active, ready bool
			var priorCapabilities []string
			if err = previousRows.Scan(&nodeID, &raw, &expiresAt, &processID, &priorGeneration, &active, &ready, &leaseSessionID, &priorCapabilities); err != nil {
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
			leaseSessions[nodeID] = leaseSessionID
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
		scope := machineScope(workspaceAccount, teamID)
		if err := edgeset.EnsureTx(ctx, tx, scope, time.Now().UTC()); err != nil {
			return err
		}
		candidates, err := edgeplacement.Candidates(ctx, tx, proof.MachineID, workspaceAccount, teamID, time.Now().UTC())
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
			ofTeam   bool // only for the tunnels of a team the machine is not in
		}
		// pick reads up to limit live edges, the machine's preferred first, then the workspace's primary region before
		// its backup, that satisfy eligible. A visitor who lands on another node is passed on to one of these (edge/internal/forward).
		pick := func(eligible, account string, team sql.NullString, limit int, terminal bool) ([]edgeRow, error) {
			rows, err := tx.Query(ctx, edgeSelectQuery(eligible), account, activeNode, proof.MachineID, request.InstallationGeneration, request.WorkerGeneration, team)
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
		// The workspace's edges carry its tunnels. Whatever the mode, browser terminals use one of
		// Paperboat's managed edges at its own domain, never a customer-run one: in a self-hosted-only workspace
		// that is up to MaximumManagedTerminalCarriers extra carriers, on the best placed managed node of two regions, or
		// on two nodes when there is one region, first so the first is the machine's active (terminal) edge and the second its failover.
		const ofWorkspace = `n.id IN (SELECT m.node_id FROM paperboat.machine_edge_nodes_v1($3,$1,$6) m)`
		selected, err := pick(ofWorkspace, workspaceAccount, teamID, runtimewire.MaximumRegionCarriers, mode == "managed-only")
		if err != nil {
			return err
		}
		if mode == "self-hosted-only" {
			managed, err := pick(`paperboat.node_managed_edge_eligible(n.id,$1,$6) AND (n.id IN (SELECT id FROM `+edgeset.ServingNodes+` s) OR NOT EXISTS(SELECT 1 FROM managed_node_authority a WHERE a.node_id=n.id))`, workspaceAccount, teamID, runtimewire.MaximumEdgeCandidates, true)
			if err != nil {
				return err
			}
			var terminal, sameRegion []edgeRow
			regions := map[string]bool{}
			for _, edge := range managed {
				if edge.region != "" && regions[edge.region] {
					sameRegion = append(sameRegion, edge)
					continue
				}
				terminal = append(terminal, edge)
				regions[edge.region] = true
			}
			terminal = append(terminal, sameRegion...)
			terminal = terminal[:min(len(terminal), runtimewire.MaximumManagedTerminalCarriers)]
			selected = append(terminal, selected...)
		}
		// The nodes of the teams it runs tunnels for, by the same rule. Only those tunnels ride on them (endpoints.reconcileTx).
		teams, err := tunnelTeams(ctx, tx, proof.MachineID)
		if err != nil {
			return err
		}
		for _, team := range teams {
			edges, err := pick(ofWorkspace, proof.UserID, sql.NullString{String: team, Valid: true}, runtimewire.MaximumRegionCarriers, false)
			if err != nil {
				return err
			}
			for _, edge := range edges {
				edge.ofTeam = true
				if !slices.ContainsFunc(selected, func(have edgeRow) bool { return have.node == edge.node }) {
					selected = append(selected, edge)
				}
			}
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
			leaseSessionID := leaseSessions[edge.node]
			if prior.Binding.InstallationGeneration != request.InstallationGeneration || prior.Binding.ProcessGeneration != request.WorkerGeneration || prior.Binding.MachineIdentityPublicKey != publicKey {
				leaseSessionID, err = newCarrierSessionID(rand.Reader)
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
			_, err = tx.Exec(ctx, `INSERT INTO runtime_carrier_attachments(route_id,machine_id,account_id,installation_generation,worker_generation,process_id,generation,edge_node_id,edge_process_epoch,public_identity_key,route_revision,session_id,lease_session_id,admission,expires_at,agent_capabilities)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$17)
ON CONFLICT(route_id,edge_node_id) DO UPDATE SET drain_until=NULL,machine_id=EXCLUDED.machine_id,account_id=EXCLUDED.account_id,installation_generation=EXCLUDED.installation_generation,worker_generation=EXCLUDED.worker_generation,process_id=EXCLUDED.process_id,generation=EXCLUDED.generation,edge_process_epoch=EXCLUDED.edge_process_epoch,public_identity_key=EXCLUDED.public_identity_key,route_revision=EXCLUDED.route_revision,session_id=EXCLUDED.session_id,lease_session_id=EXCLUDED.lease_session_id,admission=EXCLUDED.admission,expires_at=EXCLUDED.expires_at,agent_capabilities=EXCLUDED.agent_capabilities,ready=CASE WHEN $16 THEN runtime_carrier_attachments.ready ELSE false END,observed_at=CASE WHEN $16 THEN runtime_carrier_attachments.observed_at ELSE NULL END,attached_at=CASE WHEN $16 THEN runtime_carrier_attachments.attached_at ELSE now() END,ever_ready=CASE WHEN $16 THEN runtime_carrier_attachments.ever_ready ELSE false END,
previous_admission=CASE WHEN runtime_carrier_attachments.session_id<>EXCLUDED.session_id AND runtime_carrier_attachments.ready AND runtime_carrier_attachments.expires_at>now() AND runtime_carrier_attachments.edge_process_epoch=EXCLUDED.edge_process_epoch AND runtime_carrier_attachments.public_identity_key=EXCLUDED.public_identity_key AND runtime_carrier_attachments.installation_generation=EXCLUDED.installation_generation THEN runtime_carrier_attachments.admission ELSE runtime_carrier_attachments.previous_admission END,
previous_until=CASE WHEN runtime_carrier_attachments.session_id<>EXCLUDED.session_id AND runtime_carrier_attachments.ready AND runtime_carrier_attachments.expires_at>now() AND runtime_carrier_attachments.edge_process_epoch=EXCLUDED.edge_process_epoch AND runtime_carrier_attachments.public_identity_key=EXCLUDED.public_identity_key AND runtime_carrier_attachments.installation_generation=EXCLUDED.installation_generation THEN LEAST(runtime_carrier_attachments.expires_at,now()+$18::interval) ELSE runtime_carrier_attachments.previous_until END`, route, proof.MachineID, proof.UserID, request.InstallationGeneration, request.WorkerGeneration, request.ProcessID, rowGeneration, edge.node, edge.epoch, publicKey, revision, binding.SessionID, leaseSessionID, encoded, admission.ExpiresAt, same, capabilities, previousCarrierGrace.String())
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
			if err = tx.QueryRow(ctx, `SELECT paperboat.node_managed_edge_eligible($1,$2,$3) AND NOT EXISTS(SELECT 1 FROM control_tunnel_nodes WHERE id=$1 AND state='draining')`, activeNode, workspaceAccount, teamID).Scan(&terminalEdge); err != nil {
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
		// Endpoints (temporary tunnels, tunnels) ride the workspace's own edges, not the managed one that only carries terminals. Another
		// team's edges have no say in whether this machine's own tunnels are served.
		nodes, epochs := []string{}, []string{}
		for _, edge := range selected {
			if !edge.ofTeam && (mode == "managed-only" || !edge.terminal) {
				nodes, epochs = append(nodes, edge.node), append(epochs, edge.epoch)
			}
		}
		if runtimewire.HasCapability(capabilities, runtimewire.CapabilityTunnelEndpoints) {
			if out.TunnelEndpointsServed, err = endpoints.EdgesServeTx(ctx, tx, nodes, epochs); err != nil {
				return err
			}
		}
		if err := endpoints.SyncAgentTunnelsTx(ctx, tx, proof.MachineID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT coalesce(md5(string_agg(DISTINCT coalesce(e.owner_team_id,'')||' '||x.edge_node_id,',')),'') FROM endpoints e
 JOIN endpoint_edge_assignments x ON x.endpoint_id=e.id AND x.desired='active' WHERE e.agent_machine_id=$1 AND e.desired_state='active'`, proof.MachineID).Scan(&out.TunnelEdges)
	})
	diagnostics.Stage(ctx, "attach_tx")
	return out, err
}

// tunnelTeams are the teams whose nodes the machine holds carriers to besides its own workspace's (machine_tunnel_teams_v1). Creating a
// tunnel for one more team than runtimewire.MaximumTunnelTeams is refused; one that got past that, by being resumed, is not served and logged.
func tunnelTeams(ctx context.Context, tx *db.Tx, machine string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT team_id FROM paperboat.machine_tunnel_teams_v1($1)`, machine)
	if err != nil {
		return nil, err
	}
	teams, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(teams) < runtimewire.MaximumTunnelTeams {
		return teams, err
	}
	var all int
	if err := tx.QueryRow(ctx, `SELECT count(DISTINCT t.owner_team_id) FROM tunnels t JOIN user_machines m ON m.id=t.created_by_host_id
 WHERE m.id=$1 AND t.owner_team_id IS DISTINCT FROM m.owner_team_id AND t.owner_team_id IS NOT NULL AND t.deleted_at IS NULL AND t.desired_state='active'`, machine).Scan(&all); err != nil {
		return nil, err
	}
	if all > len(teams) {
		slog.WarnContext(ctx, "machine_tunnel_team_limit", "machine_id", machine, "teams", all, "served", len(teams))
	}
	return teams, nil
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
func (s *Service) refuseWhileReconnecting(ctx context.Context, edge carrierauth.LeaseEdgeIdentity) (draining bool, err error) {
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
func (s *Service) beginPull(ctx context.Context, edge carrierauth.LeaseEdgeIdentity, capabilities []string) (draining bool, err error) {
	if !runtimewire.ValidCapabilities(capabilities) {
		return false, ErrInvalid
	}
	if draining, err = s.refuseWhileReconnecting(ctx, edge); err != nil || len(capabilities) == 0 {
		return draining, err
	}
	return draining, endpoints.RecordEdgeServes(ctx, s.DB.Pool(), edge.NodeID, edge.ProcessEpoch, runtimewire.HasCapability(capabilities, runtimewire.CapabilityTunnelEndpoints))
}

// previousCarrierGrace bounds how long a carrier a worker handover replaced stays authorized next to the new one,
// the edge's own bound for it (tunnel datacarrier supersededGrace): the old worker serves until the new one does.
const previousCarrierGrace = 30 * time.Second

// TunnelChanges answers which tunnel routes assigned to the edge changed since its cursor. With nothing to report it is held
// up to wait for a write to one of the edge's assignments (migration 376 notifies 'edge:<node>'), so a new route reaches
// every edge at once instead of at each edge's next read. Prior art: headscale hscontrol/poll.go serveLongPoll.
func (s *Service) TunnelChanges(ctx context.Context, edge carrierauth.LeaseEdgeIdentity, capabilities []string, since string, wait time.Duration) (runtimewire.TunnelChanges, error) {
	var watch *machineevents.Watch
	if wait > 0 && s.Events != nil {
		// Subscribe before reading, so a write between the read and the wait still wakes it.
		watch = s.Events.Watch(EdgeEventKey(edge.NodeID))
		defer watch.Close()
	}
	quiet := func(a runtimewire.TunnelChanges) bool { return !a.Everything && len(a.RouteIDs) == 0 }
	answer, err := s.tunnelChanges(ctx, edge, capabilities, since, endpoints.ChangeOverlap)
	deadline := time.Now().Add(wait)
	for {
		if watch == nil || err != nil || answer.Everything {
			return answer, err
		}
		hold, overlapOnly := time.Until(deadline), false
		if !quiet(answer) {
			// The answer re-reads the last ChangeOverlap for transactions that committed late, so a recent change
			// repeats in every answer for 10 s. Without the overlap, nothing new: hold briefly (a new write still wakes
			// it at once) instead of answering back to back.
			exact, exactErr := s.tunnelChanges(ctx, edge, capabilities, since, 0)
			if exactErr != nil || !quiet(exact) {
				return answer, exactErr
			}
			hold, overlapOnly = min(hold, changesOverlapHold), true
		}
		if hold <= 0 {
			return answer, nil
		}
		woken, waitErr := watch.Wait(ctx, hold)
		if waitErr != nil {
			return runtimewire.TunnelChanges{}, waitErr
		}
		if !woken && overlapOnly {
			// Nothing written during the brief overlap hold: the answer read before still holds (a third read per
			// 500 ms would triple this pull's queries in the 10 s after every change).
			return answer, nil
		}
		// A wake that finds nothing for this edge yet (the notified write is not visible to this read) goes back to waiting.
		answer, err = s.tunnelChanges(ctx, edge, capabilities, since, endpoints.ChangeOverlap)
		if !woken {
			return answer, err
		}
	}
}

// EdgeEventKey is the machineevents key an edge's held tunnel change pull waits on (migration 376).
func EdgeEventKey(nodeID string) string { return "edge:" + nodeID }

func (s *Service) tunnelChanges(ctx context.Context, edge carrierauth.LeaseEdgeIdentity, capabilities []string, since string, overlap time.Duration) (runtimewire.TunnelChanges, error) {
	// Every read, including the one after a held wait: a heartbeat that lapsed meanwhile would turn the edge's own
	// carriers into removals.
	if _, err := s.refuseWhileReconnecting(ctx, edge); err != nil {
		return runtimewire.TunnelChanges{}, err
	}
	cursor, routes, everything, err := endpoints.ChangedRoutes(ctx, s.DB.Pool(), edge.NodeID, edge.ProcessEpoch, since, overlap, runtimewire.MaximumChangedRoutes)
	if err != nil {
		return runtimewire.TunnelChanges{}, err
	}
	out := runtimewire.TunnelChanges{Schema: runtimewire.Schema, Cursor: cursor, Everything: everything, RouteIDs: append([]string{}, routes...)}
	if everything {
		err = endpoints.RecordEdgeServes(ctx, s.DB.Pool(), edge.NodeID, edge.ProcessEpoch, runtimewire.HasCapability(capabilities, runtimewire.CapabilityTunnelEndpoints))
	}
	return out, err
}

// changesOverlapHold is how long a pull whose answer only repeats the overlap is held.
const changesOverlapHold = 500 * time.Millisecond

// StaleObservations is an Observe whose other observations were stored: these routes' were not, because their carrier or
// assignment was replaced or is not valid yet. The edge reports them again. It is ErrStale.
type StaleObservations struct{ Routes []string }

func (e StaleObservations) Error() string        { return "runtime carrier observations are stale" }
func (e StaleObservations) Is(target error) bool { return target == ErrStale }

// Observe stores what an edge says about its carriers and endpoint routes. An edge sends what changed since its last report
// (and everything now and then), so an empty report only says that it still reports.
func (s *Service) Observe(ctx context.Context, edge carrierauth.LeaseEdgeIdentity, observations []runtimewire.Observation) error {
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
func markCarrierDown(ctx context.Context, tx *db.Tx, edge carrierauth.LeaseEdgeIdentity, sessionID string, down map[string][]string) (map[string][]string, error) {
	rows, err := tx.Query(ctx, `WITH down AS (
UPDATE endpoint_edge_assignments SET observed_ready=false,observed_at=now() WHERE edge_node_id=$1 AND edge_process_epoch=$2 AND carrier_session_id=$3 AND observed_ready RETURNING endpoint_id
) SELECT DISTINCT e.account_id,e.tunnel_id FROM down d JOIN endpoints e ON e.id=d.endpoint_id WHERE e.tunnel_id IS NOT NULL ORDER BY 1,2`, edge.NodeID, edge.ProcessEpoch, sessionID)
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
func carrierStates(ctx context.Context, tx *db.Tx, edge carrierauth.LeaseEdgeIdentity, observations []runtimewire.Observation) (map[string]carrierState, error) {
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
// snapshots: what its agent serves on its runtime carriers. A temporary one comes with its lease.
func (s *Service) Tunnels(ctx context.Context, proof carrierauth.MachineProof, request runtimewire.TunnelsRequest) ([]runtimewire.EngineTunnel, error) {
	if proof.Validate() != nil || request.OperationID != proof.OperationID {
		return nil, ErrInvalid
	}
	rows, err := s.DB.Pool().Query(ctx, `SELECT g.tunnel_id,g.generation,'sha256:'||encode(g.content_hash,'hex'),convert_from(g.snapshot,'UTF8'),
 COALESCE((SELECT jsonb_object_agg(r.id,r.generation) FROM tunnel_routes r WHERE r.tunnel_id=t.id AND r.desired_state='active' AND r.deleted_at IS NULL),'{}'::jsonb)::text,
 ARRAY(SELECT r.id FROM tunnel_routes r WHERE r.tunnel_id=t.id AND r.service_id IS NOT NULL AND r.deleted_at IS NULL
  AND NOT paperboat.tunnel_service_stands(r.service_id,t.account_id,t.owner_team_id,t.created_by_host_id,r.origin_address) ORDER BY r.id),
 ARRAY(SELECT DISTINCT x.edge_node_id FROM endpoint_edge_assignments x WHERE x.endpoint_id=e.id AND x.desired='active' ORDER BY x.edge_node_id),
 CASE WHEN l.tunnel_id IS NOT NULL THEN jsonb_build_object('account_id',t.account_id,'generation',t.generation,'owner_session_id',l.owner_session_id,'owner_session_kind',l.owner_session_kind,
 'lease_deadline',l.lease_deadline,'user_deadline',t.expires_at,'lazy',CASE WHEN a.policy_id IS NOT NULL THEN jsonb_build_object('policy_id',a.policy_id,
 'policy_generation',a.policy_generation,'installation_generation',p.installation_generation,'boot_id',a.boot_id) END)::text END
FROM endpoints e JOIN tunnel_config_generations g ON g.tunnel_id=e.tunnel_id AND g.activation_state='active'
JOIN tunnels t ON t.id=e.tunnel_id AND t.created_by_host_id=$1
LEFT JOIN tunnel_leases l ON l.tunnel_id=t.id
LEFT JOIN lazy_activations a ON l.owner_session_kind='lazy_runtime' AND a.owner_session_id=l.owner_session_id
LEFT JOIN lazy_access_policies p ON p.id=a.policy_id
WHERE e.agent_machine_id=$1 AND e.desired_state='active'
ORDER BY g.tunnel_id`, proof.MachineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []runtimewire.EngineTunnel{}
	for rows.Next() {
		var tunnel runtimewire.EngineTunnel
		var generation int64
		var snapshot, routeGenerations string
		var lease *string
		if err := rows.Scan(&tunnel.TunnelID, &generation, &tunnel.ConfigContentHash, &snapshot, &routeGenerations, &tunnel.ClosedRoutes, &tunnel.EdgeNodeIDs, &lease); err != nil {
			return nil, err
		}
		if lease != nil {
			if err := json.Unmarshal([]byte(*lease), &tunnel.Lease); err != nil {
				return nil, err
			}
		}
		if err := json.Unmarshal([]byte(routeGenerations), &tunnel.RouteGenerations); err != nil {
			return nil, err
		}
		tunnel.ConfigGeneration, tunnel.Snapshot = uint64(generation), json.RawMessage(snapshot)
		out = append(out, tunnel)
	}
	return out, rows.Err()
}

// GoneRoutes returns those of routes that are no route of the calling machine's tunnels any more, paused ones included.
func (s *Service) GoneRoutes(ctx context.Context, proof carrierauth.MachineProof, routes []string) ([]string, error) {
	if proof.Validate() != nil || len(routes) > runtimewire.MaximumCapturedRoutes {
		return nil, ErrInvalid
	}
	if len(routes) == 0 {
		return nil, nil
	}
	rows, err := s.DB.Pool().Query(ctx, `SELECT asked.id FROM unnest($1::text[]) AS asked(id)
WHERE NOT EXISTS(SELECT 1 FROM tunnel_routes r JOIN tunnels t ON t.id=r.tunnel_id
 WHERE r.id=asked.id AND r.deleted_at IS NULL AND t.deleted_at IS NULL AND t.created_by_host_id=$2)`, routes, proof.MachineID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// edgeSelectQuery reads up to 32 live edges for a machine, its preferred ones first, then its workspace's primary
// region before the backup, then spread by machine. Which edges those are is machine_edge_nodes_v1's choice (migration 1230);
// the order only decides which carrier is first. It locks no node row: every edge
// heartbeats its row every few seconds, and a serializable transaction that locks (FOR SHARE) a row changed after its
// snapshot fails with 40001, so attaches lost to heartbeats (13 of the 70 serialization failures in 30 min on prod,
// 2026-11-20). A node that drains or goes offline right after it is chosen is the case of an edge failing after an
// attach: the drain grace and the machine's carrier failover re-attach it. Prior art: Teleport agents pick proxies
// from heartbeat records without locking them (lib/reversetunnel/agentpool.go); Headscale clients choose a DERP region
// from the map it serves (hscontrol/derp/derp.go).
func edgeSelectQuery(eligible string) string {
	return `SELECT n.id,n.process_epoch,coalesce(n.region,''),n.carrier_endpoint_host,coalesce(n.endpoint_host,''),n.carrier_endpoint_tcp_port,n.carrier_endpoint_quic_port,n.carrier_server_spki_sha256,n.carrier_server_certificate_chain_pem,` + selfhost.TunnelHostSQL("n") + `,paperboat.own_edge_address_v1(n.id)
FROM control_tunnel_nodes n LEFT JOIN machine_edge_placements p ON p.machine_id=$3
AND p.installation_generation=$4 AND p.worker_generation=$5 AND p.observed_at>now()-interval '2 minutes'
LEFT JOIN workspace_edge_sets ws ON ws.scope_kind=CASE WHEN $6::text IS NULL THEN 'account' ELSE 'team' END AND ws.scope_id=COALESCE($6::text,$1)
WHERE n.ready AND n.state='ready' AND n.roles @> ARRAY['edge']::text[]
AND n.transports @> ARRAY['http2','http3']::text[] AND n.last_heartbeat_at>now()-interval '30 seconds' AND n.registry_expires_at>now()
AND n.capacity_observed_at>now()-interval '30 seconds'
AND (n.drain_deadline IS NULL OR n.drain_deadline>now()) AND ` + eligible + `
AND n.carrier_endpoint_host IS NOT NULL AND n.carrier_endpoint_tcp_port IS NOT NULL AND n.carrier_endpoint_quic_port IS NOT NULL
AND n.carrier_server_spki_sha256 IS NOT NULL AND n.carrier_server_certificate_chain_pem IS NOT NULL
ORDER BY CASE WHEN n.id=p.primary_node_id AND n.process_epoch=p.primary_process_epoch THEN 0
WHEN n.id=p.secondary_node_id AND n.process_epoch=p.secondary_process_epoch THEN 1
WHEN n.id=$2 THEN 2 ELSE 3 END,coalesce(array_position(ws.regions,paperboat.node_region_v1(n.id,ws.scope_kind,ws.scope_id)),9),hashtextextended($3||n.id,0),n.id LIMIT 32`
}

// edgeSetBuilders lets one attach per workspace build the workspace's edge set; the rest wait in memory.
var edgeSetBuilders keyedlock.Locks

// ensureEdgeSet makes the workspace's edge set exist before the attach transaction, one builder at a time. Building it
// reads every usable edge's eligibility, which the other machines' attaches write: inside the attach, and when every
// attach of a new fleet built it at once, builders and attaches aborted each other (50 machines at once: 328
// serialization failures, 214 of them on usableEdgesSQL, and one attach out of retries). The waiters then find the
// set with one read.
func (s *Service) ensureEdgeSet(ctx context.Context, proof carrierauth.MachineProof) error {
	var account string
	var team sql.NullString
	var exists bool
	// One read for the common case, a workspace whose set exists: no transaction and no builder lock, so the attaches of
	// one account do not queue behind each other (the attach p95 rose 88 -> 127 ms with a transaction per attach).
	err := s.DB.SQL().QueryRowContext(ctx, `SELECT `+workspaceAccountSQL+`,m.owner_team_id,
EXISTS(SELECT 1 FROM workspace_edge_sets s WHERE s.scope_kind=CASE WHEN m.owner_team_id IS NULL THEN 'account' ELSE 'team' END AND s.scope_id=COALESCE(m.owner_team_id,m.user_id))
FROM user_machines m WHERE m.id=$1 AND m.user_id=$2`, proof.MachineID, proof.UserID).Scan(&account, &team, &exists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // the attach transaction reports the machine
	}
	if err != nil || exists {
		return err
	}
	return s.buildEdgeSet(ctx, machineScope(account, team))
}

func (s *Service) buildEdgeSet(ctx context.Context, scope edgeset.Scope) error {
	unlock, err := edgeSetBuilders.Lock(ctx, scope.Kind+":"+scope.ID)
	if err != nil {
		return err
	}
	defer unlock()
	return s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return edgeset.EnsureTx(ctx, tx, scope, time.Now().UTC())
	})
}

// ensureTeamEdgeSets does the same for the teams the machine runs tunnels for. A team whose set cannot be built costs the machine only that
// team's tunnels, until its next attach.
func (s *Service) ensureTeamEdgeSets(ctx context.Context, proof carrierauth.MachineProof) {
	rows, err := s.DB.Pool().Query(ctx, `SELECT t.team_id,team.owner_account FROM paperboat.machine_tunnel_teams_v1($1) t JOIN teams team ON team.team_id=t.team_id
 WHERE NOT EXISTS(SELECT 1 FROM workspace_edge_sets w WHERE w.scope_kind='team' AND w.scope_id=t.team_id)`, proof.MachineID)
	var teams []edgeset.Scope
	if err == nil {
		teams, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (edgeset.Scope, error) {
			team := edgeset.Scope{Kind: "team"}
			return team, row.Scan(&team.ID, &team.Account)
		})
	}
	for _, team := range teams {
		err = errors.Join(err, s.buildEdgeSet(ctx, team))
	}
	if err != nil {
		slog.WarnContext(ctx, "machine_tunnel_team_regions", "machine_id", proof.MachineID, "error", err)
	}
}

// placeByFirstReport chooses the workspace's pair by the first times one of its machines measured. A machine measures every region it may
// use before it opens a carrier and reports the times when it asks again, so the pair it then gets is no guess; one that could not
// measure goes on with the assigned pair until its first report.
func (s *Service) placeByFirstReport(ctx context.Context, proof carrierauth.MachineProof, samples []runtimewire.EdgeLatency) error {
	var account string
	var team sql.NullString
	err := s.DB.SQL().QueryRowContext(ctx, `SELECT `+workspaceAccountSQL+`,m.owner_team_id FROM user_machines m WHERE m.id=$1 AND m.user_id=$2 AND m.revoked_at IS NULL AND m.deleted_at IS NULL`, proof.MachineID, proof.UserID).Scan(&account, &team)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // the attach transaction reports the machine
	}
	if err != nil {
		return err
	}
	scope := machineScope(account, team)
	if measured, err := edgeset.Measured(ctx, s.DB.Pool(), scope); err != nil || measured {
		return err
	}
	unlock, err := edgeSetBuilders.Lock(ctx, scope.Kind+":"+scope.ID)
	if err != nil {
		return err
	}
	defer unlock()
	if measured, err := edgeset.Measured(ctx, s.DB.Pool(), scope); err != nil || measured {
		return err
	}
	now := time.Now().UTC()
	if err = s.DB.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		candidates, err := edgeplacement.Candidates(ctx, tx, proof.MachineID, account, team, now)
		if err != nil {
			return err
		}
		return machinelatency.SaveEdgesTx(ctx, tx, proof.MachineID, samples, candidates, now)
	}); errors.Is(err, machinelatency.ErrInvalid) {
		return nil
	} else if err != nil {
		return err
	}
	rtt, err := edgeset.ReadLatency(ctx, s.DB.Pool(), scope, now)
	if err != nil {
		return err
	}
	if err = s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := edgeset.LockWorkspace(ctx, tx, scope); err != nil {
			return err
		}
		_, err := edgeset.PlaceMeasured(ctx, tx, scope, rtt, now)
		return err
	}); err != nil {
		return err
	}
	edgeset.DrainWakesLogged(ctx, s.DB)
	return nil
}

// workspaceAccountSQL is the account that stands for machine m's workspace when asking which edges it may use: the
// team's owner, since who enrolled a team's machine may have left the team.
const workspaceAccountSQL = `coalesce((SELECT t.owner_account FROM teams t WHERE t.team_id=m.owner_team_id),m.user_id)`

// machineScope is the workspace of a machine: its team's or its owner's own.
func machineScope(account string, team sql.NullString) edgeset.Scope {
	if team.Valid {
		return edgeset.Scope{Kind: "team", ID: team.String, Account: account}
	}
	return edgeset.Scope{Kind: "account", ID: account, Account: account}
}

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
