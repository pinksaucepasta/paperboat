-- +goose Up
-- A temporary tunnel can serve one file of the machine's Inbox. A new route is checked against the names of the other TLS
-- mode only, instead of all names against all names. Giving a name up (an ended tunnel's route and domains, a retention
-- batch) can conflict with nothing, so it takes no product-wide lock and compares nothing.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.tunnel_routes
 DROP CONSTRAINT tunnel_routes_origin_scheme_check,
 ADD CONSTRAINT tunnel_routes_origin_scheme_check CHECK (origin_scheme IN ('http', 'https', 'h2c', 'unix', 'tcp', 'udp', 'file')
  AND (origin_scheme = 'udp') = (protocol = 'udp') AND (origin_scheme <> 'file' OR protocol = 'http')) NOT VALID;
-- +goose StatementBegin
CREATE FUNCTION paperboat.check_inserted_route_443_names() RETURNS trigger
LANGUAGE plpgsql SET search_path TO paperboat, pg_temp AS $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM inserted_routes r JOIN tunnels t ON t.id = r.tunnel_id
    CROSS JOIN LATERAL (SELECT lower(rtrim(coalesce(r.match_hostname, '*.' || r.wildcard_suffix, substring(t.stable_endpoint FROM 9)), '.')) AS hostname) n
    JOIN shared_443_names_v1 a ON a.passthrough
      AND (a.hostname = n.hostname OR (n.hostname LIKE '*.%' AND substring(a.hostname FROM position('.' IN a.hostname) + 1) = substring(n.hostname FROM 3)))
    WHERE r.protocol = 'http' AND r.desired_state <> 'deleted' AND t.desired_state <> 'deleted'
  ) OR EXISTS (
    SELECT 1 FROM inserted_routes r JOIN tunnels t ON t.id = r.tunnel_id
    CROSS JOIN LATERAL (SELECT lower(rtrim(coalesce(r.match_hostname, substring(t.stable_endpoint FROM 9)), '.')) AS hostname) n
    JOIN shared_443_names_v1 b ON NOT b.passthrough
      AND b.hostname IN (n.hostname, '*.' || substring(n.hostname FROM position('.' IN n.hostname) + 1))
    WHERE r.protocol = 'tls' AND r.desired_state <> 'deleted' AND t.desired_state <> 'deleted'
  ) THEN
    RAISE EXCEPTION 'hostname is already published in the other TLS mode on port 443; delete the conflicting route or domain, or choose another hostname'
      USING ERRCODE='23505',CONSTRAINT='shared_443_hostname_mode_conflict';
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
DROP TRIGGER shared_443_lock ON paperboat.tunnel_routes;
CREATE TRIGGER shared_443_lock BEFORE INSERT OR UPDATE OF protocol, match_hostname, wildcard_suffix, match_type, tunnel_id ON paperboat.tunnel_routes
FOR EACH STATEMENT EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
DROP TRIGGER shared_443_check ON paperboat.tunnel_routes;
CREATE TRIGGER shared_443_check AFTER UPDATE OF protocol, match_hostname, wildcard_suffix, match_type, tunnel_id ON paperboat.tunnel_routes
FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_check_insert AFTER INSERT ON paperboat.tunnel_routes REFERENCING NEW TABLE AS inserted_routes
FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_inserted_route_443_names();
CREATE TRIGGER shared_443_active_again_1_lock AFTER UPDATE ON paperboat.tunnel_routes FOR EACH ROW
WHEN (OLD.desired_state = 'deleted' AND NEW.desired_state <> 'deleted') EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER shared_443_active_again_2_check AFTER UPDATE ON paperboat.tunnel_routes FOR EACH ROW
WHEN (OLD.desired_state = 'deleted' AND NEW.desired_state <> 'deleted') EXECUTE FUNCTION paperboat.check_shared_443_names_v1();

-- Private access: the route of a tunnel on a machine's own name leads to exactly the service that name was given to.
-- +goose StatementBegin
CREATE FUNCTION paperboat.lazy_tunnel_route_target() RETURNS trigger LANGUAGE plpgsql SET search_path TO paperboat, pg_catalog AS $$
BEGIN
 IF EXISTS (SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id = NEW.tunnel_id AND l.owner_session_kind = 'lazy_runtime')
  AND NOT EXISTS (SELECT 1 FROM tunnels t JOIN lazy_access_policies p ON 'https://' || p.hostname = t.stable_endpoint
   WHERE t.id = NEW.tunnel_id AND p.machine_id = t.created_by_host_id AND p.account_id = t.account_id
    AND p.target_scheme = NEW.origin_scheme AND p.target_address = NEW.origin_address AND p.deleted_at IS NULL) THEN
  RAISE EXCEPTION 'the tunnel does not lead to the service its name belongs to' USING ERRCODE = '23514';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER lazy_tunnel_route_target BEFORE INSERT OR UPDATE OF tunnel_id, origin_scheme, origin_address ON paperboat.tunnel_routes
FOR EACH ROW EXECUTE FUNCTION paperboat.lazy_tunnel_route_target();

-- +goose Down
-- Forward only.
SELECT 1;
