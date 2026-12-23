-- +goose Up
-- Where visitors of a TCP or UDP tunnel come in: a region, named in the tunnel's address (<label>.<region>.<base>). Every edge of
-- that region listens on the tunnel's port and the region's wildcard name lists them all (selfhost.NodeNames), so one can fail
-- or restart. A tunnel keeps its region, wherever its machine connects: the edges pass visitors on.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.tunnels ADD COLUMN entry_region text;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
