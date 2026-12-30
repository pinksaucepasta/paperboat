-- +goose Up
SET LOCAL lock_timeout = '5s';
UPDATE paperboat.user_machine_access_sessions SET machine_service_port=NULL
 WHERE machine_service_source_kind='exit' AND machine_service_port IS NOT NULL;

-- +goose Down
-- Forward only.
