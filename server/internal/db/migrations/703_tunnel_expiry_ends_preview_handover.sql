-- +goose Up
-- How long the tunnel lives ends the preview it came from too (661 without expires_at): the preview has no time limit of
-- its own during the handover, so it would have gone on serving past the tunnel's.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
CREATE OR REPLACE TRIGGER tunnel_ends_preview_handover AFTER UPDATE OF access_mode, desired_state, stable_endpoint, expires_at ON paperboat.tunnels
    FOR EACH ROW WHEN ((OLD.access_mode, OLD.desired_state, OLD.stable_endpoint, OLD.expires_at) IS DISTINCT FROM (NEW.access_mode, NEW.desired_state, NEW.stable_endpoint, NEW.expires_at))
    EXECUTE FUNCTION paperboat.end_preview_handover();

-- +goose Down
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
CREATE OR REPLACE TRIGGER tunnel_ends_preview_handover AFTER UPDATE OF access_mode, desired_state, stable_endpoint ON paperboat.tunnels
    FOR EACH ROW WHEN ((OLD.access_mode, OLD.desired_state, OLD.stable_endpoint) IS DISTINCT FROM (NEW.access_mode, NEW.desired_state, NEW.stable_endpoint))
    EXECUTE FUNCTION paperboat.end_preview_handover();
