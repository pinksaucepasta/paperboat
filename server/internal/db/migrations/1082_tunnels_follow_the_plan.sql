-- +goose Up
-- What a personal workspace's tunnel limits came from when its tunnels were last made to fit them (server/ee/billing,
-- tunnel_limits.go), and what they are being made to fit now. The second is NULL once that is done.
-- tunnels_paused_at is when that first paused one, until its owner is told.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.billing_workspaces
 ADD COLUMN tunnel_basis text,
 ADD COLUMN tunnel_basis_next text,
 ADD COLUMN tunnels_paused_at timestamptz;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
