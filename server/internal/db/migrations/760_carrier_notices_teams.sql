-- +goose Up
-- See migration 753.
SET LOCAL lock_timeout = '5s';
CREATE TRIGGER teams_notify_carriers AFTER UPDATE OF deleted_at, suspended ON paperboat.teams FOR EACH ROW
 WHEN ((OLD.deleted_at, OLD.suspended) IS DISTINCT FROM (NEW.deleted_at, NEW.suspended)) EXECUTE FUNCTION paperboat.notify_all_carriers();

-- +goose Down
-- Forward only.
