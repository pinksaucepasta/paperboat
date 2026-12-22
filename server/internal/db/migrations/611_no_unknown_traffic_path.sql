-- +goose Up
-- Every byte now has a path: a relay's is counted by the relay carrier, an edge's by its attachment, the rest is direct. The
-- rows recorded before that said "unknown"; pre-launch, they are test traffic only.
SET LOCAL lock_timeout = '5s';
DELETE FROM paperboat.resource_bandwidth_events WHERE mode='unknown';
DELETE FROM paperboat.resource_bandwidth_hourly WHERE mode='unknown';
DELETE FROM paperboat.flow_events WHERE path_mode='unknown';

-- +goose Down
SELECT 1;
