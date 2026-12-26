package selfhost

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"
)

// ReleaseComponent is the release component an installation's capability runs: "edge" for a tunnel server, "relay" for a relay.
func ReleaseComponent(capability string) string {
	switch capability {
	case "tunnel":
		return "edge"
	case "relay":
		return "relay"
	}
	return ""
}

// noticeLifetime is how long a node notice stays in the bell (announcements retention removes it after).
const noticeLifetime = 30 * 24 * time.Hour

// Whose bell a notice about node $7 goes to; nobody's for Paperboat's own servers, whose state the admin panel shows.
const (
	// everyone who has it: the account, or active team members who manage settings
	noticeEveryoneSQL = `SELECT u.scope_id AS who FROM paperboat.selfhost_node_scopes u
 JOIN paperboat.selfhost_installations i ON i.id=u.installation_id AND i.state='active'
 WHERE u.node_id=$7 AND u.scope_kind='account' AND u.scope_id IS DISTINCT FROM u.server_id
 UNION
 SELECT recipient.account_id FROM paperboat.selfhost_node_scopes u
 JOIN paperboat.selfhost_installations i ON i.id=u.installation_id AND i.state='active'
 CROSS JOIN LATERAL paperboat.team_member_ids_with_permission(u.scope_id,'settings.manage') recipient(account_id)
 WHERE u.node_id=$7 AND u.scope_kind='team' AND u.scope_id IS DISTINCT FROM u.server_id`
	// whoever asked for its update
	noticeRequesterSQL = `SELECT r.requested_by FROM paperboat.selfhost_update_requests r WHERE r.node_id=$7
 AND EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=r.node_id AND i.state='active' AND i.scope_kind<>'global')`
)

// notify puts a notice in the bell of each person in audience. One notice per key and person, ever: a repeat is a no-op.
func (s *Service) notify(ctx context.Context, audience, node, key, severity, title, body string) error {
	_, err := s.database.SQL().ExecContext(ctx, `INSERT INTO paperboat.announcements(id,kind,title,body,link_url,severity,dismissible,audience_kind,audience_value,starts_at,ends_at,created_by,idempotency_key)
SELECT 'ann_'||gen_random_uuid(),'notice',$1,$2,'/network/regions',$3,true,'user',a.who,$4,$5,'system',$6||':'||a.who
FROM (`+audience+`) a(who) WHERE a.who IS NOT NULL
ON CONFLICT (created_by,idempotency_key) DO NOTHING`, clip(title, 80), clip(body, 280), severity, s.now().UTC(), s.now().UTC().Add(noticeLifetime), key, node)
	return err
}

// clip shortens text to at most n characters (announcements' limits), on a rune boundary.
func clip(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n-1]) + "…"
}

// NodeUpdateState answers, for a component at version, the newer published release (available) and, below the
// floor, why and how to update (required); controlplane.NodeUpdateState with the app's floors.
type NodeUpdateState func(ctx context.Context, component, version string) (available, required string)

// NotifyNodeUpdates tells everyone who has a self-hosted node, once per release, that it is outdated or below the update
// floor.
func (s *Service) NotifyNodeUpdates(ctx context.Context, state NodeUpdateState) error {
	// One notice a machine: pbh updates both of its roles at once, and a role that is off reports no version.
	rows, err := s.database.SQL().QueryContext(ctx, `SELECT DISTINCT ON (i.installation_public_key) i.node_id,i.capability,i.name,c.version
FROM paperboat.selfhost_installations i JOIN paperboat.node_capacity c ON c.node_id=i.node_id
LEFT JOIN paperboat.selfhost_servers v ON v.server_id=i.server_id
WHERE i.state='active' AND i.claim_complete AND c.version<>'' AND CASE i.capability WHEN 'tunnel' THEN v.server_id IS NULL OR `+serverRunsTunnelsSQL+` ELSE v.server_id IS NULL OR `+serverRunsRelaySQL+` END
ORDER BY i.installation_public_key,i.capability DESC`)
	if err != nil {
		return err
	}
	type node struct{ id, capability, name, version string }
	var nodes []node
	for rows.Next() {
		var n node
		if err = rows.Scan(&n.id, &n.capability, &n.name, &n.version); err != nil {
			rows.Close()
			return err
		}
		nodes = append(nodes, n)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, n := range nodes {
		component := ReleaseComponent(n.capability)
		available, required := state(ctx, component, n.version)
		switch {
		case required != "":
			err = s.notify(ctx, noticeEveryoneSQL, n.id, "node-update-required:"+n.id+":"+component+":"+n.version, "warning", "Update required: "+n.name, required)
		case available != "":
			err = s.notify(ctx, noticeEveryoneSQL, n.id, "node-update-available:"+n.id+":"+component+":"+available, "info", "Update available: "+n.name,
				fmt.Sprintf("%s runs %s. Press Update on it to get %s.", n.name, n.version, available))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// notifyUpdateFinished tells whoever asked for an update how it ended: succeeded, rolled back, or failed with why.
func (s *Service) notifyUpdateFinished(ctx context.Context, node, requestID, state, target, detail, reference string) error {
	var name string
	if err := s.database.SQL().QueryRowContext(ctx, `SELECT name FROM paperboat.selfhost_installations WHERE node_id=$1 AND state='active' ORDER BY created_at LIMIT 1`, node).Scan(&name); err != nil {
		return err
	}
	severity, title, body := "info", "Updated: "+name, name+" now runs "+target+"."
	if state != "succeeded" {
		severity, title = "warning", "Update failed: "+name
		body = name + " did not update to " + target + ": " + detail
		if state == "rolled_back" {
			body += " It rolled back and runs its previous release."
		}
		if reference != "" {
			body += " Support reference " + reference + "."
		}
	}
	return s.notify(ctx, noticeRequesterSQL, node, "node-update:"+requestID+":"+state, severity, title, body)
}
