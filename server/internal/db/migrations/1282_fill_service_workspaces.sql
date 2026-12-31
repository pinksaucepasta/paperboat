-- +goose Up
-- What exists was made in the workspace its machine is in.
UPDATE paperboat.machine_port_names n SET owner_team_id = m.owner_team_id, owner_account_id = CASE WHEN m.owner_team_id IS NULL THEN m.user_id END
 FROM paperboat.user_machines m WHERE m.id = n.machine_id AND n.scope = 'machine';
UPDATE paperboat.machine_front_desks d SET workspace = m.owner_team_id
 FROM paperboat.user_machines m WHERE m.id = d.machine_id AND m.owner_team_id IS NOT NULL;

-- +goose Down
-- Forward only.
