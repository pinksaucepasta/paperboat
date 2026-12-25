-- +goose Up
-- A waiting update says what it waits for (deferred with a code); a failed or undone one still must say why.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_update_observations DROP CONSTRAINT user_machine_update_observations_check;
ALTER TABLE paperboat.user_machine_update_observations ADD CONSTRAINT user_machine_update_observations_code CHECK (CASE WHEN state IN ('failed','rolled_back') THEN error_code IS NOT NULL ELSE error_code IS NULL OR state='deferred' END) NOT VALID;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_update_observations DROP CONSTRAINT user_machine_update_observations_code;
ALTER TABLE paperboat.user_machine_update_observations ADD CONSTRAINT user_machine_update_observations_check CHECK (((state IN ('failed','rolled_back')) AND (error_code IS NOT NULL)) OR ((state NOT IN ('failed','rolled_back')) AND (error_code IS NULL))) NOT VALID;
