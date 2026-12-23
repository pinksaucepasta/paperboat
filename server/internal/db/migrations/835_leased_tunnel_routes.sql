-- +goose Up
-- A temporary tunnel can serve one file of the machine's Inbox. A new route is checked against the names of the other TLS
-- mode only, instead of all names against all names.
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
    WHERE r.protocol = 'http' AND r.desired_state <> 'deleted'
  ) OR EXISTS (
    SELECT 1 FROM inserted_routes r JOIN tunnels t ON t.id = r.tunnel_id
    CROSS JOIN LATERAL (SELECT lower(rtrim(coalesce(r.match_hostname, substring(t.stable_endpoint FROM 9)), '.')) AS hostname) n
    JOIN shared_443_names_v1 b ON NOT b.passthrough
      AND b.hostname IN (n.hostname, '*.' || substring(n.hostname FROM position('.' IN n.hostname) + 1))
    WHERE r.protocol = 'tls' AND r.desired_state <> 'deleted'
  ) THEN
    RAISE EXCEPTION 'hostname is already published in the other TLS mode on port 443; delete the conflicting route or domain, or choose another hostname'
      USING ERRCODE='23505',CONSTRAINT='shared_443_hostname_mode_conflict';
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
DROP TRIGGER shared_443_check ON paperboat.tunnel_routes;
CREATE TRIGGER shared_443_check AFTER UPDATE OF protocol, match_hostname, wildcard_suffix, match_type, desired_state, tunnel_id ON paperboat.tunnel_routes
FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_check_insert AFTER INSERT ON paperboat.tunnel_routes REFERENCING NEW TABLE AS inserted_routes
FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_inserted_route_443_names();

-- +goose Down
-- Forward only.
SELECT 1;
