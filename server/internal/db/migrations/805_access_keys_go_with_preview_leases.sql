-- +goose Up
-- An ended link takes its access keys with it (804).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
CREATE TRIGGER preview_leases_access_keys_end AFTER UPDATE OF terminal_state ON paperboat.preview_leases
    FOR EACH ROW WHEN (OLD.terminal_state = 'active' AND NEW.terminal_state <> 'active')
    EXECUTE FUNCTION paperboat.delete_access_keys('preview');
CREATE TRIGGER preview_leases_access_keys_delete AFTER DELETE ON paperboat.preview_leases
    FOR EACH ROW EXECUTE FUNCTION paperboat.delete_access_keys('preview');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
DROP TRIGGER preview_leases_access_keys_delete ON paperboat.preview_leases;
DROP TRIGGER preview_leases_access_keys_end ON paperboat.preview_leases;
