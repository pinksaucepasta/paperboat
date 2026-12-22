-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- The largest index of the raw traffic rows (505 MB for 1.6 million rows on 2026-12-23). Readers take whole hours from
-- resource_bandwidth_hourly and at most two hours of raw rows, which the workspace and time index finds, for one member too.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.resource_bandwidth_member_time;

-- +goose Down
-- Forward only.
