-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.flow_events VALIDATE CONSTRAINT flow_events_consumer_check;
ALTER TABLE paperboat.flow_events VALIDATE CONSTRAINT flow_events_reason_check;

-- +goose Down
-- Forward only.
