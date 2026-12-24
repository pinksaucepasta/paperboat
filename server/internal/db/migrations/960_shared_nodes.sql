-- +goose Up
-- One own node used by several accounts, all alike. One of them is in selfhost_servers itself (whoever added it, until they leave);
-- every other account or team that was given a code has a row here, with its own two switches.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.selfhost_server_accounts (
 server_id text NOT NULL REFERENCES paperboat.selfhost_servers(server_id) ON DELETE CASCADE,
 scope_kind text NOT NULL CHECK (scope_kind IN ('account','team')),
 scope_id text NOT NULL,
 runs_tunnels boolean NOT NULL DEFAULT true,
 runs_relay boolean NOT NULL DEFAULT true,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (server_id, scope_kind, scope_id)
);
CREATE INDEX selfhost_server_accounts_scope ON paperboat.selfhost_server_accounts (scope_kind, scope_id);
-- The one-use codes. Only their hash is kept, and using one deletes it.
CREATE TABLE paperboat.selfhost_share_codes (
 code_hash bytea PRIMARY KEY CHECK (octet_length(code_hash) = 32),
 server_id text NOT NULL REFERENCES paperboat.selfhost_servers(server_id) ON DELETE CASCADE,
 scope_kind text NOT NULL, -- the workspace it was made in; it works while that one has the server
 scope_id text NOT NULL,
 created_by text NOT NULL REFERENCES paperboat.users(id) ON DELETE CASCADE,
 expires_at timestamptz NOT NULL
);
CREATE INDEX selfhost_share_codes_server ON paperboat.selfhost_share_codes (server_id);
CREATE INDEX selfhost_share_codes_created_by ON paperboat.selfhost_share_codes (created_by);
-- A server's typed ID is the same for all who have it, so it cannot be unique in one of their workspaces only.
ALTER TABLE paperboat.selfhost_servers DROP CONSTRAINT selfhost_servers_scope_kind_scope_id_slug_key;
CREATE INDEX selfhost_servers_scope ON paperboat.selfhost_servers (scope_kind, scope_id);

-- Everyone who has a server, with their own switches. All of them may see and change it alike.
CREATE VIEW paperboat.selfhost_server_scopes AS
SELECT server_id,scope_kind,scope_id,runs_tunnels,runs_relay FROM paperboat.selfhost_servers WHERE scope_id<>server_id
UNION ALL
SELECT server_id,scope_kind,scope_id,runs_tunnels,runs_relay FROM paperboat.selfhost_server_accounts;

-- Everyone an own node serves, one row per installation (its edge or its relay): the owner and the accounts it was shared with. uses
-- is that account's own switch. While the node drains, which happens once the last switch is off, whoever used it keeps it until the drain ends.
CREATE VIEW paperboat.selfhost_node_scopes AS
SELECT i.id AS installation_id,i.node_id,i.server_id,i.capability,i.scope_kind,i.scope_id,true AS owner,
 coalesce(CASE i.capability WHEN 'tunnel' THEN v.runs_tunnels ELSE v.runs_relay END,true) OR n.drain_deadline IS NOT NULL AS uses
FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
LEFT JOIN paperboat.selfhost_servers v ON v.server_id=i.server_id WHERE i.scope_kind<>'global'
UNION ALL
SELECT i.id,i.node_id,i.server_id,i.capability,a.scope_kind,a.scope_id,false,
 CASE i.capability WHEN 'tunnel' THEN a.runs_tunnels ELSE a.runs_relay END OR n.drain_deadline IS NOT NULL
FROM paperboat.selfhost_server_accounts a JOIN paperboat.selfhost_installations i ON i.server_id=a.server_id AND i.scope_kind<>'global'
JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id;

-- The one check: may this workspace send its tunnels or relay traffic over this own node. Its owner, or an account it was shared with,
-- with the switch on; a person also over what a team they are in may use.
-- +goose StatementBegin
CREATE FUNCTION paperboat.selfhost_node_usable_v1(wanted_installation text, wanted_kind text, wanted_id text) RETURNS boolean LANGUAGE plpgsql STABLE
 SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_node_scopes u WHERE u.installation_id=wanted_installation AND u.uses
  AND ((u.scope_kind=wanted_kind AND u.scope_id=wanted_id) OR (wanted_kind='account' AND paperboat.selfhost_scope_visible(u.scope_kind,u.scope_id,wanted_id)))));
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- After a workspace stopped using the edge or the relay of a server that others go on using (its switch is off, or its row is gone):
-- takes only that workspace's things off it. Its port numbers there are free again after the usual hold, a publication pinned to it is
-- pinned nowhere, its machines look for another edge, and its peers get relays without this one.
CREATE FUNCTION paperboat.selfhost_leave_v1(wanted_server text, wanted_capability text, wanted_kind text, wanted_id text, relay_grace interval) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 left_node record;
BEGIN
 SELECT i.id,i.node_id,i.scope_kind,i.scope_id,n.region INTO left_node FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
  WHERE i.server_id=wanted_server AND i.capability=wanted_capability AND i.scope_kind<>'global' ORDER BY i.state='active' DESC,i.created_at DESC LIMIT 1;
 IF NOT FOUND THEN RETURN; END IF;
 IF wanted_capability='tunnel' THEN
  UPDATE paperboat.tunnel_public_ports c SET released_at=now() WHERE c.released_at IS NULL AND c.owner=wanted_kind||':'||wanted_id
   AND (left_node.scope_kind,left_node.scope_id)<>(wanted_kind,wanted_id) AND c.pool=left_node.scope_kind||':'||left_node.scope_id||':'||left_node.region
   AND NOT EXISTS (SELECT 1 FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id AND n.region=left_node.region
    WHERE i.scope_kind=left_node.scope_kind AND i.scope_id=left_node.scope_id AND i.capability='tunnel' AND i.state='active'
     AND paperboat.selfhost_node_usable_v1(i.id,wanted_kind,wanted_id));
  DELETE FROM paperboat.selfhost_placements p WHERE p.installation_id=left_node.id AND (
   EXISTS (SELECT 1 FROM paperboat.tunnels t WHERE p.resource_kind='tunnel' AND t.id=p.resource_id
    AND CASE WHEN wanted_kind='team' THEN t.owner_team_id=wanted_id ELSE t.owner_team_id IS NULL AND t.account_id=wanted_id END)
   OR EXISTS (SELECT 1 FROM paperboat.preview_leases v WHERE p.resource_kind='preview' AND v.id=p.resource_id
    AND CASE WHEN wanted_kind='team' THEN v.owner_team_id=wanted_id ELSE v.owner_team_id IS NULL AND v.account_id=wanted_id END));
  INSERT INTO paperboat.workspace_edge_wakes(scope_kind,scope_id) VALUES(wanted_kind,wanted_id) ON CONFLICT DO NOTHING;
 ELSE
  WITH people AS (SELECT wanted_id AS id WHERE wanted_kind='account'
   UNION SELECT m.account_id FROM paperboat.team_members m WHERE wanted_kind='team' AND m.team_id=wanted_id AND m.active)
  INSERT INTO paperboat.relay_pool_handovers(node_id,account_id,close_at) SELECT left_node.node_id,u.id,now()+relay_grace FROM people p JOIN paperboat.users u ON u.id=p.id
   WHERE NOT paperboat.node_pool_eligible(left_node.node_id,u.id,'relay') ON CONFLICT DO NOTHING;
  -- as selfhost.revokeIneligibleSQL: the grants they hold end, and the next network configuration names their other relays
  UPDATE paperboat.peer_network_identities SET relay_revocation_generation=greatest(config_generation,relay_revocation_generation)+1,
   config_generation=greatest(config_generation,relay_revocation_generation)+1,updated_at=now()
   WHERE user_id IN (SELECT wanted_id WHERE wanted_kind='account' UNION SELECT m.account_id FROM paperboat.team_members m WHERE wanted_kind='team' AND m.team_id=wanted_id AND m.active);
 END IF;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Whoever added a server stops being the one who has it: the account that uses it longest gets the server's row, and the two change places,
-- each with its own switches. The numbers the others' tunnels have on it move along, because they are claimed per region of whoever has
-- the server. An account in whose region one of those numbers is taken is
-- passed over. When nobody takes it, it is no account's (scope_id is its own server_id) and its owner's switches are off: the machine
-- stays paired and idle until somebody runs an install line on it again (selfhost.JoinNode).
CREATE FUNCTION paperboat.selfhost_hand_over_v1(wanted_server text) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 old record;
 heir record;
 other record;
BEGIN
 SELECT * INTO old FROM paperboat.selfhost_servers WHERE server_id=wanted_server FOR UPDATE;
 FOR heir IN SELECT * FROM paperboat.selfhost_server_accounts WHERE server_id=wanted_server ORDER BY created_at,scope_kind,scope_id LOOP
  BEGIN
   UPDATE paperboat.selfhost_servers v SET scope_kind=heir.scope_kind,scope_id=heir.scope_id,runs_tunnels=heir.runs_tunnels,runs_relay=heir.runs_relay
    WHERE v.server_id=wanted_server;
   UPDATE paperboat.selfhost_installations SET scope_kind=heir.scope_kind,scope_id=heir.scope_id WHERE server_id=wanted_server;
   UPDATE paperboat.selfhost_server_accounts SET scope_kind=old.scope_kind,scope_id=old.scope_id,runs_tunnels=old.runs_tunnels,runs_relay=old.runs_relay
    WHERE server_id=wanted_server AND scope_kind=heir.scope_kind AND scope_id=heir.scope_id;
   PERFORM paperboat.reclaim_public_ports_v1(heir.scope_kind,heir.scope_id);
   FOR other IN SELECT scope_kind,scope_id FROM paperboat.selfhost_server_accounts WHERE server_id=wanted_server
     AND (scope_kind,scope_id)<>(old.scope_kind,old.scope_id) ORDER BY scope_kind,scope_id LOOP
    PERFORM paperboat.reclaim_public_ports_v1(other.scope_kind,other.scope_id);
   END LOOP;
   RETURN;
  EXCEPTION WHEN unique_violation THEN NULL; -- everything above is undone; the next account
  END;
 END LOOP;
 UPDATE paperboat.selfhost_servers SET scope_kind='account',scope_id=server_id,runs_tunnels=false,runs_relay=false WHERE server_id=wanted_server;
 UPDATE paperboat.selfhost_installations SET scope_kind='account',scope_id=server_id WHERE server_id=wanted_server;
 FOR other IN SELECT scope_kind,scope_id FROM paperboat.selfhost_server_accounts WHERE server_id=wanted_server ORDER BY scope_kind,scope_id LOOP
  PERFORM paperboat.reclaim_public_ports_v1(other.scope_kind,other.scope_id);
 END LOOP;
 INSERT INTO paperboat.selfhost_server_accounts(server_id,scope_kind,scope_id,runs_tunnels,runs_relay) VALUES(wanted_server,old.scope_kind,old.scope_id,old.runs_tunnels,old.runs_relay);
END $$;
-- +goose StatementEnd

-- The functions that asked for the owner or their team now ask that; nothing else in them changes, except that a region has the name
-- the workspace itself gave it.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.node_edge_eligible_core(wanted_node text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.control_tunnel_nodes n
 LEFT JOIN paperboat.managed_node_authority m ON m.node_id=n.id
 LEFT JOIN paperboat.operator_regions region ON region.id=m.region_id
 WHERE n.id=wanted_node AND (wanted_team IS NULL OR EXISTS(SELECT 1 FROM paperboat.teams t WHERE t.team_id=wanted_team AND t.deleted_at IS NULL AND NOT t.suspended)) AND (
 (paperboat.workspace_edge_mode(wanted_account,wanted_team)='managed-only'
 AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=n.id AND i.scope_kind<>'global')
 AND (m.node_id IS NULL OR(m.retired_at IS NULL AND region.enabled))
 AND(n.allowed_account_ids IS NULL OR wanted_account=ANY(n.allowed_account_ids))) OR
 (paperboat.workspace_edge_mode(wanted_account,wanted_team)='self-hosted-only' AND EXISTS(
 SELECT 1 FROM paperboat.selfhost_installations i JOIN paperboat.selfhost_pool_policies p ON i.id=ANY(p.installation_ids)
 WHERE i.node_id=n.id AND i.capability='tunnel' AND i.state='active' AND i.claim_complete
 AND i.scope_kind<>'global' AND octet_length(n.tls_spki_sha256)=32
 AND p.capability='tunnel' AND p.mode='self-hosted-only'
 AND p.scope_kind=CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END AND p.scope_id=coalesce(wanted_team,wanted_account)
 AND paperboat.selfhost_node_usable_v1(i.id,p.scope_kind,p.scope_id)
 )))));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.node_pool_eligible(wanted_node text, wanted_account text, wanted_capability text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN wanted_capability='tunnel' THEN paperboat.node_workspace_edge_eligible(wanted_node,wanted_account,NULL)
 WHEN wanted_capability='relay' THEN EXISTS(SELECT 1 FROM paperboat.control_tunnel_nodes n
 LEFT JOIN paperboat.selfhost_installations i ON i.node_id=n.id
 LEFT JOIN paperboat.managed_node_authority m ON m.node_id=n.id
 LEFT JOIN paperboat.operator_regions r ON r.id=m.region_id
 LEFT JOIN paperboat.selfhost_pool_policies p ON p.scope_kind='account' AND p.scope_id=wanted_account AND p.capability='relay'
 WHERE n.id=wanted_node AND (
 ((i.id IS NULL OR(i.scope_kind='global' AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32)) AND(m.node_id IS NULL OR(m.retired_at IS NULL AND r.enabled)) AND coalesce(p.mode,'mixed')='mixed' AND(n.allowed_account_ids IS NULL OR wanted_account=ANY(n.allowed_account_ids))) OR
 (i.scope_kind<>'global' AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32 AND i.capability='relay' AND paperboat.selfhost_node_usable_v1(i.id,'account',wanted_account) AND(p.scope_id IS NULL OR i.id=ANY(p.installation_ids))))) ELSE false END);
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.own_region_ip_v1(wanted_kind text, wanted_id text, wanted_region text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT coalesce(host(n.public_ingress_ipv4),host(n.public_ingress_ipv6)) FROM paperboat.selfhost_pool_policies p
 JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active' AND i.scope_kind<>'global'
  AND paperboat.selfhost_node_usable_v1(i.id,p.scope_kind,p.scope_id)
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id AND n.region=wanted_region
 WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=wanted_kind AND p.scope_id=wanted_id
  AND n.public_ingress_verified_at IS NOT NULL AND n.public_ingress_failed_at IS NULL AND coalesce(n.public_ingress_ipv4,n.public_ingress_ipv6) IS NOT NULL
 ORDER BY (n.state='ready' AND n.ready AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds') IS TRUE DESC,
  n.public_ingress_ipv4 IS NULL,i.created_at,i.id LIMIT 1
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.tunnel_entry_v1(wanted_tunnel text) RETURNS TABLE(id text, host text, name text, online boolean) LANGUAGE sql STABLE AS $$
 SELECT t.region,paperboat.tunnel_region_host_v1(t.kind,t.id,t.region,t.own,t.base),
  CASE WHEN t.own THEN coalesce((SELECT r.name FROM paperboat.own_tunnel_regions_v1(t.kind,t.id) r WHERE r.id=t.region),t.region)
   ELSE coalesce((SELECT o.display_name FROM paperboat.operator_regions o WHERE o.id=t.region),t.region) END,
  EXISTS (SELECT 1 FROM paperboat.control_tunnel_nodes n WHERE n.region=t.region AND n.roles @> ARRAY['edge']::text[]
   AND n.state IN ('ready','draining') AND n.last_heartbeat_at>now()-interval '15 seconds' AND (n.drain_deadline IS NULL OR n.drain_deadline>now()) AND n.public_ingress_failed_at IS NULL
   AND CASE WHEN t.own THEN EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids)
      WHERE p.capability='tunnel' AND p.scope_kind=t.kind AND p.scope_id=t.id AND i.node_id=n.id AND i.state='active'
       AND paperboat.selfhost_node_usable_v1(i.id,t.kind,t.id))
     ELSE EXISTS (SELECT 1 FROM paperboat.managed_node_authority m JOIN paperboat.operator_regions o ON o.id=m.region_id AND o.enabled
      WHERE m.node_id=n.id AND m.retired_at IS NULL) END)
 FROM (SELECT x.entry_region AS region,substring(x.stable_endpoint from position('.' in x.stable_endpoint)+1) AS base,s.kind,s.id,EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p
   WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=s.kind AND p.scope_id=s.id) AS own
  FROM paperboat.tunnels x CROSS JOIN LATERAL (SELECT CASE WHEN x.owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(x.owner_team_id,x.account_id) AS id) s
  WHERE x.id=wanted_tunnel AND x.entry_region IS NOT NULL AND EXISTS (SELECT 1 FROM paperboat.tunnel_routes r
   WHERE r.tunnel_id=x.id AND r.protocol IN ('tcp','udp') AND (r.deleted_at IS NULL OR x.desired_state='deleted'))) t
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.own_tunnel_regions_v1(wanted_kind text, wanted_id text) RETURNS TABLE(id text, name text, online boolean, rank bigint)
LANGUAGE sql STABLE AS $$
 SELECT r.id,r.name,r.online,row_number() OVER (ORDER BY array_position(s.regions,r.id) NULLS LAST,r.id)
 FROM (SELECT n.region AS id,coalesce(min(mine.display_name),min(named.display_name),n.region) AS name,
   bool_or(n.state='ready' AND n.ready AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds'
    AND n.public_ingress_failed_at IS NULL) IS TRUE AS online
  FROM paperboat.selfhost_pool_policies p
  JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active' AND i.scope_kind<>'global'
   AND paperboat.selfhost_node_usable_v1(i.id,p.scope_kind,p.scope_id)
  JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id AND n.region IS NOT NULL
  LEFT JOIN paperboat.selfhost_regions mine ON mine.scope_kind=wanted_kind AND mine.scope_id=wanted_id AND mine.slug=n.region
  LEFT JOIN paperboat.selfhost_regions named ON named.scope_kind=i.scope_kind AND named.scope_id=i.scope_id AND named.slug=n.region
   AND paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,wanted_id) -- never the name an unrelated owner chose
  WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=wanted_kind AND p.scope_id=wanted_id GROUP BY n.region) r
 LEFT JOIN paperboat.workspace_edge_sets s ON s.scope_kind=wanted_kind AND s.scope_id=wanted_id AND s.mode='self-hosted-only'
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
