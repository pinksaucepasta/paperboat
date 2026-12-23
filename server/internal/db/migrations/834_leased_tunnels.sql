-- +goose Up
-- Temporary tunnels come and go all the time, so the port 443 name check may not read every name for each. A tunnel holds a
-- name through its routes only (shared_443_names_v1), so a new tunnel has none yet and an ended one gives its names up:
-- only a changed address can conflict here, as long as a deleted tunnel stays deleted. New routes are checked in 835.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.tunnels DROP CONSTRAINT tunnels_stable_endpoint_key;
DROP TRIGGER shared_443_lock ON paperboat.tunnels;
DROP TRIGGER shared_443_check ON paperboat.tunnels;
CREATE TRIGGER shared_443_lock BEFORE INSERT OR UPDATE OF stable_endpoint ON paperboat.tunnels
FOR EACH STATEMENT EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER shared_443_check AFTER UPDATE OF stable_endpoint ON paperboat.tunnels
FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_shared_443_names_v1();

-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_stays_deleted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 RAISE EXCEPTION 'a deleted tunnel cannot be used again' USING ERRCODE = '23514';
END $$;
-- +goose StatementEnd
CREATE TRIGGER tunnel_stays_deleted BEFORE UPDATE OF desired_state ON paperboat.tunnels FOR EACH ROW
WHEN (OLD.desired_state = 'deleted' AND NEW.desired_state <> 'deleted') EXECUTE FUNCTION paperboat.tunnel_stays_deleted();

-- A tunnel just made lasting still runs its temporary route next to the lasting one. Any change to the tunnel ends that at
-- once: the temporary route has the settings it started with. The transaction that made it lasting does not count.
-- Every writer of tunnel_routes also advances the tunnel's generation; people, teams and IP rules are the tunnel's own rows,
-- read by both routes.
-- +goose StatementBegin
CREATE FUNCTION paperboat.end_converted_tunnel_lease(wanted text) RETURNS void
LANGUAGE sql SET search_path TO paperboat, pg_catalog AS $$
 WITH ended AS (DELETE FROM tunnel_leases WHERE tunnel_id = wanted AND converted_at IS NOT NULL
  AND converted_xid <> pg_current_xact_id()::text::bigint RETURNING tunnel_id)
 UPDATE endpoints e SET desired_state = 'removed', updated_at = now() FROM ended WHERE e.tunnel_id = ended.tunnel_id AND e.kind = 'lease';
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_change_ends_converted_lease() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM paperboat.end_converted_tunnel_lease(NEW.id);
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER tunnel_change_ends_converted_lease AFTER UPDATE ON paperboat.tunnels FOR EACH ROW
WHEN ((OLD.generation, OLD.access_mode, OLD.desired_state, OLD.stable_endpoint, OLD.expires_at)
 IS DISTINCT FROM (NEW.generation, NEW.access_mode, NEW.desired_state, NEW.stable_endpoint, NEW.expires_at))
EXECUTE FUNCTION paperboat.tunnel_change_ends_converted_lease();

-- +goose Down
-- Forward only.
SELECT 1;
