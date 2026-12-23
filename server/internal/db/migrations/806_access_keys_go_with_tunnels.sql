-- +goose Up
-- An ended link takes its access keys with it (804).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
CREATE TRIGGER tunnels_access_keys_end AFTER UPDATE OF deleted_at ON paperboat.tunnels
    FOR EACH ROW WHEN (OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL)
    EXECUTE FUNCTION paperboat.delete_access_keys('tunnel');
CREATE TRIGGER tunnels_access_keys_delete AFTER DELETE ON paperboat.tunnels
    FOR EACH ROW EXECUTE FUNCTION paperboat.delete_access_keys('tunnel');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
DROP TRIGGER tunnels_access_keys_delete ON paperboat.tunnels;
DROP TRIGGER tunnels_access_keys_end ON paperboat.tunnels;
