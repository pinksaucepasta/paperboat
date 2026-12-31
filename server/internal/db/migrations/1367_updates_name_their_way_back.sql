-- +goose Up
-- How long the node may be taken back to the version before: a region goes back only after each of its nodes was watched, so
-- a region with many nodes needs longer than the week that is enough for one (updates.wayBack).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_update_requests ADD COLUMN way_back_hours integer NOT NULL DEFAULT 168;

-- +goose Down
-- Forward only.
