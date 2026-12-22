-- +goose Up
-- A service in a recipe's reach opens its port, as one in an API token's scope does (614), and publishing or unpublishing
-- a service reaches the sessions of the tokens whose scope names it at once.
SET LOCAL lock_timeout = '5s';

-- 311's function, plus: a service entry opens exactly the port it names on its machine, and nothing else there.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.recipe_reach_allows(recipe text, machine text, capability text, port integer) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM recipes t
  JOIN recipe_reach_rules r ON r.recipe_id = t.id
  LEFT JOIN workspace_policies p ON (t.team_id IS NOT NULL AND p.team_id = t.team_id) OR (t.team_id IS NULL AND p.owner_account = t.account_id)
  WHERE t.id = recipe AND t.revoked_at IS NULL AND r.action = capability AND (recipe_reach_allows.port IS NULL OR r.ports @> recipe_reach_allows.port)
   AND (r.target_kind = 'all_machines'
     OR (r.target_kind = 'machine' AND r.target_id = machine)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine))))
 OR (capability = 'private_access' AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND n.scope = 'machine' AND n.kind = 'port'
   AND n.port = recipe_reach_allows.port AND recipe_reach_allows_service(recipe, n.id, n.port)));
$$;
-- +goose StatementEnd

-- The peer configuration of a scoped token's session names its owner's machines whose services the scope covers
-- (peersessions scopedTokenPeers), and those machines' configurations name the session: both are the owner's documents.
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_scoped_service_change() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
 service paperboat.machine_port_names := CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
BEGIN
 PERFORM paperboat.publish_account_topic(ARRAY[m.user_id], 'peer_network') FROM paperboat.user_machines m
 WHERE m.id = service.machine_id AND service.scope = 'machine' AND EXISTS(
  SELECT 1 FROM paperboat.api_tokens t JOIN paperboat.api_token_scope_rules r ON r.token_id = t.id
  WHERE t.account_id = m.user_id AND t.revoked_at IS NULL AND t.expires_at > now()
   AND (r.target_kind = 'all_services' OR r.target_kind = 'service' AND r.target_id = service.id));
 RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER machine_port_names_scoped_tokens AFTER INSERT OR DELETE ON paperboat.machine_port_names
    FOR EACH ROW EXECUTE FUNCTION paperboat.publish_scoped_service_change();

-- +goose Down
-- Forward only.
