-- +goose Up
-- The names that exist, into the list 1106 made; its triggers keep it from here on.
INSERT INTO paperboat.workspace_names(workspace, name, machine_id)
 SELECT CASE WHEN owner_team_id IS NULL THEN user_id ELSE 'team:' || owner_team_id END, lower(alias), id FROM paperboat.user_machines
 WHERE deleted_at IS NULL AND (owner_team_id IS NULL OR revoked_at IS NULL) ON CONFLICT DO NOTHING;
INSERT INTO paperboat.workspace_names(workspace, name, service_id)
 SELECT coalesce('team:' || owner_team_id, owner_account_id), name, id FROM paperboat.machine_port_names WHERE scope = 'top_level' ON CONFLICT DO NOTHING;

-- +goose Down
-- Forward only.
