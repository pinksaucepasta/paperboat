-- +goose Up
-- A tunnel is no longer pinned to one own server: every edge of the workspace serves it (1230). Nothing reads the pins from here on;
-- their tables go in 1232, once no server that reads them runs.
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
-- Migration 884's function without the pin: a workspace on its own edges is exempt by its mode.
CREATE OR REPLACE FUNCTION paperboat.workspace_navigation_gated(wanted_kind text, wanted_id text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT wanted_team IS NULL
  AND coalesce((SELECT w.product_code FROM paperboat.billing_workspaces w
   WHERE w.user_id=wanted_account AND w.team_id IS NULL AND paperboat.billing_workspace_paid_until(w)>now()),'') NOT LIKE 'pro-%'
  AND NOT EXISTS(SELECT 1 FROM paperboat.billing_workspace_grants g WHERE g.workspace_id='personal:'||wanted_account
   AND g.kind='public_browser' AND g.revoked_at IS NULL AND (g.ends_at IS NULL OR g.ends_at>now()))
  AND paperboat.workspace_edge_mode(wanted_account,NULL) IS DISTINCT FROM 'self-hosted-only'
  AND NOT EXISTS(SELECT 1 FROM paperboat.installation_edition e WHERE e.edition='core'));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Migration 1052's function without the pins.
CREATE OR REPLACE FUNCTION paperboat.selfhost_leave_v1(wanted_server text, wanted_capability text, wanted_kind text, wanted_id text, relay_grace interval) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 left_node record;
BEGIN
 SELECT i.id,i.node_id INTO left_node FROM paperboat.selfhost_installations i
  WHERE i.server_id=wanted_server AND i.capability=wanted_capability AND i.scope_kind<>'global' ORDER BY i.state='active' DESC,i.created_at DESC LIMIT 1;
 IF NOT FOUND THEN RETURN; END IF;
 IF wanted_capability='tunnel' THEN
  IF paperboat.selfhost_node_usable_v1(left_node.id,wanted_kind,wanted_id) THEN -- through a team: the tunnels stay on it
   PERFORM paperboat.selfhost_follow_region_v1(left_node.node_id,wanted_kind,wanted_id);
  ELSE
   UPDATE paperboat.tunnel_public_ports SET released_at=now() WHERE released_at IS NULL AND owner=wanted_kind||':'||wanted_id AND pool='node:'||left_node.id;
  END IF;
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

DROP FUNCTION paperboat.selfhost_route_handoff_held(text,text,text);
DROP FUNCTION paperboat.selfhost_preview_handoff_held(text,text,text);
DROP FUNCTION paperboat.selfhost_handoff_node_held(text,text,text,text,text,text);

-- +goose Down
SELECT 1;
