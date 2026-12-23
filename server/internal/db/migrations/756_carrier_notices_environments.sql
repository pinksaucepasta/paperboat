-- +goose Up
-- See migration 753.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.notify_environment_carriers() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'carrier:' || r.id) FROM paperboat.control_routes r WHERE r.environment_id = NEW.id AND r.kind = 'runtime_https_wss';
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER control_environments_notify_carriers AFTER UPDATE OF desired_state ON paperboat.control_environments FOR EACH ROW
 WHEN (OLD.desired_state IS DISTINCT FROM NEW.desired_state) EXECUTE FUNCTION paperboat.notify_environment_carriers();

-- +goose Down
-- Forward only.
