-- +goose Up
-- See migration 785. Removing a machine deletes its carriers, which notify themselves.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.notify_machine_carriers() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'carrier:' || a.route_id) FROM paperboat.runtime_carrier_attachments a WHERE a.machine_id = NEW.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER user_machines_notify_carriers AFTER UPDATE OF user_id, environment_id, installation_generation, worker_generation, public_identity_key, seat_state, owner_team_id, revoked_at, deleted_at ON paperboat.user_machines FOR EACH ROW
 WHEN ((OLD.user_id, OLD.environment_id, OLD.installation_generation, OLD.worker_generation, OLD.public_identity_key, OLD.seat_state, OLD.owner_team_id, OLD.revoked_at, OLD.deleted_at) IS DISTINCT FROM (NEW.user_id, NEW.environment_id, NEW.installation_generation, NEW.worker_generation, NEW.public_identity_key, NEW.seat_state, NEW.owner_team_id, NEW.revoked_at, NEW.deleted_at))
 EXECUTE FUNCTION paperboat.notify_machine_carriers();

-- +goose Down
-- Forward only.
