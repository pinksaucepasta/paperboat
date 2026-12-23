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

-- A temporary tunnel's command and its machine hear when the tunnel starts or stops being reachable; a lasting one is
-- read when somebody looks.
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_leased_tunnel_health() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS (SELECT 1 FROM paperboat.tunnel_leases l WHERE l.tunnel_id = NEW.id AND l.end_reason IS NULL) THEN
  PERFORM paperboat.publish_machine_topic(ARRAY[NEW.created_by_host_id], 'tunnels');
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER tunnels_publish_lease_health AFTER UPDATE OF summary_code ON paperboat.tunnels
FOR EACH ROW WHEN (OLD.summary_code IS DISTINCT FROM NEW.summary_code) EXECUTE FUNCTION paperboat.publish_leased_tunnel_health();

-- +goose Down
-- Forward only.
SELECT 1;
