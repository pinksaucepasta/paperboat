-- +goose Up
-- 1106 gives each workspace one list of short names and each machine one list of its services' names. A top-level name that a
-- machine, or another service of its machine, already has never opened anything, and neither did one whose machine left the workspace.
DELETE FROM paperboat.machine_port_names p WHERE p.scope = 'top_level' AND (
 EXISTS(SELECT 1 FROM paperboat.machine_port_names o WHERE o.machine_id = p.machine_id AND o.name = p.name AND o.scope = 'machine')
 OR NOT EXISTS(SELECT 1 FROM paperboat.user_machines m WHERE m.id = p.machine_id AND m.owner_team_id IS NOT DISTINCT FROM p.owner_team_id
  AND (p.owner_team_id IS NOT NULL OR m.user_id = p.owner_account_id))
 OR EXISTS(SELECT 1 FROM paperboat.user_machines m WHERE m.alias = p.name AND m.deleted_at IS NULL AND CASE WHEN p.owner_team_id IS NULL
  THEN m.owner_team_id IS NULL AND m.user_id = p.owner_account_id ELSE m.owner_team_id = p.owner_team_id AND m.revoked_at IS NULL END));

-- +goose Down
-- Forward only.
