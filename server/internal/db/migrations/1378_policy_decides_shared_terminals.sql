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

-- Whom the terminal may be shared with: the strictest terminal_sharing of its workspace, its machine's team and the team it
-- is shared with.
-- +goose StatementBegin
CREATE FUNCTION paperboat.terminal_sharing_mode(session text, shared_team text) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN bool_or(w.terminal_sharing = 'off') THEN 'off' WHEN bool_or(w.terminal_sharing = 'emails') THEN 'emails' ELSE 'anyone' END
  FROM user_machine_terminal_sessions s JOIN user_machines m ON m.id = s.user_machine_id
  JOIN workspace_policies w ON w.team_id = ANY(ARRAY[shared_team, s.owner_team_id, m.owner_team_id]) OR (s.owner_team_id IS NULL AND w.owner_account = s.owner_account)
  WHERE s.id = session;
$$;
-- +goose StatementEnd

-- What the policy says of actor ('' for a guest with a code) in a terminal somebody else opened: 'none' (closed to them),
-- 'viewer' (they only watch), 'interactive' (they type), or NULL: the opener decides. Denies count from the machine's home
-- policy and the policies of the teams the terminal or its machine belongs to or is shared with (shared_team); only the
-- latter gives typing, and only in a terminal open to that whole team. Callers ask it for people the opener let in.
-- +goose StatementBegin
CREATE FUNCTION paperboat.terminal_policy_role(actor text, session text, shared_team text, whole_team boolean) RETURNS text
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
DECLARE host text; deciding text[]; sharing text := terminal_sharing_mode(session, shared_team);
BEGIN
 IF sharing = 'off' OR (sharing = 'emails' AND actor = '') THEN RETURN 'none'; END IF;
 SELECT m.id, array_remove(ARRAY[shared_team, s.owner_team_id, m.owner_team_id], NULL) INTO host, deciding
  FROM user_machine_terminal_sessions s JOIN user_machines m ON m.id = s.user_machine_id WHERE s.id = session;
 IF machine_policy_denies(actor, host, 'terminal_watch')
  OR EXISTS(SELECT 1 FROM unnest(deciding) d WHERE workspace_policy_denies(actor, d, host, 'terminal_watch')) THEN RETURN 'none'; END IF;
 IF machine_policy_denies(actor, host, 'terminal_control')
  OR EXISTS(SELECT 1 FROM unnest(deciding) d WHERE workspace_policy_denies(actor, d, host, 'terminal_control')) THEN RETURN 'viewer'; END IF;
 IF whole_team AND team_machine_bound_for(actor, shared_team, host)
  AND NOT isempty(workspace_policy_rule_ports(actor, shared_team, host, 'terminal_control')) THEN RETURN 'interactive'; END IF;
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
  ELSE (SELECT CASE WHEN shared.role IS NOT NULL THEN nullif(coalesce(terminal_policy_role(actor,session,shared.team_id,shared.whole_team),shared.role),'none') END
   FROM (SELECT b.team_id,all_grant.team_id IS NOT NULL AS whole_team,CASE WHEN selected.account_id IS NOT NULL THEN CASE WHEN selected.active THEN selected.role END ELSE all_grant.role END AS role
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

-- +goose Down
-- Forward only (zero users).
SELECT 1;
