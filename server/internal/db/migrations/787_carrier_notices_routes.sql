-- +goose Up
-- See migration 785.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.notify_route_carrier() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'carrier:' || NEW.id);
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER control_routes_notify_carrier AFTER UPDATE OF environment_id, kind, desired_state, desired_revision, public_host, managed_public_host ON paperboat.control_routes FOR EACH ROW
 WHEN (NEW.kind = 'runtime_https_wss' AND (OLD.environment_id, OLD.kind, OLD.desired_state, OLD.desired_revision, OLD.public_host, OLD.managed_public_host) IS DISTINCT FROM (NEW.environment_id, NEW.kind, NEW.desired_state, NEW.desired_revision, NEW.public_host, NEW.managed_public_host))
 EXECUTE FUNCTION paperboat.notify_route_carrier();

-- +goose Down
-- Forward only.
