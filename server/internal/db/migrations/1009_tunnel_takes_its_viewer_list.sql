-- +paperboat post-deploy
-- +goose Up
-- The list of people goes with its tunnel (533 did it with each route).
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
