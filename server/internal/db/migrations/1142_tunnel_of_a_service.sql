-- +goose Up
-- A tunnel made for a published service (an app or a device) names it: the server fills in origin_address from the service, and
-- the route serves only while the service stands. There is no foreign key on purpose: a tunnel whose service is gone says so.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.tunnel_routes ADD COLUMN service_id text;
-- small-table
CREATE INDEX tunnel_routes_service ON paperboat.tunnel_routes(service_id) WHERE service_id IS NOT NULL AND deleted_at IS NULL;

-- goose ends a statement at a line-end semicolon, so these two bodies have none.
-- Where a service of machine is now, for one port; none when it is not that machine's, or is a network or another port.
CREATE FUNCTION paperboat.tunnel_service_address(service text, machine text, port integer) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN n.kind = 'port' THEN 'localhost' WHEN strpos(n.target, ':') > 0 THEN '[' || n.target || ']' ELSE n.target END || ':' || tunnel_service_address.port
 FROM machine_port_names n WHERE n.id = service AND n.machine_id = machine AND tunnel_service_address.port BETWEEN 1 AND 65535
  AND (n.kind = 'host' OR (n.kind IN ('port', 'host_port') AND n.port = tunnel_service_address.port))
$$;

-- Whether a tunnel of actor on machine may open address as that service: it is still there, and actor still reaches it on
-- that port, by the same authorities as every private use of it.
CREATE FUNCTION paperboat.tunnel_service_stands(service text, actor text, machine text, address text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS(SELECT 1 FROM machine_port_names n CROSS JOIN LATERAL (SELECT substring(tunnel_service_stands.address FROM ':([0-9]{1,5})$')::integer AS port) a
  WHERE n.id = service AND tunnel_service_address(service, machine, a.port) = tunnel_service_stands.address
   AND CASE WHEN n.kind = 'port' THEN EXISTS(SELECT 1 FROM machine_service_authorities(actor, machine, a.port))
    ELSE EXISTS(SELECT 1 FROM machine_lan_service_authorities(actor, machine, service, a.port)) END)
$$;

-- +goose Down
-- Forward only.
