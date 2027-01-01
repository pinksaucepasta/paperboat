package tunnelstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

const configGenerationRetention = 90 * 24 * time.Hour

// CreateConfigGeneration records the configuration of a tunnel's current generation: the desired state
// its machine and edges read. It stays pending until the machine's endpoints are synced.
func CreateConfigGeneration(ctx context.Context, q *dbsqlc.Queries, tunnel dbsqlc.Tunnel, actorID string, now time.Time) error {
	routes, err := q.ListActiveTunnelRoutesForSnapshotV1(ctx, tunnel.ID)
	if err != nil {
		return err
	}
	snapshot, err := resourceConfigSnapshot(tunnel, routes)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(snapshot)
	previous := sql.NullInt64{Int64: tunnel.Generation - 1, Valid: tunnel.Generation > 1}
	_, err = q.CreateTunnelConfigGeneration(ctx, dbsqlc.CreateTunnelConfigGenerationParams{
		TunnelID: tunnel.ID, Generation: tunnel.Generation, PreviousGeneration: previous, ContentHash: hash[:], Snapshot: snapshot,
		ActivationState: "pending", CreatedByActorID: actorID, Now: now, RetainedUntil: now.Add(configGenerationRetention),
	})
	return err
}

func resourceConfigSnapshot(tunnel dbsqlc.Tunnel, routes []dbsqlc.TunnelRoute) ([]byte, error) {
	var expiresAt *time.Time
	if tunnel.ExpiresAt.Valid {
		value := tunnel.ExpiresAt.Time.UTC()
		expiresAt = &value
	}
	items := make([]connectorprotocol.ConfigRoute, 0, len(routes))
	for _, route := range routes {
		items = append(items, snapshotRoute(route))
	}
	encoded, err := json.Marshal(connectorprotocol.ConfigSnapshot{Schema: tunnelv1.Schema, Kind: "tunnel_config_snapshot", TunnelID: tunnel.ID, Generation: uint64(tunnel.Generation), Name: tunnel.Name, DesiredState: tunnel.DesiredState,
		AccessMode: tunnel.AccessMode, StableEndpointID: tunnel.StableEndpointID, StableEndpoint: tunnel.StableEndpoint, ExpiresAt: expiresAt, Routes: items})
	if err != nil {
		return nil, err
	}
	return canonicalConfigSnapshot(encoded, tunnel.ID, uint64(tunnel.Generation))
}

// canonicalConfigSnapshot mirrors connectorprotocol's compact JSON hashing
// boundary. JSONB is a semantic storage type and may reorder object keys or
// add whitespace, so generation hashes must always describe these canonical
// bytes before they are persisted as bytea.
func canonicalConfigSnapshot(payload []byte, tunnelID string, generation uint64) ([]byte, error) {
	canonical, err := connectorprotocol.CanonicalConfigSnapshot(payload)
	if err != nil {
		return nil, fmt.Errorf("canonicalize tunnel configuration snapshot: %w", err)
	}
	// The producer validates as strictly as the machines and edges that will read the snapshot.
	if _, err := connectorprotocol.ParseConfigSnapshot(canonical, tunnelID, generation); err != nil {
		return nil, fmt.Errorf("tunnel configuration snapshot failed validation: %w", err)
	}
	return canonical, nil
}

func snapshotRoute(route dbsqlc.TunnelRoute) connectorprotocol.ConfigRoute {
	proxyProtocol := route.ProxyProtocol
	if proxyProtocol == "off" {
		proxyProtocol = ""
	}
	return connectorprotocol.ConfigRoute{
		ID: route.ID, Name: route.Name, Protocol: WireProtocol(route.Protocol), MatchType: WireMatchType(route.MatchType),
		MatchHostname: route.MatchHostname.String, WildcardSuffix: route.WildcardSuffix.String, PathPrefix: stringPointer(route.PathPrefix),
		OriginScheme: route.OriginScheme, OriginAddress: route.OriginAddress, ServiceID: route.ServiceID.String, PreserveHost: route.PreserveHost, HostOverride: stringPointer(route.HostOverride),
		TLSVerification: route.TlsVerification, TLSServerName: stringPointer(route.TlsServerName), TLSCA: stringPointer(route.TlsCa), MTLSCredentialReference: stringPointer(route.MtlsCredentialReference),
		TLSPin: stringPointer(route.TlsPin), ConnectTimeoutMs: route.ConnectTimeoutMs, IdleTimeoutMs: route.IdleTimeoutMs, MaxConcurrentStreams: route.MaxConcurrentStreams,
		DesiredState: route.DesiredState, ProxyProtocol: proxyProtocol,
	}
}

// WireProtocol is the name of a stored route protocol in the API and in a configuration.
func WireProtocol(value string) string {
	if value == "private_tcp" {
		return "tcp_private"
	}
	return value
}

// WireMatchType is the name of a stored host match in the API and in a configuration.
func WireMatchType(value string) string {
	if value == "managed" {
		return "managed_exact"
	}
	return value
}

func stringPointer(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	return &value.String
}
