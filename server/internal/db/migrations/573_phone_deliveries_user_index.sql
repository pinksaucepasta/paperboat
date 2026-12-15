-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- phone_deliveries.user_id cascades from users: deleting an account scans the table for its rows without this index.
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.phone_deliveries_user;
CREATE INDEX CONCURRENTLY IF NOT EXISTS phone_deliveries_user ON paperboat.phone_deliveries (user_id);

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.phone_deliveries_user;
