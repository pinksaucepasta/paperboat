-- +goose Up
-- A recording belongs to the workspace its session was opened in, not to one team of its machine: a machine holds one
-- policy per workspace, and who may replay is decided by the recording's own. The policies say who may open a session in
-- which team, so a team without a recording key tells its machines of a change too, its first policy included.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_team_recording_policy(wanted_teams text[]) RETURNS void
    LANGUAGE sql AS $$
 SELECT paperboat.publish_machine_topic(coalesce((SELECT array_agg(c.id) FROM (
   SELECT m.id FROM paperboat.user_machines m
    WHERE m.owner_team_id = ANY(wanted_teams) AND m.deleted_at IS NULL AND m.revoked_at IS NULL
   UNION
   SELECT m.id FROM paperboat.team_resource_bindings b JOIN paperboat.user_machines m ON m.id = b.resource_id
    WHERE b.team_id = ANY(wanted_teams) AND b.resource_kind = 'machine' AND b.active AND m.owner_team_id IS NULL AND m.deleted_at IS NULL AND m.revoked_at IS NULL) c), '{}'::text[]), 'recording_policy');
$$;
-- +goose StatementEnd
CREATE TRIGGER workspace_policies_first_publish_recording_policy AFTER INSERT ON paperboat.workspace_policies
    FOR EACH ROW EXECUTE FUNCTION paperboat.publish_workspace_policy_recording_policy();
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.peer_network_recording_admissions(wanted_endpoint text, wanted_account text, at_time timestamptz, admitted text[])
 RETURNS TABLE(id text, cli text, machine text, cli_account text, machine_account text, expiry timestamptz)
 LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
#variable_conflict use_column
BEGIN RETURN QUERY
 SELECT DISTINCT ON (a.recording_id, a.native_cli_session_id, a.machine_id) a.recording_id, a.native_cli_session_id, a.machine_id, a.account_id, m.user_id, a.expires_at
 FROM paperboat.recording_native_admissions a
 JOIN paperboat.cli_client_sessions c ON c.id = a.native_cli_session_id AND c.user_id = a.account_id AND c.state = 'active' AND c.revoked_at IS NULL
 JOIN paperboat.users u ON u.id = a.account_id AND u.status = 'active'
 JOIN paperboat.user_machines m ON m.id = a.machine_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL
 JOIN paperboat.session_recordings r ON r.id = a.recording_id AND r.machine_id = a.machine_id
 LEFT JOIN paperboat.teams t ON t.team_id = r.team_id AND t.deleted_at IS NULL AND NOT t.suspended
 WHERE ((a.native_cli_session_id = wanted_endpoint AND a.account_id = wanted_account) OR (a.machine_id = wanted_endpoint AND m.user_id = wanted_account))
 AND (a.expires_at > at_time OR a.recording_id = ANY(admitted))
 AND (r.team_id = 'personal:' || a.account_id OR NOT isempty(paperboat.workspace_policy_rule_ports(a.account_id, t.team_id, a.machine_id, 'recording_view')))
 ORDER BY a.recording_id, a.native_cli_session_id, a.machine_id, a.expires_at DESC LIMIT 257;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
