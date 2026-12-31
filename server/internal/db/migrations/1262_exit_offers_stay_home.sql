-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Every offer that stands stays where the machine lives: its owner's Personal, or the team that owns it.
INSERT INTO paperboat.machine_exit_offers(machine_id, team_id)
SELECT id, owner_team_id FROM paperboat.user_machines WHERE exit_node_offered AND deleted_at IS NULL
ON CONFLICT DO NOTHING;

-- +goose Down
-- Forward only.
