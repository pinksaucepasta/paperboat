-- +goose Up
-- Who can open the tunnel, or whether it runs at all, changed (660).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
CREATE TRIGGER tunnel_ends_preview_handover AFTER UPDATE OF access_mode, desired_state, stable_endpoint ON paperboat.tunnels
    FOR EACH ROW WHEN ((OLD.access_mode, OLD.desired_state, OLD.stable_endpoint) IS DISTINCT FROM (NEW.access_mode, NEW.desired_state, NEW.stable_endpoint))
    EXECUTE FUNCTION paperboat.end_preview_handover();

-- +goose Down
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
DROP TRIGGER tunnel_ends_preview_handover ON paperboat.tunnels;
