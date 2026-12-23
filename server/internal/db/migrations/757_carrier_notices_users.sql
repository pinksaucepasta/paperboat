-- +goose Up
-- See migration 753.
SET LOCAL lock_timeout = '5s';
CREATE TRIGGER users_notify_carriers AFTER UPDATE OF status ON paperboat.users FOR EACH ROW
 WHEN (OLD.status IS DISTINCT FROM NEW.status) EXECUTE FUNCTION paperboat.notify_all_carriers();

-- +goose Down
-- Forward only.
