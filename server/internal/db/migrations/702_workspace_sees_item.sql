-- +goose Up
SET lock_timeout = '5s';

-- Whether one thing belongs to a workspace of actor (team NULL: Personal). Requests made with an API token or a recipe
-- are pinned to one workspace: an id of another one answers as missing. What actor may do with the thing is the owning
-- service's separate decision. A kind that no workspace decides here is left to its service.
-- +goose StatementBegin
CREATE FUNCTION paperboat.workspace_sees_item(actor text, team text, kind text, id text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE workspace_sees_item.kind
  WHEN 'machine' THEN EXISTS(SELECT 1 FROM user_machines m WHERE m.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN m.user_id = actor AND m.owner_team_id IS NULL
    ELSE m.owner_team_id = team OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id = team AND b.resource_kind = 'machine' AND b.resource_id = m.id AND b.active) END)
   OR team IS NULL AND EXISTS(SELECT 1 FROM phones p WHERE p.id = workspace_sees_item.id AND p.user_id = actor)
  WHEN 'terminal' THEN EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN s.owner_account = actor AND s.owner_team_id IS NULL
    ELSE s.owner_team_id = team OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id = team AND b.resource_kind = 'terminal_session' AND b.resource_id = s.id AND b.active)
     OR EXISTS(SELECT 1 FROM terminal_browser_access_policies p WHERE p.terminal_session_id = s.id AND p.audience = 'team' AND p.team_id = team) END)
  WHEN 'preview' THEN EXISTS(SELECT 1 FROM preview_leases p WHERE p.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN p.account_id = actor AND p.owner_team_id IS NULL
    ELSE p.owner_team_id = team OR p.owner_team_id IS NULL AND preview_bound_to_team(team, p.id, p.account_id) END)
  WHEN 'tunnel' THEN EXISTS(SELECT 1 FROM tunnels t WHERE t.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN t.account_id = actor AND t.owner_team_id IS NULL
    ELSE t.owner_team_id = team OR t.owner_team_id IS NULL AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id = team AND b.resource_kind = 'tunnel' AND b.resource_id = t.id AND b.owner_account = t.account_id AND b.active) END)
  WHEN 'recording' THEN EXISTS(SELECT 1 FROM session_recordings r WHERE r.id = workspace_sees_item.id AND r.team_id = coalesce(team, 'personal:' || actor))
  WHEN 'inbox_request' THEN EXISTS(SELECT 1 FROM team_inbox_requests r WHERE r.request_id = workspace_sees_item.id AND r.team_id = team)
  ELSE true END;
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION paperboat.workspace_sees_item(text, text, text, text);
