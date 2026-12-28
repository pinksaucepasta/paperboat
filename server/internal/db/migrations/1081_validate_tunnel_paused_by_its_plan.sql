-- +goose Up
-- Validates the check 1080 added NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.tunnels VALIDATE CONSTRAINT tunnels_paused_by_plan_check;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
