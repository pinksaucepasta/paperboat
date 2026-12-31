-- +goose Up
-- The access policy decides who watches (terminal_watch) and who types (terminal_control) in terminals other people opened,
-- and whom terminals may be shared with (terminal_sharing).
SET LOCAL lock_timeout = '5s';

-- The policy file's terminal_sharing, beside allow_private_access: SQL decides every join.
ALTER TABLE paperboat.workspace_policies ADD COLUMN terminal_sharing text NOT NULL DEFAULT 'anyone';

-- Whether a deny of the team's policy takes capability on machine from actor. A rule for everybody ('all') also holds for
-- somebody outside the team.
-- +goose StatementBegin
CREATE FUNCTION paperboat.workspace_policy_denies(actor text, team text, machine text, capability text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN EXISTS(SELECT 1 FROM workspace_policies w
  JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = capability AND r.deny
  WHERE w.team_id = team
   AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id = team AND b.resource_kind = 'machine' AND b.resource_id = machine AND b.active)
   AND (r.target_kind = 'all_machines'
     OR (r.target_kind = 'machine' AND r.target_id = machine)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = w.id AND tg.tag = r.target_id AND tg.machine_id = machine)))
   AND (r.subject_kind = 'all' OR EXISTS(SELECT 1 FROM teams t JOIN team_members m ON m.team_id = t.team_id AND m.account_id = actor AND m.active
    WHERE t.team_id = team AND (
     (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = CASE WHEN t.owner_account = actor THEN 'owner' ELSE m.role END OR (r.subject_id = 'admin' AND t.owner_account = actor)))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = w.id AND g.group_name = r.subject_id AND g.account_id = actor))))));
END
$$;
-- +goose StatementEnd

-- The teams whose policies hold for a terminal: that of its workspace, that of its machine and every team it is shared with.
-- +goose StatementBegin
CREATE FUNCTION paperboat.terminal_policy_teams(session text) RETURNS text[]
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT coalesce(array_agg(DISTINCT team), '{}') FROM (
  SELECT unnest(ARRAY[s.owner_team_id, m.owner_team_id]) AS team FROM user_machine_terminal_sessions s JOIN user_machines m ON m.id = s.user_machine_id WHERE s.id = session
  UNION ALL SELECT b.team_id FROM team_resource_bindings b WHERE b.resource_kind = 'terminal_session' AND b.resource_id = session AND b.active
  UNION ALL SELECT p.team_id FROM terminal_browser_access_policies p WHERE p.terminal_session_id = session AND p.audience = 'team') t WHERE team IS NOT NULL;
$$;
-- +goose StatementEnd

-- Whom a terminal may be shared with: the strictest terminal_sharing of these teams and, for a terminal of nobody's team,
-- of its opener's personal policy.
-- +goose StatementBegin
CREATE FUNCTION paperboat.terminal_sharing_mode(session text, teams text[]) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN bool_or(mode = 'off') THEN 'off' WHEN bool_or(mode = 'emails') THEN 'emails' ELSE 'anyone' END FROM (
  SELECT w.terminal_sharing AS mode FROM workspace_policies w WHERE w.team_id = ANY(teams)
  UNION ALL SELECT w.terminal_sharing FROM user_machine_terminal_sessions s JOIN workspace_policies w ON w.owner_account = s.owner_account WHERE s.id = session AND s.owner_team_id IS NULL) modes;
$$;
-- +goose StatementEnd

-- What the policy says of actor ('' for a guest with a code) in a terminal somebody else opened: 'none' (closed to them),
-- 'viewer' (they only watch), 'interactive' (they type), or NULL: the opener decides. Denies count from the machine's home
-- policy and those of terminal_policy_teams; typing comes only from open_to, the team all of which the terminal is shared
-- with (NULL: none). Callers ask it for people the opener let in.
-- +goose StatementBegin
CREATE FUNCTION paperboat.terminal_policy_role(actor text, session text, open_to text) RETURNS text
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
DECLARE
 host text := (SELECT s.user_machine_id FROM user_machine_terminal_sessions s WHERE s.id = session);
 deciding text[] := terminal_policy_teams(session);
 sharing text := terminal_sharing_mode(session, deciding);
BEGIN
 IF sharing = 'off' OR (sharing = 'emails' AND actor = '') THEN RETURN 'none'; END IF;
 -- Most teams have no such rule, and lists ask for every shared terminal: two lookups instead of every deny below.
 IF NOT EXISTS(SELECT 1 FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action IN ('terminal_watch', 'terminal_control') WHERE w.team_id = ANY(deciding))
  AND NOT EXISTS(SELECT 1 FROM user_machines m JOIN workspace_policies w ON w.owner_account = m.user_id
   JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action IN ('terminal_watch', 'terminal_control') WHERE m.id = host AND m.owner_team_id IS NULL) THEN RETURN NULL; END IF;
 IF machine_policy_denies(actor, host, 'terminal_watch')
  OR EXISTS(SELECT 1 FROM unnest(deciding) d WHERE workspace_policy_denies(actor, d, host, 'terminal_watch')) THEN RETURN 'none'; END IF;
 IF machine_policy_denies(actor, host, 'terminal_control')
  OR EXISTS(SELECT 1 FROM unnest(deciding) d WHERE workspace_policy_denies(actor, d, host, 'terminal_control')) THEN RETURN 'viewer'; END IF;
 IF open_to IS NOT NULL AND team_machine_bound_for(actor, open_to, host)
  AND NOT isempty(workspace_policy_rule_ports(actor, open_to, host, 'terminal_control')) THEN RETURN 'interactive'; END IF;
 RETURN NULL;
END
$$;
-- +goose StatementEnd

-- 1014's function; the role the opener gave is then what the policy makes of it.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.terminal_session_role(actor text, session text) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE
  WHEN NOT EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id=session AND machine_capability_allowed(s.owner_account,s.user_machine_id,'terminal')) THEN NULL
  WHEN EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id=session AND s.owner_account=actor AND s.deleted_at IS NULL) THEN 'owner'
  ELSE (SELECT CASE WHEN shared.role IS NOT NULL THEN nullif(coalesce(terminal_policy_role(actor,session,shared.open_to),shared.role),'none') END
   FROM (SELECT all_grant.team_id AS open_to,CASE WHEN selected.account_id IS NOT NULL THEN CASE WHEN selected.active THEN selected.role END ELSE all_grant.role END AS role
    FROM team_resource_bindings b
    JOIN teams t USING(team_id)
    JOIN team_members m ON m.team_id=b.team_id AND m.account_id=actor AND m.active
    LEFT JOIN team_terminal_session_grants selected ON selected.team_id=b.team_id AND selected.terminal_session_id=b.resource_id AND selected.audience='selected_member' AND selected.account_id=actor
    LEFT JOIN team_terminal_session_grants all_grant ON all_grant.team_id=b.team_id AND all_grant.terminal_session_id=b.resource_id AND all_grant.audience='all_members' AND all_grant.active
    WHERE b.resource_kind='terminal_session' AND b.resource_id=session AND b.active AND t.deleted_at IS NULL
     AND team_paid_entitled(b.team_id)
     AND team_member_sso_ok(b.team_id,actor)
     AND (selected.account_id IS NOT NULL OR all_grant.team_id IS NOT NULL)
    ORDER BY CASE WHEN selected.account_id IS NOT NULL THEN 0 ELSE 1 END LIMIT 1) shared)
 END;
$$;
-- +goose StatementEnd

-- 1193's function; a saved policy also reaches the people in a terminal shared with that team on a machine that is not in
-- it, and in one its personal policy's owner opened elsewhere.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.revoke_invalid_team_machine_access() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE affected_machine text; affected_team text; affected_owner text; machine_ended boolean := false;
BEGIN
 IF TG_TABLE_NAME='user_machines' THEN
  affected_machine := NEW.id;
  machine_ended := NEW.state IN ('revoked','disconnected','deleted') OR NEW.revoked_at IS NOT NULL OR NEW.deleted_at IS NOT NULL;
 ELSE
  IF TG_OP='DELETE' THEN affected_team := OLD.team_id; ELSE affected_team := NEW.team_id; END IF;
  -- A personal policy decides its owner's sessions on their personal machines (a deny beats the owner too).
  IF TG_TABLE_NAME='workspace_policies' AND TG_OP<>'DELETE' AND NEW.team_id IS NULL THEN affected_owner := NEW.owner_account; END IF;
 END IF;
 UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='machine_permission_revoked',
  helper_revoked_at=CASE WHEN a.credential_kind='control_plane_signed' THEN now() ELSE a.helper_revoked_at END
 WHERE a.state='active' AND ((affected_machine IS NOT NULL AND a.user_machine_id=affected_machine) OR (affected_team IS NOT NULL AND a.team_id=affected_team)
  OR (affected_owner IS NOT NULL AND ((a.team_id IS NULL AND a.user_id=affected_owner)
   OR EXISTS(SELECT 1 FROM user_machines om WHERE om.id=a.user_machine_id AND om.user_id=affected_owner AND om.owner_team_id IS NULL))))
  AND NOT (machine_ended AND a.expires_at <= now() AND a.credential_kind = 'control_plane_signed') AND (EXISTS(
  SELECT 1 FROM unnest(a.capabilities) capability
  WHERE CASE WHEN a.machine_service_source_kind IS NOT NULL THEN NOT machine_service_session_allowed(a.id) WHEN a.team_id IS NOT NULL THEN NOT team_machine_capability_allowed(a.user_id,a.team_id,a.user_machine_id,capability)
   ELSE NOT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=a.user_machine_id AND m.user_id=a.user_id AND m.owner_team_id IS NULL AND m.revoked_at IS NULL AND m.deleted_at IS NULL)
    OR machine_policy_denies(a.user_id,a.user_machine_id,capability) END)
 OR EXISTS(SELECT 1 FROM user_machines m WHERE m.id=a.user_machine_id AND
  (m.state IN ('revoked','disconnected','deleted')
   OR ('terminal'=ANY(a.capabilities) AND NOT m.configured_capabilities @> ARRAY['terminal_host'])
   OR ('managed_ssh'=ANY(a.capabilities) AND NOT m.configured_capabilities @> ARRAY['ssh_host'])
   OR ('files'=ANY(a.capabilities) AND NOT m.configured_capabilities @> ARRAY['file_receive']))));
 -- Whoever watches a terminal its owner shared: their access ends with the owner's, whichever team it is shared in.
 UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='terminal_session_permission_revoked',
  helper_revoked_at=CASE WHEN a.credential_kind='control_plane_signed' THEN now() ELSE a.helper_revoked_at END
 WHERE a.state='active' AND a.terminal_role IN ('viewer','interactive') AND ((affected_machine IS NOT NULL AND a.user_machine_id=affected_machine)
  OR (affected_team IS NOT NULL AND a.team_id=affected_team)
  OR (affected_team IS NOT NULL AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=affected_team AND b.resource_kind='machine' AND b.resource_id=a.user_machine_id))
  OR (affected_owner IS NOT NULL AND EXISTS(SELECT 1 FROM user_machines om WHERE om.id=a.user_machine_id AND om.user_id=affected_owner AND om.owner_team_id IS NULL))
  OR (affected_owner IS NOT NULL AND EXISTS(SELECT 1 FROM user_machine_terminal_sessions ts WHERE ts.id=a.terminal_session_id AND ts.owner_account=affected_owner)))
  AND terminal_session_role(a.user_id,a.terminal_session_id) IS DISTINCT FROM a.terminal_role;
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
