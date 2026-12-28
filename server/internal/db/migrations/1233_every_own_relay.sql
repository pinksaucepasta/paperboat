-- +goose Up
-- Every relay an account may use of its own is in its relay pool, also one added later: the policy only says whether Paperboat's,
-- the own ones or both are used. A pool that listed relays left out new ones, and all of them after "only mine" was turned on and off.
SET LOCAL lock_timeout = '5s';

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
 ((i.id IS NULL OR(i.scope_kind='global' AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32)) AND(m.node_id IS NULL OR(m.retired_at IS NULL AND r.enabled)) AND coalesce(p.mode,'mixed')<>'self-hosted-only' AND(n.allowed_account_ids IS NULL OR wanted_account=ANY(n.allowed_account_ids))) OR
 (i.scope_kind<>'global' AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32 AND i.capability='relay' AND coalesce(p.mode,'mixed')<>'managed-only' AND paperboat.selfhost_node_usable_v1(i.id,'account',wanted_account)))) ELSE false END);
END
$function$;
-- +goose StatementEnd

UPDATE paperboat.selfhost_pool_policies SET installation_ids='{}' WHERE capability='relay';

-- +goose Down
SELECT 1;
