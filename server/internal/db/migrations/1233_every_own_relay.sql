-- +goose Up
-- A server works only in the workspaces that have it: a person's own workspace no longer uses the servers of the teams they are in, and
-- a suspended team's servers serve that team no longer. Every own relay counts, also one added later: the policy only says whether
-- Paperboat's, the own ones or both are used.
SET LOCAL lock_timeout = '5s';

-- The one check: may this workspace send its tunnels or relay traffic over this own node.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.selfhost_node_usable_v1(wanted_installation text, wanted_kind text, wanted_id text) RETURNS boolean LANGUAGE plpgsql STABLE
 SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_node_scopes u WHERE u.installation_id=wanted_installation AND u.uses
  AND u.scope_kind=wanted_kind AND u.scope_id=wanted_id
  AND (wanted_kind='account' OR EXISTS(SELECT 1 FROM paperboat.teams t WHERE t.team_id=wanted_id AND t.deleted_at IS NULL AND NOT t.suspended))));
END $$;
-- +goose StatementEnd

-- May the relay wanted_node carry the connections of a workspace: wanted_account's own (wanted_team NULL), by its relay policy, or a
-- team's, which has no policy and uses Paperboat's and its own.
-- +goose StatementBegin
CREATE FUNCTION paperboat.relay_workspace_eligible_v1(wanted_node text, wanted_account text, wanted_team text) RETURNS boolean LANGUAGE plpgsql STABLE
 SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.control_tunnel_nodes n
 LEFT JOIN paperboat.selfhost_installations i ON i.node_id=n.id
 LEFT JOIN paperboat.managed_node_authority m ON m.node_id=n.id
 LEFT JOIN paperboat.operator_regions r ON r.id=m.region_id
 LEFT JOIN paperboat.selfhost_pool_policies p ON wanted_team IS NULL AND p.scope_kind='account' AND p.scope_id=wanted_account AND p.capability='relay'
 WHERE n.id=wanted_node AND (
 ((i.id IS NULL OR(i.scope_kind='global' AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32)) AND(m.node_id IS NULL OR(m.retired_at IS NULL AND r.enabled)) AND coalesce(p.mode,'mixed')<>'self-hosted-only' AND(n.allowed_account_ids IS NULL OR wanted_account=ANY(n.allowed_account_ids))) OR
 (i.scope_kind<>'global' AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32 AND i.capability='relay' AND coalesce(p.mode,'mixed')<>'managed-only'
  AND paperboat.selfhost_node_usable_v1(i.id,CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END,coalesce(wanted_team,wanted_account))))));
END $$;
-- +goose StatementEnd

-- For a relay this is whether a person's logins may use it at all: for their own workspace or for a team they are in. Which of their
-- connections it carries is in the relay grant (peersessions.relayGrants).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.node_pool_eligible(wanted_node text, wanted_account text, wanted_capability text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 RETURN (SELECT CASE WHEN wanted_capability='tunnel' THEN paperboat.node_workspace_edge_eligible(wanted_node,wanted_account,NULL)
 WHEN wanted_capability='relay' THEN paperboat.relay_workspace_eligible_v1(wanted_node,wanted_account,NULL)
  OR EXISTS(SELECT 1 FROM paperboat.team_members m JOIN paperboat.teams t ON t.team_id=m.team_id AND t.deleted_at IS NULL AND NOT t.suspended
   WHERE m.account_id=wanted_account AND m.active AND paperboat.relay_workspace_eligible_v1(wanted_node,wanted_account,m.team_id))
 ELSE false END);
END
$function$;
-- +goose StatementEnd

-- Those of the subjects (an account and its endpoint, a machine or a login) that may use the relay wanted_node: a machine by the
-- workspace it is in, a login by node_pool_eligible. One statement for the whole list, asked every second (693).
DROP FUNCTION paperboat.relay_eligible_accounts(text,text[]);
-- +goose StatementBegin
CREATE FUNCTION paperboat.relay_eligible_subjects_v1(wanted_node text, accounts text[], endpoints text[]) RETURNS TABLE(account_id text, endpoint_id text)
    LANGUAGE plpgsql STABLE ROWS 1000
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY WITH node AS MATERIALIZED (
  SELECT n.allowed_account_ids, (i.id IS NULL OR (i.scope_kind = 'global' AND i.state = 'active' AND i.claim_complete AND octet_length(n.tls_spki_sha256) = 32))
    AND (ma.node_id IS NULL OR (ma.retired_at IS NULL AND region.enabled)) AS managed
  FROM control_tunnel_nodes n LEFT JOIN selfhost_installations i ON i.node_id = n.id
  LEFT JOIN managed_node_authority ma ON ma.node_id = n.id LEFT JOIN operator_regions region ON region.id = ma.region_id
  WHERE n.id = wanted_node
 ), subject AS MATERIALIZED (
  SELECT x.account, x.endpoint, m.id IS NOT NULL AS machine, coalesce(m.owner_team_id, '') AS team
  FROM unnest(accounts, endpoints) x(account, endpoint) LEFT JOIN user_machines m ON m.id = x.endpoint AND m.user_id = x.account
 ), eligible AS MATERIALIZED (
  SELECT w.account, w.machine, w.team FROM (SELECT DISTINCT s.account, s.machine, s.team FROM subject s) w
  LEFT JOIN selfhost_pool_policies p ON p.scope_kind = 'account' AND p.scope_id = w.account AND p.capability = 'relay'
  WHERE CASE WHEN (w.team <> '' OR coalesce(p.mode, 'mixed') <> 'self-hosted-only') AND EXISTS(SELECT 1 FROM node WHERE node.managed
     AND (node.allowed_account_ids IS NULL OR w.account = ANY(node.allowed_account_ids))) THEN true
    WHEN w.machine THEN relay_workspace_eligible_v1(wanted_node, w.account, nullif(w.team, ''))
    ELSE node_pool_eligible(wanted_node, w.account, 'relay') END
 )
 SELECT s.account, s.endpoint FROM subject s JOIN eligible e ON e.account = s.account AND e.machine = s.machine AND e.team = s.team;
END
$$;
-- +goose StatementEnd

UPDATE paperboat.selfhost_pool_policies SET installation_ids='{}' WHERE capability='relay';

-- +goose Down
SELECT 1;
