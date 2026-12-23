package selfhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/publicationdns"
)

// ErrLiveEdgeModeChange refuses a change of edge ownership while anything the edges serve is still running.
var ErrLiveEdgeModeChange = fmt.Errorf("%w: stop the workspace's running tunnels before changing edge ownership; configure customer DNS and certificates before restarting them", ErrInvalid)

// LiveItem is one running tunnel an edge ownership change would strand. Browser terminals are not
// listed: they always use Paperboat's edges, whatever the mode.
type LiveItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Temporary: it cannot be paused, only stopped.
	Temporary bool `json:"temporary,omitempty"`
}

// LivePublicationsError is ErrLiveEdgeModeChange with how many things are still running and the first few by name.
type LivePublicationsError struct {
	Count int
	Items []LiveItem
}

func (e *LivePublicationsError) Error() string { return ErrLiveEdgeModeChange.Error() }
func (e *LivePublicationsError) Unwrap() error { return ErrLiveEdgeModeChange }

// liveEdgeSQL lists a workspace's running tunnels (args: account, team or NULL): everything a
// change of edge ownership would strand.
const liveEdgeSQL = `SELECT t.id,t.name,EXISTS(SELECT 1 FROM paperboat.tunnel_leases l WHERE l.tunnel_id=t.id AND l.converted_at IS NULL),count(*) OVER () FROM paperboat.tunnels t
 WHERE ($2::text IS NOT NULL OR t.account_id=$1) AND paperboat.publication_workspace_team('tunnel',t.id) IS NOT DISTINCT FROM $2::text
 AND t.desired_state='active' AND t.deleted_at IS NULL AND ` + endpoints.UnlapsedTunnel + ` ORDER BY t.name,t.id LIMIT 50`

// refuseLiveEdgeChange returns a LivePublicationsError (the first 50 running things, and the full count) when the workspace still has running resources.
func refuseLiveEdgeChange(ctx context.Context, tx *db.Tx, account string, team any) error {
	rows, err := tx.Query(ctx, liveEdgeSQL, account, team)
	if err != nil {
		return err
	}
	defer rows.Close()
	live := &LivePublicationsError{}
	for rows.Next() {
		var item LiveItem
		if err = rows.Scan(&item.ID, &item.Name, &item.Temporary, &live.Count); err != nil {
			return err
		}
		live.Items = append(live.Items, item)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if live.Count > 0 {
		return live
	}
	return nil
}

// workspaceResourcesSQL names a workspace's stopped-or-running tunnels that still have domains
// (args: account, team or NULL): what a change of edge ownership must point at the new edges.
const workspaceResourcesSQL = `SELECT t.id,t.stable_endpoint FROM paperboat.tunnels t WHERE ($2::text IS NOT NULL OR t.account_id=$1) AND paperboat.publication_workspace_team('tunnel',t.id) IS NOT DISTINCT FROM $2::text AND t.deleted_at IS NULL
 AND EXISTS(SELECT 1 FROM paperboat.tunnel_domains d WHERE d.tunnel_id=t.id AND d.deleted_at IS NULL)`

// ErrNewEdgesNotAddressable means a workspace's domains cannot point at the new edges yet.
var ErrNewEdgesNotAddressable = fmt.Errorf("%w: your domains cannot point at the new servers yet because none has a verified public address; wait until a server shows as ready, then try again", ErrInvalid)

// repointWorkspaceDomains runs after a workspace's edge mode flips, in the flipping transaction: it drops the
// workspace's placements on servers of the old mode and points every domain of its tunnels at the
// new edges (bumping the domain generation, so observations of the old target are ignored). Without it the
// resources would resume with records for edges that no longer serve them.
func repointWorkspaceDomains(ctx context.Context, tx *db.Tx, account string, team any, mode string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM paperboat.selfhost_placements WHERE resource_kind='tunnel' AND resource_id IN (SELECT t.id FROM paperboat.tunnels t WHERE ($2::text IS NOT NULL OR t.account_id=$1) AND paperboat.publication_workspace_team('tunnel',t.id) IS NOT DISTINCT FROM $2::text)`, account, team); err != nil {
		return err
	}
	type resource struct{ id, endpoint string }
	rows, err := tx.Query(ctx, workspaceResourcesSQL, account, team)
	if err != nil {
		return err
	}
	var resources []resource
	for rows.Next() {
		var r resource
		if err = rows.Scan(&r.id, &r.endpoint); err != nil {
			rows.Close()
			return err
		}
		resources = append(resources, r)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, r := range resources {
		targets, resolveErr := publicationdns.ResolveTargetsTx(ctx, tx, r.id, r.endpoint)
		if errors.Is(resolveErr, publicationdns.ErrSelfhostPlacementRequired) {
			return ErrNewEdgesNotAddressable
		}
		if resolveErr != nil {
			return resolveErr
		}
		host := ""
		if mode == "self-hosted-only" {
			host = targets[0]
		}
		if err = retargetDomains(ctx, tx, r.id, r.endpoint, host, targets); err != nil {
			return err
		}
	}
	return nil
}

// retargetDomains points every domain of a tunnel at targets (host is the one its dns_target names,
// empty for the managed name), resetting what was observed against the old target and bumping the generation
// that fences observations still in flight. A domain already at the target with the same records is left alone; a changed second address alone also retargets.
func retargetDomains(ctx context.Context, tx *db.Tx, tunnel, endpoint, host string, targets []string) error {
	target, err := publicationdns.Target(endpoint, host)
	if err != nil {
		return err
	}
	type domain struct{ id, hostname, provider string }
	rows, err := tx.Query(ctx, `SELECT id,hostname,dns_provider FROM paperboat.tunnel_domains WHERE tunnel_id=$1 AND deleted_at IS NULL FOR UPDATE`, tunnel)
	if err != nil {
		return err
	}
	var domains []domain
	for rows.Next() {
		var d domain
		if err = rows.Scan(&d.id, &d.hostname, &d.provider); err != nil {
			rows.Close()
			return err
		}
		domains = append(domains, d)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if len(targets) == 0 {
		targets = []string{target}
	}
	for _, d := range domains {
		if err = retargetDomain(ctx, tx, d.id, d.hostname, d.provider, target, targets); err != nil {
			return err
		}
	}
	return nil
}

func retargetDomain(ctx context.Context, tx *db.Tx, id, hostname, provider, target string, targets []string) error {
	records, err := json.Marshal(publicationdns.Records(targets, hostname, provider))
	if err != nil {
		return err
	}
	// Ownership comes from the hostname's workspace domain, so a move keeps it verified.
	_, err = tx.Exec(ctx, `UPDATE paperboat.tunnel_domains SET dns_target=$2,expected_records=$3::jsonb,
            conflict_state='clear',quarantine_until=NULL,observed_records='[]'::jsonb,
            generation=generation+1,updated_at=now() WHERE id=$1 AND (dns_target<>$2 OR expected_records<>$3::jsonb)`, id, target, records)
	return err
}
