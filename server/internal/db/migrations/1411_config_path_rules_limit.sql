-- +goose Up
-- The server and the machine check how many paths an assignment has (configsync.MaxPathRules).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.control_config_assignments
 DROP CONSTRAINT control_config_assignments_path_rules_check,
 ADD CONSTRAINT control_config_assignments_path_rules_check CHECK (jsonb_typeof(path_rules) = 'array') NOT VALID;

-- +goose Down
SELECT 1;
