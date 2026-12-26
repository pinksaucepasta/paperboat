package selfhost

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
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

// Whose bell a notice about node $1 goes to, and what each of them calls it; nobody's for Paperboat's own servers, whose state the
// admin panel shows.
const (
	// everyone who has it: the account, or active team members who manage settings
	noticeEveryoneSQL = `SELECT DISTINCT ON (who) who,name FROM (SELECT recipient.account_id AS who,u.name,u.scope_kind,u.scope_id
 FROM paperboat.selfhost_node_scopes u JOIN paperboat.selfhost_installations i ON i.id=u.installation_id AND i.state='active'
 CROSS JOIN LATERAL (SELECT u.scope_id WHERE u.scope_kind='account' UNION ALL
  SELECT m.id FROM paperboat.team_member_ids_with_permission(CASE u.scope_kind WHEN 'team' THEN u.scope_id END,'settings.manage') m(id)) recipient(account_id)
 WHERE u.node_id=$1 AND u.scope_id IS DISTINCT FROM u.server_id) a WHERE who IS NOT NULL ORDER BY who,scope_kind,scope_id`
	// whoever asked for its update, if they still have it
	noticeRequesterSQL = `SELECT r.requested_by,paperboat.node_name_v1(r.node_id,'account',r.requested_by) FROM paperboat.selfhost_update_requests r WHERE r.node_id=$1
 AND paperboat.node_name_v1(r.node_id,'account',r.requested_by) IS NOT NULL
 AND EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=r.node_id AND i.state='active' AND i.scope_kind<>'global')`
)

// notify puts a notice in the bell of each person in audience, in words with their own name for the node. One notice per key and
// person, ever: a repeat is a no-op.
func (s *Service) notify(ctx context.Context, audience, node, key, severity string, words func(name string) (title, body string)) error {
	rows, err := s.database.SQL().QueryContext(ctx, audience, node)
	if err != nil {
		return err
	}
	people := map[string]string{}
	for rows.Next() {
		var who, name string
		if err = rows.Scan(&who, &name); err != nil {
			return errors.Join(err, rows.Close())
		}
		people[who] = name
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for who, name := range people {
		title, body := words(name)
		if _, err = s.database.SQL().ExecContext(ctx, `INSERT INTO paperboat.announcements(id,kind,title,body,link_url,severity,dismissible,audience_kind,audience_value,starts_at,ends_at,created_by,idempotency_key)
VALUES('ann_'||gen_random_uuid(),'notice',$1,$2,'/network/regions',$3,true,'user',$4::text,$5,$6,'system',$7::text||':'||$4::text)
ON CONFLICT (created_by,idempotency_key) DO NOTHING`, announcements.Clip(title, announcements.MaxTitle), announcements.Clip(body, announcements.MaxBody), severity, who, s.now().UTC(), s.now().UTC().Add(noticeLifetime), key); err != nil {
			return err
		}
	}
	return nil
}

// NodeUpdateState answers, for a component at version, the newer published release (available) and, below the
// floor, why and how to update (required); controlplane.NodeUpdateState with the app's floors.
type NodeUpdateState func(ctx context.Context, component, version string) (available, required string)

// NotifyNodeUpdates tells everyone who has a self-hosted node, once per release, that it is outdated or below the update
// floor.
func (s *Service) NotifyNodeUpdates(ctx context.Context, state NodeUpdateState) error {
	// One notice a machine: pbh updates both of its roles at once, and a role that is off reports no version.
	rows, err := s.database.SQL().QueryContext(ctx, `SELECT DISTINCT ON (i.installation_public_key) i.node_id,i.capability,c.version
FROM paperboat.selfhost_installations i JOIN paperboat.node_capacity c ON c.node_id=i.node_id
LEFT JOIN paperboat.selfhost_servers v ON v.server_id=i.server_id
WHERE i.state='active' AND i.claim_complete AND c.version<>'' AND CASE i.capability WHEN 'tunnel' THEN v.server_id IS NULL OR `+serverRunsTunnelsSQL+` ELSE v.server_id IS NULL OR `+serverRunsRelaySQL+` END
ORDER BY i.installation_public_key,i.capability DESC`)
	if err != nil {
		return err
	}
	type node struct{ id, capability, version string }
	var nodes []node
	for rows.Next() {
		var n node
		if err = rows.Scan(&n.id, &n.capability, &n.version); err != nil {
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
			err = s.notify(ctx, noticeEveryoneSQL, n.id, "node-update-required:"+n.id+":"+component+":"+n.version, "warning", func(name string) (string, string) {
				return "Update required: " + name, required
			})
		case available != "":
			err = s.notify(ctx, noticeEveryoneSQL, n.id, "node-update-available:"+n.id+":"+component+":"+available, "info", func(name string) (string, string) {
				return "Update available: " + name, fmt.Sprintf("%s runs %s. Press Update on it to get %s.", name, n.version, available)
			})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// notifyUpdateFinished tells whoever asked for an update how it ended: succeeded, rolled back, or failed with why.
func (s *Service) notifyUpdateFinished(ctx context.Context, node, requestID, state, target, detail, reference string) error {
	severity := "info"
	if state != "succeeded" {
		severity = "warning"
	}
	return s.notify(ctx, noticeRequesterSQL, node, "node-update:"+requestID+":"+state, severity, func(name string) (string, string) {
		if state == "succeeded" {
			return "Updated: " + name, name + " now runs " + target + "."
		}
		body := name + " did not update to " + target + ": " + detail
		if state == "rolled_back" {
			body += " It rolled back and runs its previous release."
		}
		if reference != "" {
			body += " Support reference " + reference + "."
		}
		return "Update failed: " + name, body
	})
}
