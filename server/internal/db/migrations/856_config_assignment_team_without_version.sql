-- +goose Up
-- An assignment names the team whose repository it uses (adopted_team_id) without the version of a team default.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.control_config_assignments DROP CONSTRAINT control_config_assignment_adoption_complete;

-- +goose Down
-- Forward only.
