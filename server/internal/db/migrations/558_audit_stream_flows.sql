-- +goose Up
-- L11 B6: a destination may also stream the workspace's final network flow rows
-- (flow_events.final_sequence), with its own cursor. Constant defaults: metadata-only ADD COLUMN.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.audit_stream_destinations ADD COLUMN include_flows boolean NOT NULL DEFAULT false,
 ADD COLUMN flow_cursor bigint NOT NULL DEFAULT 0;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.audit_stream_destinations DROP COLUMN include_flows, DROP COLUMN flow_cursor;
