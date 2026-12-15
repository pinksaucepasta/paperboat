-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- app_deliveries.user_id cascades from users: deleting an account scans the table for its rows without this index.
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.app_deliveries_user;
CREATE INDEX CONCURRENTLY IF NOT EXISTS app_deliveries_user ON paperboat.app_deliveries (user_id);

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.app_deliveries_user;
