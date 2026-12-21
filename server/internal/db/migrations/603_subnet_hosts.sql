-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A published subnet makes every host in it usable, but only a host that was found by a scan, added or used once holds
-- a client address: a range never takes one per address. At most max_hosts of a subnet are kept (wire.MaxSubnetHosts);
-- a scan then replaces the ones not seen for longest, and nothing else adds more.
CREATE TABLE paperboat.machine_subnet_hosts (
    service_id text NOT NULL REFERENCES paperboat.machine_port_names(id) ON DELETE CASCADE,
    ip inet NOT NULL CHECK (masklen(ip) = CASE family(ip) WHEN 4 THEN 32 ELSE 128 END),
    address inet NOT NULL CHECK (address << inet '127.100.128.0/17' AND address NOT IN (inet '127.100.128.0', inet '127.100.255.255')),
    ports text CHECK (ports IS NULL OR ports ~ '^[0-9][0-9,-]*$' AND length(ports) <= 1024),
    ports_check_requested_at timestamptz,
    name text NOT NULL DEFAULT '' CHECK (length(name) <= 253),
    last_seen timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (service_id, ip)
);

-- The last client address each workspace gave out. Addresses are handed out in turn, so one a removed host had is not
-- given to another host until the whole pool has been used: an address someone saved never silently means another host.
-- Updating the row also makes concurrent allocations wait for each other, and a serializable one retry.
CREATE TABLE paperboat.service_address_counters (
    workspace text PRIMARY KEY,
    last integer NOT NULL CHECK (last BETWEEN 0 AND 32766)
);

-- take_service_addresses gives up to wanted unused client addresses of the machine's workspace, numbered from 1. A
-- personal workspace uses 127.100.128.1 to 127.100.191.255 from the start, a team 127.100.192.0 to 127.100.255.254 from
-- a point of its own, because one computer shows the services of its user's personal machines and teams together.
-- +goose StatementBegin
CREATE FUNCTION paperboat.take_service_addresses(target_machine text, wanted integer) RETURNS TABLE(n bigint, address inet)
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 ws text;
 team text;
 low integer;
 size CONSTANT integer := 16383;
 start integer;
 taken integer[];
BEGIN
 SELECT coalesce(m.owner_team_id, m.user_id), m.owner_team_id INTO ws, team FROM user_machines m WHERE m.id = target_machine;
 IF ws IS NULL OR wanted < 1 THEN RETURN; END IF;
 low := CASE WHEN team IS NULL THEN 1 ELSE 16384 END;
 INSERT INTO service_address_counters AS c(workspace, last)
  VALUES (CASE WHEN team IS NULL THEN 'user:' ELSE 'team:' END || ws,
   CASE WHEN team IS NULL THEN 0 ELSE low + (hashtextextended(ws, 0) & 2147483647)::integer % size END)
  ON CONFLICT (workspace) DO UPDATE SET last = c.last RETURNING c.last INTO start;
 taken := ARRAY(SELECT g.i FROM generate_series(low, low + size - 1) g(i)
  WHERE NOT EXISTS (SELECT 1 FROM machine_port_names p JOIN user_machines m ON m.id = p.machine_id
    WHERE p.address = inet '127.100.128.0' + g.i AND coalesce(m.owner_team_id, m.user_id) = ws)
   AND NOT EXISTS (SELECT 1 FROM machine_subnet_hosts h JOIN machine_port_names p ON p.id = h.service_id JOIN user_machines m ON m.id = p.machine_id
    WHERE h.address = inet '127.100.128.0' + g.i AND coalesce(m.owner_team_id, m.user_id) = ws)
  ORDER BY (g.i - start - 1 + size) % size LIMIT wanted);
 IF cardinality(taken) = 0 THEN RETURN; END IF;
 UPDATE service_address_counters c SET last = taken[cardinality(taken)] WHERE c.workspace = CASE WHEN team IS NULL THEN 'user:' ELSE 'team:' END || ws;
 RETURN QUERY SELECT u.n, inet '127.100.128.0' + u.i FROM unnest(taken) WITH ORDINALITY u(i, n);
END $$;
-- +goose StatementEnd

-- add_subnet_hosts gives hosts of a published subnet (hosts: [{ip, ports, name}], ports canonical) a client address and
-- asks for their common-port check; a known host is only marked seen. Addresses outside the range, and those a host
-- service of the machine already publishes, are left out. With evict (a scan) new hosts replace the ones not seen for
-- longest once the subnet holds max_hosts; without it they are left out. It returns how many hosts are new.
-- +goose StatementBegin
CREATE FUNCTION paperboat.add_subnet_hosts(service text, hosts jsonb, max_hosts integer, evict boolean) RETURNS integer
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 machine text;
 range_ inet;
 fresh jsonb;
 room integer;
 addresses inet[];
BEGIN
 SELECT p.machine_id, p.target::inet INTO machine, range_ FROM machine_port_names p WHERE p.id = service AND p.kind = 'subnet' FOR NO KEY UPDATE;
 IF machine IS NULL THEN RETURN 0; END IF;
 UPDATE machine_subnet_hosts h SET last_seen = now(), name = coalesce(nullif(i ->> 'name', ''), h.name)
  FROM jsonb_array_elements(hosts) i WHERE h.service_id = service AND h.ip = (i ->> 'ip')::inet;
 SELECT CASE WHEN evict THEN max_hosts ELSE max_hosts - count(*) END INTO room FROM machine_subnet_hosts h WHERE h.service_id = service;
 SELECT coalesce(jsonb_agg(x.i), '[]'::jsonb) INTO fresh FROM (SELECT DISTINCT ON ((i ->> 'ip')::inet) i FROM jsonb_array_elements(hosts) i
  WHERE (i ->> 'ip')::inet <<= range_
   AND NOT EXISTS (SELECT 1 FROM machine_subnet_hosts h WHERE h.service_id = service AND h.ip = (i ->> 'ip')::inet)
   AND NOT EXISTS (SELECT 1 FROM machine_port_names p WHERE p.machine_id = machine AND p.kind = 'host' AND p.target = i ->> 'ip')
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
