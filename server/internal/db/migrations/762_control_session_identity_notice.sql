-- +goose Up
-- A renewed or ended machine-control session is an identity change too (migration 761).
SET LOCAL lock_timeout = '5s';
CREATE TRIGGER machine_control_sessions_notify_identity AFTER UPDATE OR DELETE ON paperboat.machine_control_sessions FOR EACH ROW EXECUTE FUNCTION paperboat.notify_machine_identity();

-- +goose Down
-- Forward only.
