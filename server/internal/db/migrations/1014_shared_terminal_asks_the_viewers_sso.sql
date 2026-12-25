-- +goose Up
-- Coordinator decision 2026-12-25: a terminal shared with a team is open to a member only while that team's single sign-on
-- lets them in, also when the request names no workspace. 701's function with that one condition more, so every caller
-- refuses; the owner's own terminal is not asked.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.terminal_session_role(actor text, session text) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE
  WHEN NOT EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id=session AND machine_capability_allowed(s.owner_account,s.user_machine_id,'terminal')) THEN NULL
  WHEN EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id=session AND s.owner_account=actor AND s.deleted_at IS NULL) THEN 'owner'
  ELSE (SELECT CASE WHEN selected.account_id IS NOT NULL THEN CASE WHEN selected.active THEN selected.role END ELSE all_grant.role END
   FROM team_resource_bindings b
   JOIN teams t USING(team_id)
   JOIN team_members m ON m.team_id=b.team_id AND m.account_id=actor AND m.active
   LEFT JOIN team_terminal_session_grants selected ON selected.team_id=b.team_id AND selected.terminal_session_id=b.resource_id AND selected.audience='selected_member' AND selected.account_id=actor
   LEFT JOIN team_terminal_session_grants all_grant ON all_grant.team_id=b.team_id AND all_grant.terminal_session_id=b.resource_id AND all_grant.audience='all_members' AND all_grant.active
   WHERE b.resource_kind='terminal_session' AND b.resource_id=session AND b.active AND t.deleted_at IS NULL
    AND team_paid_entitled(b.team_id)
    AND team_member_sso_ok(b.team_id,actor)
    AND (selected.account_id IS NOT NULL OR all_grant.team_id IS NOT NULL)
   ORDER BY CASE WHEN selected.account_id IS NOT NULL THEN 0 ELSE 1 END LIMIT 1)
 END;
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
