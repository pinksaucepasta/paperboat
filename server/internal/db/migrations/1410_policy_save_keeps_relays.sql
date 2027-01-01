-- +goose Up
-- A saved policy ends every private access session of its team, whatever it changed: the policy's version is part of their fence
-- (1342 machine_service_team_fence). That end moved relay_revocation_generation as a revocation does (520), so each save cut
-- every relayed connection, terminals too, of whoever had a page of a team machine open and of that machine. A session
-- whose person still has the same right is now ended as 'policy_renewed', which only reconfigures; the next connection opens a new one.
-- Anything else stays 'machine_permission_revoked' and fences as before.
SET LOCAL lock_timeout = '5s';

-- machine_service_session_stands (602) without the policy's version, asked as the login that opened the session (1384). A subnet's
-- session does not name its address, so nobody can tell whether the right to that one is still there: it never counts as renewed.
-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_service_session_renewed(session text) RETURNS boolean
 LANGUAGE plpgsql STABLE SET search_path TO 'paperboat', 'pg_catalog' SET plan_cache_mode TO 'force_generic_plan' AS $$
DECLARE asked text := coalesce(current_setting('paperboat.credential', true), ''); renewed boolean;
BEGIN
 PERFORM set_config('paperboat.credential', coalesce((SELECT login_credential(a.cli_client_session_id) FROM user_machine_access_sessions a WHERE a.id=session), ''), true);
 renewed := EXISTS(SELECT 1 FROM user_machine_access_sessions a
  JOIN cli_client_sessions c ON c.id=a.cli_client_session_id AND c.user_id=a.user_id AND c.state='active' AND c.revoked_at IS NULL
  CROSS JOIN LATERAL (
   SELECT * FROM machine_service_authorities(a.user_id,a.user_machine_id,a.machine_service_port) WHERE a.machine_service_source_kind='automatic'
   UNION ALL
   SELECT * FROM machine_lan_service_authorities(a.user_id,a.user_machine_id,a.machine_service_source_id,a.machine_service_port) WHERE a.machine_service_source_kind='lan_service'
    AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id=a.machine_service_source_id AND n.kind<>'subnet')
   UNION ALL
   SELECT * FROM machine_exit_authorities(a.user_id,a.user_machine_id) WHERE a.machine_service_source_kind='exit'
  ) authority
  WHERE a.id=session AND a.state='active' AND a.revoked_at IS NULL
   AND authority.source_kind=a.machine_service_source_kind AND authority.source_id=a.machine_service_source_id
   AND authority.source_generation=a.machine_service_source_generation AND authority.team_id=a.team_id
   -- [team, membership, binding, policy version]; without a team it is the word personal
   AND CASE WHEN a.team_id IS NOT NULL THEN a.machine_service_team_fence::jsonb - 3
    = machine_service_team_fence(a.user_id,a.user_machine_id,a.machine_service_source_kind,a.machine_service_source_id,a.team_id)::jsonb - 3 END);
 PERFORM set_config('paperboat.credential', asked, true);
 RETURN renewed;
END $$;
-- +goose StatementEnd

-- 1378's function as 1384 left it, and 520's: each unchanged but for the new reason.
-- +goose StatementBegin
DO $do$
DECLARE before text; after text;
BEGIN
 before := pg_get_functiondef('paperboat.revoke_invalid_team_machine_access()'::regprocedure);
 after := replace(before, $$revocation_reason='machine_permission_revoked'$$,
  $$revocation_reason=CASE WHEN TG_TABLE_NAME='workspace_policies' AND a.machine_service_source_kind IS NOT NULL AND machine_service_session_renewed(a.id) THEN 'policy_renewed' ELSE 'machine_permission_revoked' END$$);
 IF after = before THEN RAISE EXCEPTION 'revoke_invalid_team_machine_access does not give its reason'; END IF;
 EXECUTE after;
 before := pg_get_functiondef('paperboat.advance_peer_network_for_access_sessions()'::regprocedure);
 after := replace(before, $$('transfer_finished', 'operation_ended')$$, $$('transfer_finished', 'operation_ended', 'policy_renewed')$$);
 IF after = before THEN RAISE EXCEPTION 'advance_peer_network_for_access_sessions does not name the reasons that fence nobody'; END IF;
 EXECUTE after;
END $do$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
