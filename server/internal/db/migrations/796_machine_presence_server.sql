-- +goose Up
-- presence_server is the server process that holds the machine's events wait. While it is set last_seen_at is the end of
-- the year 9999: seen now, whoever compares it. It goes back to the time of the last wait when the process lets go of the
-- machine, when the process itself is gone (ReleaseGonePresenceServers) and when the machine goes offline.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machines ADD COLUMN presence_server text;

-- Every other statement that writes last_seen_at or online may ignore presence_server.
-- +goose StatementBegin
CREATE FUNCTION paperboat.keep_held_presence() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.online THEN
    NEW.last_seen_at := '9999-12-31 00:00:00+00';
  ELSE
    NEW.presence_server := NULL;
    NEW.last_seen_at := least(NEW.last_seen_at, now());
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER user_machines_keep_held_presence BEFORE UPDATE ON paperboat.user_machines
FOR EACH ROW WHEN (NEW.presence_server IS NOT NULL) EXECUTE FUNCTION paperboat.keep_held_presence();

-- The process that no longer vouches for the machine hears it and claims the machine again at its next wait.
-- +goose StatementBegin
CREATE FUNCTION paperboat.notify_presence_lost() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'presence-lost:' || OLD.presence_server || ':' || OLD.id);
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER user_machines_notify_presence_lost AFTER UPDATE ON paperboat.user_machines
FOR EACH ROW WHEN (OLD.presence_server IS NOT NULL AND OLD.presence_server IS DISTINCT FROM NEW.presence_server)
EXECUTE FUNCTION paperboat.notify_presence_lost();

-- What the offline sweep looks through every second: the online machines no process vouches for. last_seen_at is not in it,
-- because an indexed column makes its every write rewrite all the table's indexes (migration 690).
-- small-table
CREATE INDEX user_machines_presence_unheld ON paperboat.user_machines (id) WHERE state = 'online' AND online AND presence_server IS NULL;

CREATE OR REPLACE VIEW paperboat.live_user_machines AS
 SELECT * FROM paperboat.user_machines WHERE deleted_at IS NULL AND revoked_at IS NULL;

-- +goose Down
-- Forward only.
