-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A published subnet makes every host in it usable, but only a host that was found by a scan, added or used once holds
-- a client address: a range never takes one per address. At most max_hosts of a subnet are kept (wire.MaxSubnetHosts);
-- a new one then replaces the one not seen for longest.
CREATE TABLE paperboat.machine_subnet_hosts (
    service_id text NOT NULL REFERENCES paperboat.machine_port_names(id) ON DELETE CASCADE,
    ip inet NOT NULL CHECK (masklen(ip) = CASE family(ip) WHEN 4 THEN 32 ELSE 128 END),
    address inet NOT NULL CHECK (address << inet '127.100.128.0/17' AND address NOT IN (inet '127.100.128.0', inet '127.100.255.255')),
    ports text CHECK (ports IS NULL OR ports ~ '^[0-9][0-9,-]{0,1023}$'),
    ports_check_requested_at timestamptz,
    name text NOT NULL DEFAULT '' CHECK (length(name) <= 253),
    last_seen timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (service_id, ip)
);

-- free_service_addresses returns the lowest wanted free client addresses of the machine's workspace (its team, or its
-- owner's personal machines), numbered from 1. A per-workspace transaction lock serializes concurrent publishes.
-- +goose StatementBegin
CREATE FUNCTION paperboat.free_service_addresses(target_machine text, wanted integer) RETURNS TABLE(n bigint, address inet)
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 ws text;
BEGIN
 SELECT coalesce(m.owner_team_id, m.user_id) INTO ws FROM user_machines m WHERE m.id = target_machine;
 PERFORM pg_advisory_xact_lock(hashtextextended('service-address:' || ws, 0));
 RETURN QUERY WITH mine AS (SELECT p.id, p.address FROM machine_port_names p JOIN user_machines m ON m.id = p.machine_id
   WHERE p.kind <> 'port' AND coalesce(m.owner_team_id, m.user_id) = ws),
  used AS (SELECT mine.address AS a FROM mine WHERE mine.address IS NOT NULL
   UNION ALL SELECT h.address FROM machine_subnet_hosts h JOIN mine ON mine.id = h.service_id)
  SELECT row_number() OVER (ORDER BY g.i), inet '127.100.128.0' + g.i FROM generate_series(1, 32766) g(i)
   WHERE NOT EXISTS (SELECT 1 FROM used WHERE used.a = inet '127.100.128.0' + g.i) ORDER BY g.i LIMIT wanted;
END $$;
-- +goose StatementEnd

-- add_subnet_hosts gives hosts of a published subnet (hosts: [{ip, ports, name}], ports canonical) a client address and
-- asks for their common-port check; a known host is only marked seen. Addresses outside the range, and those a host
-- service of the machine already publishes, are left out. It returns how many hosts are new.
-- +goose StatementBegin
CREATE FUNCTION paperboat.add_subnet_hosts(service text, hosts jsonb, max_hosts integer) RETURNS integer
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 machine text;
 range_ inet;
 fresh jsonb;
 added integer;
BEGIN
 SELECT p.machine_id, p.target::inet INTO machine, range_ FROM machine_port_names p WHERE p.id = service AND p.kind = 'subnet' FOR NO KEY UPDATE;
 IF machine IS NULL THEN RETURN 0; END IF;
 UPDATE machine_subnet_hosts h SET last_seen = now(), name = coalesce(nullif(i ->> 'name', ''), h.name)
  FROM jsonb_array_elements(hosts) i WHERE h.service_id = service AND h.ip = (i ->> 'ip')::inet;
 SELECT coalesce(jsonb_agg(x.i), '[]'::jsonb) INTO fresh FROM (SELECT DISTINCT ON ((i ->> 'ip')::inet) i FROM jsonb_array_elements(hosts) i
  WHERE (i ->> 'ip')::inet <<= range_
   AND NOT EXISTS (SELECT 1 FROM machine_subnet_hosts h WHERE h.service_id = service AND h.ip = (i ->> 'ip')::inet)
   AND NOT EXISTS (SELECT 1 FROM machine_port_names p WHERE p.machine_id = machine AND p.kind = 'host' AND p.target = i ->> 'ip')
  ORDER BY (i ->> 'ip')::inet LIMIT max_hosts) x;
 IF jsonb_array_length(fresh) = 0 THEN RETURN 0; END IF;
 DELETE FROM machine_subnet_hosts h WHERE h.service_id = service AND h.ip IN (SELECT o.ip FROM machine_subnet_hosts o WHERE o.service_id = service
  ORDER BY o.last_seen DESC, o.ip OFFSET greatest(max_hosts - jsonb_array_length(fresh), 0));
 INSERT INTO machine_subnet_hosts(service_id, ip, address, ports, name, ports_check_requested_at)
  SELECT service, (f.i ->> 'ip')::inet, a.address, nullif(f.i ->> 'ports', ''), coalesce(f.i ->> 'name', ''), now()
  FROM jsonb_array_elements(fresh) WITH ORDINALITY f(i, n) JOIN free_service_addresses(machine, jsonb_array_length(fresh)) a ON a.n = f.n;
 GET DIAGNOSTICS added = ROW_COUNT;
 RETURN added;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
