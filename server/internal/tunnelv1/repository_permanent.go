package tunnelv1

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

var (
	ErrPreviewNotFound = errors.New("preview not found")
	// ErrPreviewEnded: the preview stopped, or somebody made it permanent already.
	ErrPreviewEnded = errors.New("preview has ended")
	// ErrPreviewNotPermanent: its target or kind has no tunnel counterpart.
	ErrPreviewNotPermanent = errors.New("this tunnel cannot be made permanent")
	// ErrPreviewOwnerOnly: the tunnel belongs to the account that shared the preview, so only it creates one.
	ErrPreviewOwnerOnly = errors.New("only the person who shared this tunnel can make it permanent")
)

// PreviewSource is the part of a preview the tunnel it becomes is created from. Create checks it again under the
// preview's row lock.
type PreviewSource struct {
	ID, AccountID, TeamID, MachineID string
	Scheme, Address, HostHeader      string
	AccessMode, Endpoint             string
}

// PreviewSource reads a preview the actor may manage.
func (r *SQLRepository) PreviewSource(ctx context.Context, actor, previewID string) (PreviewSource, error) {
	source := PreviewSource{ID: previewID}
	var lazy bool
	err := r.db.Pool().QueryRow(ctx, `SELECT account_id,coalesce(owner_team_id,''),owner_machine_id,target_scheme,target_address,coalesce(host_header,''),access_mode,endpoint,owner_session_kind='lazy_runtime'
FROM paperboat.preview_leases WHERE id=$2 AND paperboat.preview_management_allowed($1,id)`, actor, previewID).Scan(
		&source.AccountID, &source.TeamID, &source.MachineID, &source.Scheme, &source.Address, &source.HostHeader, &source.AccessMode, &source.Endpoint, &lazy)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return PreviewSource{}, ErrPreviewNotFound
	case err != nil:
		return PreviewSource{}, translate(err)
	case source.AccountID != actor:
		return PreviewSource{}, ErrPreviewOwnerOnly
	case lazy:
		return PreviewSource{}, ErrPreviewNotPermanent
	}
	return source, nil
}

// claimPreviewTx turns the preview's place over to the tunnel about to be created: from here it no longer counts against
// the plan (the tunnel takes its slot) and its address belongs to the tunnel. A preview that changed since it was read
// is refused, so the tunnel never gets settings the preview no longer has.
func claimPreviewTx(ctx context.Context, tx *db.Tx, input CreateRecord) error {
	now := PreviewSource{ID: input.Preview.ID}
	var live bool
	err := tx.QueryRow(ctx, `SELECT account_id,coalesce(owner_team_id,''),owner_machine_id,target_scheme,target_address,coalesce(host_header,''),access_mode,endpoint,
 terminal_state='active' AND lease_deadline>now() AND (user_deadline IS NULL OR user_deadline>now()) AND NOT EXISTS(SELECT 1 FROM preview_handovers h WHERE h.preview_id=preview_leases.id)
FROM preview_leases WHERE id=$1 AND owner_session_kind<>'lazy_runtime' FOR UPDATE`, input.Preview.ID).Scan(
		&now.AccountID, &now.TeamID, &now.MachineID, &now.Scheme, &now.Address, &now.HostHeader, &now.AccessMode, &now.Endpoint, &live)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrPreviewNotFound
	case err != nil:
		return translate(err)
	case !live:
		return ErrPreviewEnded
	case now != *input.Preview:
		return ErrGenerationConflict
	}
	// A private TCP tunnel has no list of people; dropping the preview's would let more people in.
	if input.Origin.Scheme == "tcp" {
		var limited bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM browser_viewer_policies WHERE resource_kind='preview' AND resource_id=$1 AND audience<>'owner')`, now.ID).Scan(&limited); err != nil {
			return translate(err)
		}
		if limited {
			return ErrPreviewNotPermanent
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO preview_handovers(preview_id,tunnel_id,policy_generation)
SELECT r.id,$2,coalesce((SELECT generation FROM browser_viewer_policies WHERE resource_kind='preview' AND resource_id=r.id AND route_id=r.id),r.revision) FROM endpoint_routes r WHERE r.id=$1`, now.ID, input.TunnelID); err != nil {
		return translate(err)
	}
	moved, err := tx.Exec(ctx, `UPDATE managed_hostnames SET resource_kind='tunnel',resource_id=$2 WHERE hostname=$3 AND resource_kind='preview' AND resource_id=$1`,
		now.ID, input.TunnelID, strings.TrimPrefix(now.Endpoint, "https://"))
	if err != nil {
		return translate(err)
	}
	if moved.RowsAffected() != 1 {
		return fmt.Errorf("%w: the preview does not hold its address", ErrConflict)
	}
	// The time limit goes: the preview only waits for the edges to serve the tunnel now. Its lease ended with the limit,
	// so it gets the time its machine needs to renew it (every minute).
	_, err = tx.Exec(ctx, `UPDATE preview_leases SET user_deadline=NULL,lease_deadline=GREATEST(lease_deadline,now()+interval '5 minutes') WHERE id=$1`, now.ID)
	return translate(err)
}

// movePreviewAccessTx copies who may open the preview (and from where, and under which names) to its new tunnel, with the
// same generations, so nobody gains or loses access and a visitor who signed in stays signed in.
func movePreviewAccessTx(ctx context.Context, tx *db.Tx, previewID string, tunnel dbsqlc.Tunnel, route dbsqlc.TunnelRoute, now time.Time) error {
	rows, err := tx.Query(ctx, `SELECT team_id FROM team_resource_bindings WHERE resource_kind='preview' AND resource_id=$1 AND active AND team_id IS DISTINCT FROM $2`, previewID, tunnel.OwnerTeamID)
	if err != nil {
		return translate(err)
	}
	shared, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return translate(err)
	}
	for _, team := range shared {
		if err := teams.CheckResourceCapTx(ctx, tx, team, "tunnel"); err != nil {
			return err
		}
	}
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation)
SELECT team_id,'tunnel',$2,owner_account,active,generation FROM team_resource_bindings WHERE resource_kind='preview' AND resource_id=$1
ON CONFLICT(team_id,resource_kind,resource_id) DO UPDATE SET active=EXCLUDED.active,generation=EXCLUDED.generation`, []any{previewID, tunnel.ID}},
		{`INSERT INTO team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active)
SELECT team_id,account_id,'tunnel',$2,permission,generation,active FROM team_resource_grants WHERE resource_kind='preview' AND resource_id=$1
ON CONFLICT(team_id,account_id,resource_kind,resource_id,permission) DO UPDATE SET active=EXCLUDED.active,generation=EXCLUDED.generation`, []any{previewID, tunnel.ID}},
		// A public preview ignores a team list kept from the Free plan and admits its owner only; a tunnel would honour it.
		{`INSERT INTO browser_viewer_policies(resource_kind,resource_id,route_id,owner_account_id,audience,team_id,allowed_emails,email_domain,generation,updated_by_account)
SELECT 'tunnel',$2,$3,v.owner_account_id,CASE WHEN x.owner_only THEN 'owner' ELSE v.audience END,CASE WHEN x.owner_only THEN NULL ELSE v.team_id END,v.allowed_emails,v.email_domain,v.generation,v.updated_by_account
FROM browser_viewer_policies v JOIN preview_leases p ON p.id=v.resource_id
CROSS JOIN LATERAL (SELECT v.audience='team' AND p.access_mode='public' AND NOT workspace_navigation_gated('preview',p.id,p.account_id,p.owner_team_id) AS owner_only) x
WHERE v.resource_kind='preview' AND v.resource_id=$1 AND v.route_id=$1 AND $4='http'`, []any{previewID, tunnel.ID, route.ID, route.Protocol}},
		{`UPDATE preview_handovers SET tunnel_policy_generation=(SELECT viewer_policy_generation FROM current_tunnel_route_viewer_policy WHERE route_id=$2) WHERE preview_id=$1`, []any{previewID, route.ID}},
		{`INSERT INTO access_ip_rules(resource_kind,resource_id,allow_cidrs,deny_cidrs,updated_by)
SELECT 'tunnel',$2,allow_cidrs,deny_cidrs,updated_by FROM access_ip_rules WHERE resource_kind='preview' AND resource_id=$1`, []any{previewID, tunnel.ID}},
		{`UPDATE access_keys SET resource_kind='tunnel',resource_id=$2 WHERE resource_kind='preview' AND resource_id=$1`, []any{previewID, tunnel.ID}},
		{`INSERT INTO selfhost_placements(resource_kind,resource_id,installation_id)
SELECT 'tunnel',$2,installation_id FROM selfhost_placements WHERE resource_kind='preview' AND resource_id=$1`, []any{previewID, tunnel.ID}},
		// The domain keeps its id (an edge refuses another domain's certificate for a name it serves); the higher
		// generation lets the tunnel's certificate replace the preview's there.
		{`INSERT INTO tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,observed_records,
 certificate_strategy,certificate_reference,certificate_state,certificate_expires_at,certificate_renewal_attempted_at,certificate_failure_code,caa_state,conflict_state,
 generation,created_at,updated_at,dns_provider,expected_records,dns_last_checked_at,dns_next_check_at,dns_ttl_seconds,verification_attempts,workspace_domain_id)
SELECT id,account_id,$2,$3,hostname,match_type,ownership_challenge_reference,dns_target,observed_records,
 certificate_strategy,certificate_reference,certificate_state,certificate_expires_at,certificate_renewal_attempted_at,certificate_failure_code,caa_state,conflict_state,
 generation+1,created_at,$4::timestamptz,dns_provider,expected_records,dns_last_checked_at,dns_next_check_at,dns_ttl_seconds,verification_attempts,workspace_domain_id
FROM preview_domains WHERE preview_id=$1 AND deleted_at IS NULL`, []any{previewID, tunnel.ID, route.ID, now}},
		// The same certificate, bound to the tunnel. The preview's record is superseded, not revoked: the edges keep
		// serving it until the certificate worker has given them the tunnel's.
		{`WITH held AS (UPDATE tunnel_certificate_records SET state='superseded',updated_at=$4::timestamptz WHERE target_kind='preview_lease' AND preview_id=$1 AND state='active' RETURNING *)
INSERT INTO tunnel_certificate_records(id,domain_id,account_id,user_account_id,tunnel_id,route_id,target_kind,hostname,leaf_hostname,domain_generation,certificate_generation,
 strategy,state,certificate_reference,master_key_reference,certificate_ciphertext,private_key_ciphertext,fingerprint,issuer,not_before,expires_at,renewal_at,created_at,updated_at)
SELECT 'certificate_'||gen_random_uuid(),d.id,c.account_id,c.user_account_id,$2,$3,'durable_route',c.hostname,c.leaf_hostname,d.generation,
 (SELECT max(o.certificate_generation)+1 FROM tunnel_certificate_records o WHERE o.domain_id=c.domain_id),
 c.strategy,'staged',c.certificate_reference,c.master_key_reference,c.certificate_ciphertext,c.private_key_ciphertext,c.fingerprint,c.issuer,c.not_before,c.expires_at,c.renewal_at,$4::timestamptz,$4::timestamptz
FROM held c JOIN tunnel_domains d ON d.id=c.domain_id AND d.tunnel_id=$2`, []any{previewID, tunnel.ID, route.ID, now}},
		// A second statement: the active-certificate index still sees the preview's row in the one above.
		{`UPDATE tunnel_certificate_records SET state='active' WHERE target_kind='durable_route' AND tunnel_id=$1 AND state='staged'`, []any{tunnel.ID}},
		// A domain still without a certificate serves nothing on the preview; only the tunnel goes on getting one.
		{`DELETE FROM preview_domains WHERE preview_id=$1 AND certificate_state<>'ready'`, []any{previewID}},
	} {
		if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
			return translate(err)
		}
	}
	return nil
}

// previewDrain is how long streams already open on a preview may go on after every edge serves the tunnel it became
// (new requests go to the tunnel).
const previewDrain = 15 * time.Minute

// SettlePreviewHandovers ends the previews whose tunnel every edge serves, after previewDrain for the streams still open
// on them. A preview whose machine goes away, or whose tunnel changes, ends without this (its lease; migration 660).
func (r *SQLRepository) SettlePreviewHandovers(ctx context.Context, now time.Time) error {
	if _, err := r.db.Pool().Exec(ctx, `UPDATE paperboat.preview_handovers h SET ends_at=$1::timestamptz+make_interval(secs=>$2)
FROM paperboat.preview_leases p WHERE p.id=h.preview_id AND p.terminal_state='active' AND h.ends_at IS NULL
 AND (SELECT bool_and(paperboat.endpoint_route_ready(er.id,$1,true)) FROM paperboat.tunnel_routes tr JOIN paperboat.endpoint_routes er ON er.tunnel_route_id=tr.id
  WHERE tr.tunnel_id=h.tunnel_id AND tr.desired_state='active' AND tr.deleted_at IS NULL)`, now, previewDrain.Seconds()); err != nil {
		return translate(err)
	}
	_, err := r.db.Pool().Exec(ctx, `SELECT paperboat.stop_permanent_preview(h.preview_id) FROM paperboat.preview_handovers h
JOIN paperboat.preview_leases p ON p.id=h.preview_id WHERE p.terminal_state='active' AND h.ends_at<=$1`, now)
	return translate(err)
}
