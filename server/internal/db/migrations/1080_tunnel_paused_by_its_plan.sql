-- +goose Up
-- A tunnel paused because its workspace's plan ended starts again by itself when the plan is back; one a person paused does
-- not. The mark is only on a paused tunnel.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.tunnels
 ADD COLUMN paused_by_plan boolean NOT NULL DEFAULT false,
 ADD CONSTRAINT tunnels_paused_by_plan_check CHECK (NOT paused_by_plan OR desired_state = 'paused') NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
