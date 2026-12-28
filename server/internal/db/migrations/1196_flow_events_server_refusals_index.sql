-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- The hourly cap counts one person's server refusals for one machine. A CONCURRENTLY build that was interrupted
-- leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.flow_events_server_refusals;
CREATE INDEX CONCURRENTLY flow_events_server_refusals ON paperboat.flow_events (dst_machine_id, src_account_id, started_at) WHERE path_mode='server';
RESET lock_timeout;

-- +goose Down
DROP INDEX CONCURRENTLY paperboat.flow_events_server_refusals;
