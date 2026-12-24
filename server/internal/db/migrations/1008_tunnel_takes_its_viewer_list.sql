-- +goose Up
-- User decision 2026-12-24: people are chosen for a tunnel, never for a hostname (1008 to 1012). The list goes with its
-- tunnel; 533 did it with each route.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
-- +goose StatementBegin
CREATE FUNCTION paperboat.delete_tunnel_viewer_policy() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  DELETE FROM paperboat.browser_viewer_policies WHERE resource_kind = 'tunnel' AND resource_id = OLD.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER tunnels_viewer_policy_delete AFTER DELETE ON paperboat.tunnels
    FOR EACH ROW EXECUTE FUNCTION paperboat.delete_tunnel_viewer_policy();

-- +goose Down
-- Forward only (zero users).
SELECT 1;
