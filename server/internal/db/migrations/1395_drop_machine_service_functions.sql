-- +paperboat post-deploy
-- +goose Up
-- The previous server took addresses for a machine and asked for a publish deny without a workspace until it drained.
SET LOCAL lock_timeout = '5s';
DROP FUNCTION paperboat.take_service_addresses(text, integer);
DROP FUNCTION paperboat.machine_publish_service_denied(text, text);

-- +goose Down
SELECT 1;
