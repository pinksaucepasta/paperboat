-- +goose Up
-- 1130's subnet_devices and 606's add_subnet_hosts for a machine that publishes two networks with the same addresses: a
-- published device stands in for the found one at its address only in its own network.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.subnet_devices(service text, actor text, in_team boolean, admin boolean, token text)
    RETURNS TABLE(ip inet, address inet, ports text, name text, checked_at timestamptz, last_seen timestamptz, service_id text, ports_more boolean)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT h.ip, h.address, coalesce(h.ports, ''), coalesce(nullif(h.name, ''), h.label), h.ports_check_requested_at, h.gone_at, '', h.ports_more
  FROM machine_port_names s JOIN machine_subnet_hosts h ON h.service_id = s.id
  WHERE s.id = service AND NOT EXISTS (SELECT 1 FROM machine_port_names p WHERE p.machine_id = s.machine_id AND p.kind = 'host' AND p.target = host(h.ip)
   AND coalesce(p.network = s.network, true))
 UNION ALL
 SELECT p.target::inet, p.address, coalesce(p.ports, ''), p.name, p.ports_check_requested_at, p.gone_at, p.id, p.ports_more
  FROM machine_port_names s JOIN machine_port_names p ON p.machine_id = s.machine_id AND p.kind = 'host'
  WHERE s.id = service AND s.kind = 'subnet' AND p.address IS NOT NULL AND coalesce(p.network = s.network, true)
   AND CASE WHEN p.target ~ '^[0-9.]+$|:' THEN p.target::inet <<= s.target::inet ELSE false END
   AND (NOT in_team OR admin OR machine_management_allowed(actor, p.machine_id) OR viewer_reaches_service(actor, p.id))
   AND (token IS NULL OR api_token_scope_sees_item(token, 'service', p.id))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.add_subnet_hosts(service text, hosts jsonb, max_hosts integer, evict boolean) RETURNS integer
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 machine text;
 range_ inet;
 own_network text;
 fresh jsonb;
 room integer;
 addresses inet[];
BEGIN
 SELECT p.machine_id, p.target::inet, p.network INTO machine, range_, own_network FROM machine_port_names p WHERE p.id = service AND p.kind = 'subnet' FOR NO KEY UPDATE;
 IF machine IS NULL THEN RETURN 0; END IF;
 UPDATE machine_subnet_hosts h SET last_seen = now(), name = coalesce(nullif(i ->> 'name', ''), h.name)
  FROM jsonb_array_elements(hosts) i WHERE h.service_id = service AND h.ip = (i ->> 'ip')::inet;
 SELECT CASE WHEN evict THEN max_hosts ELSE max_hosts - count(*) END INTO room FROM machine_subnet_hosts h WHERE h.service_id = service;
 SELECT coalesce(jsonb_agg(x.i), '[]'::jsonb) INTO fresh FROM (SELECT DISTINCT ON ((i ->> 'ip')::inet) i FROM jsonb_array_elements(hosts) i
  WHERE (i ->> 'ip')::inet <<= range_
   AND NOT EXISTS (SELECT 1 FROM machine_subnet_hosts h WHERE h.service_id = service AND h.ip = (i ->> 'ip')::inet)
   AND NOT EXISTS (SELECT 1 FROM machine_port_names p WHERE p.machine_id = machine AND p.kind = 'host' AND p.target = i ->> 'ip'
    AND coalesce(p.network = own_network, true))
  ORDER BY (i ->> 'ip')::inet LIMIT greatest(room, 0)) x;
 addresses := ARRAY(SELECT a.address FROM take_service_addresses(machine, jsonb_array_length(fresh)) a ORDER BY a.n);
 IF cardinality(addresses) = 0 THEN RETURN 0; END IF;
 DELETE FROM machine_subnet_hosts h WHERE h.service_id = service AND h.ip IN (SELECT o.ip FROM machine_subnet_hosts o WHERE o.service_id = service
  ORDER BY o.last_seen DESC, o.ip OFFSET max_hosts - cardinality(addresses));
 INSERT INTO machine_subnet_hosts(service_id, ip, address, ports, name, ports_check_requested_at)
  SELECT service, (f.i ->> 'ip')::inet, addresses[f.n], nullif(f.i ->> 'ports', ''), coalesce(f.i ->> 'name', ''), now()
  FROM jsonb_array_elements(fresh) WITH ORDINALITY f(i, n) WHERE f.n <= cardinality(addresses);
 RETURN cardinality(addresses);
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
