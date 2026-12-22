-- +goose Up
-- A route was added, or changed what it serves (660).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
CREATE TRIGGER tunnel_route_insert_ends_preview_handover AFTER INSERT ON paperboat.tunnel_routes
    FOR EACH ROW EXECUTE FUNCTION paperboat.end_preview_handover();
CREATE TRIGGER tunnel_route_update_ends_preview_handover AFTER UPDATE ON paperboat.tunnel_routes
    FOR EACH ROW WHEN ((OLD.generation, OLD.desired_state, OLD.deleted_at) IS DISTINCT FROM (NEW.generation, NEW.desired_state, NEW.deleted_at))
    EXECUTE FUNCTION paperboat.end_preview_handover();

-- +goose Down
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
DROP TRIGGER tunnel_route_update_ends_preview_handover ON paperboat.tunnel_routes;
DROP TRIGGER tunnel_route_insert_ends_preview_handover ON paperboat.tunnel_routes;
