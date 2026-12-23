-- +goose Up
-- A machine's held events wait is checked against what the server remembers of its identity (controlplane VerifyMachineWait).
-- Anything that ends or changes that identity notifies 'identity:<machine>' in the same transaction. A heartbeat writes none
-- of these columns, so it does not run the trigger.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.notify_machine_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'identity:' || CASE WHEN TG_TABLE_NAME = 'user_machines' THEN to_jsonb(OLD)->>'id' ELSE to_jsonb(OLD)->>'machine_id' END);
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER user_machines_notify_identity AFTER UPDATE OF user_id, environment_id, installation_generation, public_identity_key, seat_state, revoked_at, deleted_at ON paperboat.user_machines FOR EACH ROW
 WHEN ((OLD.user_id, OLD.environment_id, OLD.installation_generation, OLD.public_identity_key, OLD.seat_state, OLD.revoked_at, OLD.deleted_at) IS DISTINCT FROM (NEW.user_id, NEW.environment_id, NEW.installation_generation, NEW.public_identity_key, NEW.seat_state, NEW.revoked_at, NEW.deleted_at))
 EXECUTE FUNCTION paperboat.notify_machine_identity();
CREATE TRIGGER user_machines_notify_identity_delete AFTER DELETE ON paperboat.user_machines FOR EACH ROW EXECUTE FUNCTION paperboat.notify_machine_identity();

-- +goose Down
-- Forward only.
