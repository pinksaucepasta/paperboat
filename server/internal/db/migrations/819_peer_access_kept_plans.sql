-- +goose Up
-- The three access reads of every peer network configuration keep their plan, as the inspector's does (304). As statements
-- PostgreSQL planned each about five times on every connection before it kept one, 56 ms a time for the first, and after a
-- server restart every connection is new while every machine asks.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.peer_network_access_sessions(wanted_account text, wanted_endpoint text, at_time timestamptz, admitted text[])
 RETURNS TABLE(id text, cli text, machine text, cli_account text, machine_account text, expiry timestamptz, granted json, terminal_session text, session_role text)
 LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
#variable_conflict use_column
BEGIN RETURN QUERY
 SELECT a.id,a.cli_client_session_id,a.user_machine_id,a.user_id,m.user_id,a.expires_at,array_to_json(a.capabilities),coalesce(a.terminal_session_id,''),coalesce(a.terminal_role,'')
  FROM paperboat.user_machine_access_sessions a
  JOIN paperboat.cli_client_sessions c ON c.id=a.cli_client_session_id AND c.user_id=a.user_id AND c.state='active' AND c.revoked_at IS NULL
  JOIN paperboat.user_machines m ON m.id=a.user_machine_id AND m.environment_id=a.environment_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL
  JOIN paperboat.control_environments e ON e.id=a.environment_id AND e.owner_user_id=m.user_id AND e.desired_state='active' AND e.revoked_at IS NULL
  JOIN paperboat.users actor ON actor.id=a.user_id AND actor.status='active'
  JOIN paperboat.users owner ON owner.id=m.user_id AND owner.status='active'
  WHERE a.state='active' AND a.revoked_at IS NULL
 AND (a.expires_at>at_time OR a.id=ANY(admitted))
  AND ((a.cli_client_session_id=wanted_endpoint AND a.user_id=wanted_account) OR (a.user_machine_id=wanted_endpoint AND m.user_id=wanted_account))
  AND ((a.machine_service_port IS NOT NULL AND paperboat.machine_service_session_allowed(a.id))
   OR (a.terminal_role IN ('viewer','interactive') AND a.team_id IS NOT NULL AND m.state='online' AND m.online AND m.configured_capabilities @> ARRAY['terminal_host'] AND m.observed_capabilities @> ARRAY['terminal_host']
   AND paperboat.terminal_session_role(a.user_id,a.terminal_session_id)=a.terminal_role
   AND EXISTS(SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members tm ON tm.team_id=t.team_id AND tm.account_id=a.user_id JOIN paperboat.team_resource_bindings b ON b.team_id=t.team_id AND b.resource_kind='terminal_session' AND b.resource_id=a.terminal_session_id AND b.active LEFT JOIN paperboat.team_terminal_session_grants sg ON sg.team_id=t.team_id AND sg.terminal_session_id=a.terminal_session_id AND sg.audience='selected_member' AND sg.account_id=a.user_id LEFT JOIN paperboat.team_terminal_session_grants ag ON ag.team_id=t.team_id AND ag.terminal_session_id=a.terminal_session_id AND ag.audience='all_members' WHERE t.team_id=a.team_id AND t.deleted_at IS NULL AND paperboat.team_paid_entitled(t.team_id) AND tm.active AND tm.membership_generation=a.terminal_membership_generation AND b.generation=a.terminal_binding_generation AND CASE WHEN sg.account_id IS NOT NULL THEN sg.generation ELSE ag.generation END=a.terminal_grant_generation))
   OR (a.machine_service_port IS NULL AND coalesce(a.terminal_role,'owner')='owner' AND a.team_id IS NULL AND a.user_id=m.user_id AND m.owner_team_id IS NULL)
   OR (coalesce(a.terminal_role,'owner')='owner' AND a.team_id IS NOT NULL AND NOT ('private_access'=ANY(a.capabilities)) AND NOT EXISTS(
    SELECT 1 FROM unnest(a.capabilities) capability
    WHERE NOT paperboat.team_machine_capability_allowed(a.user_id,a.team_id,a.user_machine_id,capability))))
  -- Within the bound every client's newest session comes first, so one client's many cannot push out another's.
  ORDER BY (a.id=ANY(admitted)) DESC, (a.expires_at>at_time) DESC, row_number() OVER (PARTITION BY a.cli_client_session_id ORDER BY a.expires_at DESC, a.id), a.expires_at DESC, a.id LIMIT 257;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.peer_network_config_compares(wanted_account text, wanted_endpoint text, at_time timestamptz, admitted text[])
 RETURNS TABLE(id text, cli text, machine text, cli_account text, machine_account text, expiry timestamptz)
 LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
#variable_conflict use_column
BEGIN RETURN QUERY
 SELECT DISTINCT ON (a.assignment_id,a.native_cli_session_id,a.machine_id) a.assignment_id,a.native_cli_session_id,a.machine_id,a.account_id,a.account_id,a.expires_at
 FROM paperboat.config_compare_admissions a
 JOIN paperboat.cli_client_sessions c ON c.id=a.native_cli_session_id AND c.user_id=a.account_id AND c.state='active' AND c.revoked_at IS NULL
 JOIN paperboat.users u ON u.id=a.account_id AND u.status='active'
 JOIN paperboat.user_machines m ON m.id=a.machine_id AND m.user_id=a.account_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.installation_generation=a.installation_generation
 JOIN paperboat.control_config_assignments assignment ON assignment.id=a.assignment_id AND assignment.version=a.assignment_version AND assignment.machine_id=a.machine_id AND assignment.consent_state='accepted'
 JOIN paperboat.control_config_sync_statuses status ON status.environment_id=a.environment_id AND status.assignment_id=a.assignment_id AND status.machine_id=a.machine_id AND status.installation_generation=a.installation_generation AND status.remote_revision=a.expected_remote_revision
 WHERE ((a.native_cli_session_id=wanted_endpoint AND a.account_id=wanted_account) OR (a.machine_id=wanted_endpoint AND a.account_id=wanted_account))
 AND (a.expires_at>at_time OR a.assignment_id=ANY(admitted))
 AND ((a.workspace_id='personal' AND assignment.adopted_team_id IS NULL) OR (assignment.adopted_team_id=a.workspace_id AND EXISTS(SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members member USING(team_id) WHERE t.team_id=a.workspace_id AND t.deleted_at IS NULL AND NOT t.suspended AND member.account_id=a.account_id AND member.active)))
 AND EXISTS(SELECT 1 FROM jsonb_array_elements(status.conflicts) conflict WHERE conflict->>'path'=a.config_path AND conflict->>'revision'=a.conflict_revision) ORDER BY a.assignment_id,a.native_cli_session_id,a.machine_id,a.expires_at DESC LIMIT 257;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.peer_network_recording_admissions(wanted_endpoint text, wanted_account text, at_time timestamptz, admitted text[])
 RETURNS TABLE(id text, cli text, machine text, cli_account text, machine_account text, expiry timestamptz)
 LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
#variable_conflict use_column
BEGIN RETURN QUERY
 SELECT DISTINCT ON (a.recording_id, a.native_cli_session_id, a.machine_id) a.recording_id, a.native_cli_session_id, a.machine_id, a.account_id, m.user_id, a.expires_at
 FROM paperboat.recording_native_admissions a
 JOIN paperboat.cli_client_sessions c ON c.id = a.native_cli_session_id AND c.user_id = a.account_id AND c.state = 'active' AND c.revoked_at IS NULL
 JOIN paperboat.users u ON u.id = a.account_id AND u.status = 'active'
 JOIN paperboat.user_machines m ON m.id = a.machine_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL
 LEFT JOIN paperboat.teams t ON t.team_id = paperboat.recording_team(m.id) AND t.deleted_at IS NULL AND NOT t.suspended
 WHERE ((a.native_cli_session_id = wanted_endpoint AND a.account_id = wanted_account) OR (a.machine_id = wanted_endpoint AND m.user_id = wanted_account))
 AND (a.expires_at > at_time OR a.recording_id = ANY(admitted))
 AND ((paperboat.recording_team(m.id) IS NULL AND m.user_id = a.account_id) OR NOT isempty(paperboat.workspace_policy_rule_ports(a.account_id, t.team_id, a.machine_id, 'recording_view')))
 ORDER BY a.recording_id, a.native_cli_session_id, a.machine_id, a.expires_at DESC LIMIT 257;
END $$;
-- +goose StatementEnd

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP FUNCTION paperboat.peer_network_access_sessions(text, text, timestamptz, text[]);
DROP FUNCTION paperboat.peer_network_config_compares(text, text, timestamptz, text[]);
DROP FUNCTION paperboat.peer_network_recording_admissions(text, text, timestamptz, text[]);
