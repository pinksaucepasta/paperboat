-- +goose Up
-- What a scoped API token sees: lists and reads made with it leave out everything its scope does not cover.
SET lock_timeout = '5s';

-- 133's function, and a port of machine that a service entry of the scope names (service:, services:, all services): that
-- port only, and only when one is asked for.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.api_token_scope_allows(token text, machine text, capability text, port integer) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM api_tokens t
  WHERE t.id = token AND t.revoked_at IS NULL AND t.expires_at > now()
   AND (t.scope IS NULL OR EXISTS (
    SELECT 1 FROM api_token_scope_rules r
    LEFT JOIN workspace_policies p ON (t.team_id IS NOT NULL AND p.team_id = t.team_id) OR (t.team_id IS NULL AND p.owner_account = t.account_id)
    WHERE r.token_id = t.id AND r.action = capability AND (api_token_scope_allows.port IS NULL OR r.ports @> api_token_scope_allows.port)
     AND (r.target_kind = 'all_machines'
       OR (r.target_kind = 'machine' AND r.target_id = machine)
       OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine))))))
  OR (capability = 'private_access' AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND n.scope = 'machine' AND n.kind = 'port'
   AND n.port = api_token_scope_allows.port AND api_token_scope_allows_service(token, n.id, n.port)));
$$;
-- +goose StatementEnd

-- Whether token's scope covers any of actions (NULL: anything) on machine, or a service of it.
-- +goose StatementBegin
CREATE FUNCTION paperboat.api_token_scope_sees(token text, machine text, actions text[]) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM api_tokens t
  WHERE t.id = token AND t.revoked_at IS NULL AND t.expires_at > now()
   AND (t.scope IS NULL OR EXISTS (
    SELECT 1 FROM api_token_scope_rules r
    LEFT JOIN workspace_policies p ON (t.team_id IS NOT NULL AND p.team_id = t.team_id) OR (t.team_id IS NULL AND p.owner_account = t.account_id)
    WHERE r.token_id = t.id AND (actions IS NULL OR r.action = ANY(actions))
     AND (r.target_kind = 'all_machines'
       OR (r.target_kind IN ('machine', 'machine_services') AND r.target_id = machine)
       OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine))
       OR (r.target_kind IN ('service', 'all_services') AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND n.scope = 'machine'
        AND (r.target_kind = 'all_services' OR n.id = r.target_id)))))));
$$;
-- +goose StatementEnd

-- Whether token sees one thing by its id. A terminal is seen with the terminal action on its machine; a preview or tunnel
-- when the scope names it or covers managing, inspecting or replaying previews or tunnels on its machine; env when the
-- scope has an env entry. A phone is never seen: a scope cannot name one.
-- +goose StatementBegin
CREATE FUNCTION paperboat.api_token_scope_sees_item(token text, kind text, id text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE api_token_scope_sees_item.kind
  WHEN 'machine' THEN api_token_scope_sees(token, api_token_scope_sees_item.id, NULL)
  WHEN 'terminal' THEN EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id = api_token_scope_sees_item.id
   AND api_token_scope_sees(token, s.user_machine_id, ARRAY['terminal']))
  WHEN 'service' THEN EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = api_token_scope_sees_item.id
   AND (api_token_scope_allows_service(token, n.id, NULL) OR n.kind = 'port' AND n.machine_id IS NOT NULL AND api_token_scope_allows(token, n.machine_id, 'private_access', n.port)))
  WHEN 'preview' THEN EXISTS(SELECT 1 FROM preview_leases p WHERE p.id = api_token_scope_sees_item.id
   AND (api_token_scope_sees(token, p.owner_machine_id, ARRAY['preview_manage', 'inspect', 'replay']) OR EXISTS(SELECT 1 FROM api_token_scope_rules r JOIN api_tokens t ON t.id = r.token_id
    WHERE r.token_id = token AND t.revoked_at IS NULL AND t.expires_at > now() AND r.target_kind = 'preview' AND r.target_id = p.id)))
  WHEN 'tunnel' THEN EXISTS(SELECT 1 FROM tunnels u WHERE u.id = api_token_scope_sees_item.id
   AND (api_token_scope_sees(token, u.created_by_host_id, ARRAY['tunnel_manage', 'inspect', 'replay']) OR EXISTS(SELECT 1 FROM api_token_scope_rules r JOIN api_tokens t ON t.id = r.token_id
    WHERE r.token_id = token AND t.revoked_at IS NULL AND t.expires_at > now() AND r.target_kind = 'tunnel' AND r.target_id = u.id)))
  WHEN 'env' THEN EXISTS(SELECT 1 FROM api_token_scope_rules r JOIN api_tokens t ON t.id = r.token_id
   WHERE r.token_id = token AND t.revoked_at IS NULL AND t.expires_at > now() AND r.target_kind = 'env')
  ELSE false END;
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
