-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_update_observations VALIDATE CONSTRAINT user_machine_update_observations_code;

-- +goose Down
SELECT 1;
