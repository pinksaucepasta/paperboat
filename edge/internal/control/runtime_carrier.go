package control

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// endpointPagesMaximumBytes bounds the summed size of all pages of one endpoint answer; a var so tests can shrink it.
var endpointPagesMaximumBytes = connectorprotocol.MaximumSnapshotBytes

// ExpectedRuntimeAdmissionOnNode checks a runtime or endpoint admission for this node. Its edge endpoints are h2 and
// h3 (each host verified against the pinned carrier chain), optionally followed by this node's HTTPS carrier tunnel
// (carriertunnel.URL(tunnelHost, TargetEdge)) as the last entry. tunnelHost is "" when this node serves no tunnel;
// a tunnel entry is then refused, as is one naming any other host or the relay.
func ExpectedRuntimeAdmissionOnNode(a runtimewire.Admission, nodeID, epoch, tunnelHost string, now time.Time) (datacarrier.ExpectedAdmission, error) {
	b := a.Binding
	endpoint := a.RouteKind == runtimewire.EndpointPublicRouteKind || a.RouteKind == runtimewire.EndpointRestrictedRouteKind
	if endpoint != (a.EndpointID != "") || endpoint != (a.AccessMode != "") {
		return datacarrier.ExpectedAdmission{}, ErrControlInvalid
	}
	if a.Schema != runtimewire.Schema || (a.RouteKind != runtimewire.RouteKind && !endpoint) || b.EdgeProcessEpoch != epoch || a.RouteRevision != b.RouteGeneration || len(a.EdgeEndpoints) < 2 || len(a.EdgeEndpoints) > 3 {
		return datacarrier.ExpectedAdmission{}, ErrControlInvalid
	}
	seen := map[string]bool{}
	for i, endpoint := range a.EdgeEndpoints {
		// The HTTPS carrier tunnel (shared/carriertunnel), last so EdgeEndpoints[0] stays a carrier endpoint. Its outer
		// leg uses public roots and carries the same pinned h2 carrier, so the carrier chain is not checked against it.
		if i == 2 {
			host, target, err := carriertunnel.ParseURL(endpoint)
			if err != nil || tunnelHost == "" || host != tunnelHost || target != carriertunnel.TargetEdge {
				return datacarrier.ExpectedAdmission{}, ErrControlInvalid
			}
			continue
		}
		u, err := url.Parse(endpoint)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "h2" && u.Scheme != "h3") || seen[u.Scheme] {
			return datacarrier.ExpectedAdmission{}, ErrControlInvalid
		}
		port, err := strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 {
			return datacarrier.ExpectedAdmission{}, ErrControlInvalid
		}
		if ValidateCarrierServerCertificateChain(b.EdgeCarrierServerCertificateChainPEM, b.EdgeCarrierServerSPKISHA256, u.Hostname(), now) != nil {
			return datacarrier.ExpectedAdmission{}, ErrControlInvalid
		}
		seen[u.Scheme] = true
	}
	if !seen["h2"] || !seen["h3"] {
		return datacarrier.ExpectedAdmission{}, ErrControlInvalid
	}
	value := datacarrier.ExpectedAdmission{
		Schema: a.Schema, EdgeNodeID: b.EdgeNodeID, EdgeProcessEpoch: b.EdgeProcessEpoch,
		Identity:               datacarrier.Identity{AccountID: b.AccountID, HostID: b.HostID, TunnelID: b.TunnelID, ConnectorID: b.ConnectorID, SessionID: b.SessionID, ProcessGeneration: b.ProcessGeneration, Generation: b.ConfigGeneration},
		InstallationGeneration: b.InstallationGeneration, ConfigGeneration: b.ConfigGeneration, ConfigContentHash: a.ConfigContentHash,
		RouteID: b.RouteID, RouteKind: a.RouteKind, Hostname: a.Hostname, RouteRevision: a.RouteRevision, AttachmentGeneration: a.AttachmentGeneration,
		Endpoint: "https://" + a.Hostname, ExpiresAt: a.ExpiresAt,
		EdgeCarrierServerSPKISHA256: b.EdgeCarrierServerSPKISHA256, EdgeCarrierServerCertificateChainPEM: b.EdgeCarrierServerCertificateChainPEM,
		MachineIdentityPublicKey: b.MachineIdentityPublicKey, MachineIdentityThumbprint: b.MachineIdentityThumbprint, Admitted: true, Draining: a.Draining,
	}
	if endpoint {
		value.PreviewID, value.OperationID, value.AccessMode = a.EndpointID, b.RouteID, a.AccessMode
	}
	if err := value.Validate(now, nodeID); err != nil {
		return datacarrier.ExpectedAdmission{}, err
	}
	return value, nil
}

type RuntimeCarrierSource interface {
	// RuntimeCarrierAdmissions is the same for the runtime carriers.
	RuntimeCarrierAdmissions(ctx context.Context, nodeID, epoch, since string) (EndpointUpdate, error)
	// EndpointAdmissions returns the full endpoint set when since is empty, otherwise what changed
	// since that cursor.
	EndpointAdmissions(ctx context.Context, nodeID, epoch, since string, wait time.Duration) (EndpointUpdate, error)
	// ObserveRuntimeCarriers reports carrier and endpoint route states and returns the routes whose state the server did not
	// store, which must be reported again.
	ObserveRuntimeCarriers(context.Context, string, string, []runtimewire.Observation) ([]string, error)
}

func (c *HTTPClient) RuntimeCarrierAdmissions(ctx context.Context, nodeID, epoch, since string) (EndpointUpdate, error) {
	if connectorprotocol.ValidateIdentifier(nodeID) != nil || connectorprotocol.ValidateOpaqueEpoch(epoch) != nil || len(since) > 64 {
		return EndpointUpdate{}, ErrControlInvalid
	}
	var result runtimewire.Snapshot
	if err := c.postNodeWithMaximumAndIdentity(ctx, runtimewire.EdgePullPath, nodeID, epoch, runtimewire.EdgeRequest{NodeID: nodeID, ProcessEpoch: epoch, Capabilities: edgeRuntimeCapabilities, Since: since}, &result, connectorprotocol.MaximumSnapshotBytes); err != nil {
		return EndpointUpdate{}, err
	}
	now := time.Now().UTC()
	if result.Schema != runtimewire.Schema || result.Admissions == nil || len(result.Cursor) > 64 {
		return EndpointUpdate{}, ErrControlUnavailable
	}
	update := EndpointUpdate{Complete: result.Complete, Admissions: *result.Admissions, Removed: result.RemovedRouteIDs, Cursor: result.Cursor}
	if result.Complete && len(result.RemovedRouteIDs) != 0 || !result.Complete && (since == "" || result.ExpiresAt == nil || !result.ExpiresAt.After(now)) {
		return EndpointUpdate{}, ErrControlUnavailable
	}
	if !result.Complete {
		update.ExpiresAt = result.ExpiresAt.UTC()
	}
	for _, a := range *result.Admissions {
		if _, err := ExpectedRuntimeAdmissionOnNode(a, nodeID, epoch, c.tunnelHost, now); err != nil {
			return EndpointUpdate{}, documentFailure{sentinel: ErrControlUnavailable, cause: err}
		}
	}
	return update, nil
}

// EndpointUpdate is one endpoint or runtime carrier pull: the full set (Complete) or the changes since the cursor sent.
// Every admission kept after it expires at ExpiresAt; Cursor is sent as since next time.
type EndpointUpdate struct {
	Complete   bool
	Admissions []runtimewire.Admission
	Removed    []string
	Cursor     string
	ExpiresAt  time.Time
	// TunnelsChangedAt is the server's newest tunnel assignment change in a delta answer ("" when none).
	TunnelsChangedAt string
}

// EndpointAdmissions pulls the endpoint routes of the edge's runtime snapshot (PLAN 3a), as deltas
// after the first full set (scale matrix). The server sends them grouped by carrier in pages;
// all pages of one answer are read here, and the first page's cursor is the answer's cursor.
func (c *HTTPClient) EndpointAdmissions(ctx context.Context, nodeID, epoch, since string, wait time.Duration) (EndpointUpdate, error) {
	if connectorprotocol.ValidateIdentifier(nodeID) != nil || connectorprotocol.ValidateOpaqueEpoch(epoch) != nil || len(since) > 64 {
		return EndpointUpdate{}, ErrControlInvalid
	}
	var update EndpointUpdate
	now := time.Now().UTC()
	page := ""
	total := 0
	for pages := 0; ; pages++ {
		var result runtimewire.Snapshot
		request := runtimewire.EdgeRequest{NodeID: nodeID, ProcessEpoch: epoch, Capabilities: edgeRuntimeCapabilities, Since: since, Page: page, WaitMilliseconds: wait.Milliseconds()}
		if err := c.postNodeWithMaximumAndIdentity(ctx, runtimewire.EdgeEndpointPullPath, nodeID, epoch, request, &result, connectorprotocol.MaximumSnapshotBytes); err != nil {
			return EndpointUpdate{}, err
		}
		pageBytes, err := json.Marshal(result)
		if err != nil {
			return EndpointUpdate{}, ErrControlUnavailable
		}
		total += len(pageBytes)
		if total > endpointPagesMaximumBytes {
			return EndpointUpdate{}, ErrControlUnavailable
		}
		if result.Schema != runtimewire.Schema || result.Carriers == nil || result.Cursor == "" || len(result.Cursor) > 64 || len(result.Next) > 1024 {
			return EndpointUpdate{}, ErrControlUnavailable
		}
		if pages == 0 {
			update.Complete, update.Cursor = result.Complete, result.Cursor
			if len(result.TunnelsChangedAt) > 64 {
				return EndpointUpdate{}, ErrControlUnavailable
			}
			update.TunnelsChangedAt = result.TunnelsChangedAt
		} else if result.Complete != update.Complete {
			return EndpointUpdate{}, ErrControlUnavailable
		}
		if !result.Complete {
			if result.ExpiresAt == nil || !result.ExpiresAt.After(now) {
				return EndpointUpdate{}, ErrControlUnavailable
			}
			update.ExpiresAt = result.ExpiresAt.UTC()
		} else if len(result.RemovedRouteIDs) != 0 {
			return EndpointUpdate{}, ErrControlUnavailable
		}
		for _, id := range result.RemovedRouteIDs {
			if connectorprotocol.ValidateIdentifier(id) != nil {
				return EndpointUpdate{}, documentFailure{sentinel: ErrControlUnavailable, cause: ErrControlInvalid}
			}
		}
		update.Removed = append(update.Removed, result.RemovedRouteIDs...)
		for _, carrier := range *result.Carriers {
			for _, a := range carrier.Admissions() {
				if a.EndpointID == "" {
					return EndpointUpdate{}, documentFailure{sentinel: ErrControlUnavailable, cause: ErrControlInvalid}
				}
				if _, err := ExpectedRuntimeAdmissionOnNode(a, nodeID, epoch, c.tunnelHost, now); err != nil {
					return EndpointUpdate{}, documentFailure{sentinel: ErrControlUnavailable, cause: err}
				}
				update.Admissions = append(update.Admissions, a)
			}
		}
		if page = result.Next; page == "" {
			return update, nil
		}
	}
}

// edgeRuntimeCapabilities is what this edge advertises on its runtime and endpoint pulls.
var edgeRuntimeCapabilities = []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityTunnelEndpoints, runtimewire.CapabilityEndpointDeltas}

func (c *HTTPClient) ObserveRuntimeCarriers(ctx context.Context, nodeID, epoch string, observations []runtimewire.Observation) ([]string, error) {
	unsaved := func(rest []runtimewire.Observation) []string {
		ids := make([]string, 0, len(rest))
		for _, o := range rest {
			ids = append(ids, o.RouteID)
		}
		return ids
	}
	if connectorprotocol.ValidateIdentifier(nodeID) != nil || connectorprotocol.ValidateOpaqueEpoch(epoch) != nil {
		return unsaved(observations), ErrControlInvalid
	}
	for _, o := range observations {
		if connectorprotocol.ValidateIdentifier(o.RouteID) != nil || connectorprotocol.ValidateIdentifier(o.SessionID) != nil || o.AttachmentGeneration == 0 {
			return unsaved(observations), ErrControlInvalid
		}
	}
	if c.silent.Load() {
		return unsaved(observations), nil
	}
	// Batches, so a node with any number of carriers reports within one request's size. An empty report is one too: it says
	// that this edge still reports.
	stale := []string{}
	for {
		batch := observations[:min(len(observations), observationBatch)]
		var answer runtimewire.ObservationAnswer
		if err := c.postNodeWithMaximumAndIdentity(ctx, runtimewire.EdgeObservePath, nodeID, epoch, runtimewire.EdgeRequest{NodeID: nodeID, ProcessEpoch: epoch, Observations: batch}, &answer, connectorprotocol.MaximumSnapshotBytes); err != nil {
			return append(stale, unsaved(observations)...), err
		}
		stale = append(stale, answer.StaleRouteIDs...)
		if observations = observations[len(batch):]; len(observations) == 0 {
			return stale, nil
		}
	}
}

// observationBatch is how many carrier observations one report request holds.
const observationBatch = 500
