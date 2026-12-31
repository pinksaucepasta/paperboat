-- +goose Up
-- Every service has the workspace it was made in (1281). Its name is unique there: the same one in another workspace on the
-- same machine is another service.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.machine_port_names
 ADD CONSTRAINT machine_port_names_owner_check CHECK (num_nonnulls(owner_account_id, owner_team_id) = 1) NOT VALID;
ALTER TABLE paperboat.machine_front_desks ALTER COLUMN workspace DROP DEFAULT;
-- small-table
DROP INDEX paperboat.machine_port_names_own;
CREATE UNIQUE INDEX machine_port_names_own ON paperboat.machine_port_names(machine_id, coalesce(owner_team_id, owner_account_id), coalesce(device_id, ''), name) WHERE machine_id IS NOT NULL;

-- 606's, for a workspace instead of a machine: a machine has services of several.
-- +goose StatementBegin
CREATE FUNCTION paperboat.take_service_addresses(team text, account text, wanted integer) RETURNS TABLE(n bigint, address inet)
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 ws text := coalesce(team, account);
 low integer;
 size CONSTANT integer := 16383;
 start integer;
 taken integer[];
BEGIN
 IF ws IS NULL OR wanted < 1 THEN RETURN; END IF;
 low := CASE WHEN team IS NULL THEN 1 ELSE 16384 END;
 INSERT INTO service_address_counters AS c(workspace, last)
  VALUES (CASE WHEN team IS NULL THEN 'user:' ELSE 'team:' END || ws,
   CASE WHEN team IS NULL THEN 0 ELSE low + (hashtextextended(ws, 0) & 2147483647)::integer % size END)
  ON CONFLICT (workspace) DO UPDATE SET last = c.last RETURNING c.last INTO start;
 taken := ARRAY(SELECT g.i FROM generate_series(low, low + size - 1) g(i)
  WHERE NOT EXISTS (SELECT 1 FROM machine_port_names p
    WHERE p.address = inet '127.100.128.0' + g.i AND coalesce(p.owner_team_id, p.owner_account_id) = ws)
   AND NOT EXISTS (SELECT 1 FROM machine_subnet_hosts h JOIN machine_port_names p ON p.id = h.service_id
    WHERE h.address = inet '127.100.128.0' + g.i AND coalesce(p.owner_team_id, p.owner_account_id) = ws)
  ORDER BY (g.i - start - 1 + size) % size LIMIT wanted);
 IF cardinality(taken) = 0 THEN RETURN; END IF;
 UPDATE service_address_counters c SET last = taken[cardinality(taken)] WHERE c.workspace = CASE WHEN team IS NULL THEN 'user:' ELSE 'team:' END || ws;
 RETURN QUERY SELECT u.n, inet '127.100.128.0' + u.i FROM unnest(taken) WITH ORDINALITY u(i, n);
END $$;
-- +goose StatementEnd

-- 1151's, with the hosts and addresses of the subnet's own workspace.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.add_subnet_hosts(service text, hosts jsonb, max_hosts integer, evict boolean) RETURNS integer
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 machine text;
 team text;
 account text;
 range_ inet;
 own_network text;
 fresh jsonb;
 room integer;
 addresses inet[];
BEGIN
 SELECT p.machine_id, p.target::inet, p.network, p.owner_team_id, p.owner_account_id INTO machine, range_, own_network, team, account FROM machine_port_names p WHERE p.id = service AND p.kind = 'subnet' FOR NO KEY UPDATE;
 IF machine IS NULL THEN RETURN 0; END IF;
 UPDATE machine_subnet_hosts h SET last_seen = now(), name = coalesce(nullif(i ->> 'name', ''), h.name)
  FROM jsonb_array_elements(hosts) i WHERE h.service_id = service AND h.ip = (i ->> 'ip')::inet;
 SELECT CASE WHEN evict THEN max_hosts ELSE max_hosts - count(*) END INTO room FROM machine_subnet_hosts h WHERE h.service_id = service;
 SELECT coalesce(jsonb_agg(x.i), '[]'::jsonb) INTO fresh FROM (SELECT DISTINCT ON ((i ->> 'ip')::inet) i FROM jsonb_array_elements(hosts) i
  WHERE (i ->> 'ip')::inet <<= range_
   AND NOT EXISTS (SELECT 1 FROM machine_subnet_hosts h WHERE h.service_id = service AND h.ip = (i ->> 'ip')::inet)
   AND NOT EXISTS (SELECT 1 FROM machine_port_names p WHERE p.machine_id = machine AND coalesce(p.owner_team_id, p.owner_account_id) = coalesce(team, account) AND p.kind = 'host' AND p.target = i ->> 'ip'
    AND coalesce(p.network = own_network, true))
  ORDER BY (i ->> 'ip')::inet LIMIT greatest(room, 0)) x;
 addresses := ARRAY(SELECT a.address FROM take_service_addresses(team, account, jsonb_array_length(fresh)) a ORDER BY a.n);
 IF cardinality(addresses) = 0 THEN RETURN 0; END IF;
 DELETE FROM machine_subnet_hosts h WHERE h.service_id = service AND h.ip IN (SELECT o.ip FROM machine_subnet_hosts o WHERE o.service_id = service
  ORDER BY o.last_seen DESC, o.ip OFFSET max_hosts - cardinality(addresses));
 INSERT INTO machine_subnet_hosts(service_id, ip, address, ports, name, ports_check_requested_at)
  SELECT service, (f.i ->> 'ip')::inet, addresses[f.n], nullif(f.i ->> 'ports', ''), coalesce(f.i ->> 'name', ''), now()
  FROM jsonb_array_elements(fresh) WITH ORDINALITY f(i, n) WHERE f.n <= cardinality(addresses);
 RETURN cardinality(addresses);
END $$;
-- +goose StatementEnd

-- A machine that moves takes the services and the front desk of the workspace it leaves along, under names of their own and
-- with addresses of the new workspace. Where the new one has the name on this machine already, that service keeps it.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.move_service_addresses() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 left_ text := coalesce(OLD.owner_team_id, OLD.user_id);
 account text := CASE WHEN NEW.owner_team_id IS NULL THEN NEW.user_id END;
 moved text[] := ARRAY(SELECT n.id FROM machine_port_names n WHERE n.machine_id = NEW.id AND coalesce(n.owner_team_id, n.owner_account_id) = left_);
BEGIN
 UPDATE machine_port_names n SET scope = 'machine', owner_account_id = account, owner_team_id = NEW.owner_team_id,
   name = CASE WHEN EXISTS(SELECT 1 FROM machine_port_names o WHERE o.machine_id = NEW.id AND o.name = n.name AND o.device_id IS NOT DISTINCT FROM n.device_id
     AND coalesce(o.owner_team_id, o.owner_account_id) = coalesce(NEW.owner_team_id, account)) THEN left(n.name, 56) || '-' || left(md5(n.id), 6) ELSE n.name END
  WHERE n.id = ANY(moved);
 UPDATE machine_port_names p SET address = a.address
  FROM (SELECT o.id, row_number() OVER (ORDER BY o.id) AS n FROM machine_port_names o WHERE o.id = ANY(moved) AND o.kind = 'host') o
  JOIN take_service_addresses(NEW.owner_team_id, account, (SELECT count(*) FROM machine_port_names WHERE id = ANY(moved) AND kind = 'host')::integer) a ON a.n = o.n
  WHERE p.id = o.id;
 UPDATE machine_subnet_hosts h SET address = a.address
  FROM (SELECT s.service_id, s.ip, row_number() OVER (ORDER BY s.service_id, s.ip) AS n FROM machine_subnet_hosts s WHERE s.service_id = ANY(moved)) o
  JOIN take_service_addresses(NEW.owner_team_id, account, (SELECT count(*) FROM machine_subnet_hosts s WHERE s.service_id = ANY(moved))::integer) a ON a.n = o.n
  WHERE h.service_id = o.service_id AND h.ip = o.ip;
 INSERT INTO machine_front_desks(machine_id, workspace, port, scheme, updated_by, updated_at)
  SELECT d.machine_id, coalesce(NEW.owner_team_id, 'personal'), d.port, d.scheme, d.updated_by, d.updated_at FROM machine_front_desks d
  WHERE d.machine_id = NEW.id AND d.workspace = coalesce(OLD.owner_team_id, 'personal') ON CONFLICT DO NOTHING;
 DELETE FROM machine_front_desks d WHERE d.machine_id = NEW.id AND d.workspace = coalesce(OLD.owner_team_id, 'personal')
  AND d.workspace <> coalesce(NEW.owner_team_id, 'personal');
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- What a team published on a machine ends when the machine leaves the team: nothing of it stays behind on the machine. A
-- machine the team owns takes it along instead (move_service_addresses).
-- +goose StatementBegin
CREATE FUNCTION paperboat.end_services_of_unshared_machine() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 IF EXISTS(SELECT 1 FROM user_machines m WHERE m.id = NEW.resource_id AND m.owner_team_id = NEW.team_id) THEN RETURN NULL; END IF;
 DELETE FROM machine_port_names WHERE machine_id = NEW.resource_id AND owner_team_id = NEW.team_id;
 DELETE FROM machine_front_desks WHERE machine_id = NEW.resource_id AND workspace = NEW.team_id;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER team_resource_bindings_end_services AFTER UPDATE OF active ON paperboat.team_resource_bindings
    FOR EACH ROW WHEN (OLD.active AND NOT NEW.active AND NEW.resource_kind = 'machine') EXECUTE FUNCTION paperboat.end_services_of_unshared_machine();

-- +goose Down
-- Forward only.
