-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Services: a name on a machine points at one of its own ports (kind port, the named ports of 309), a LAN host and
-- ports reached through the machine (host: an IP literal or DNS name) or a LAN range (subnet: a canonical CIDR).
-- The table keeps its name so the running server keeps working during the deploy. machine_port_names_machine stays
-- the one name list per machine; LAN kinds are machine scope only. ports is the canonical set of a LAN service
-- ("22,80,8000-8100"; NULL until known, never "all"); ports_check_requested_at is set while the publishing machine
-- checks a host's common ports (probe_host); address is the server's preferred client address of a host service
-- (127.100.128.1 to 127.100.255.254, unique per workspace, allocate_service_address); mac comes from discovery.
-- The checks are added NOT VALID and validated by 589.
ALTER TABLE paperboat.machine_port_names
 ADD COLUMN kind text NOT NULL DEFAULT 'port',
 ADD COLUMN target text,
 ADD COLUMN ports text,
 ADD COLUMN address inet,
 ADD COLUMN mac macaddr,
 ADD COLUMN ports_check_requested_at timestamptz,
 ALTER COLUMN port DROP NOT NULL;
ALTER TABLE paperboat.machine_port_names
 ADD CONSTRAINT machine_port_names_kind_check CHECK (kind IN ('port', 'host', 'subnet')) NOT VALID,
 ADD CONSTRAINT machine_port_names_kind_fields_check CHECK ((kind = 'port') = (port IS NOT NULL)
  AND (kind = 'port') = (target IS NULL) AND (kind <> 'port' OR ports IS NULL)
  AND (kind = 'host' OR ports_check_requested_at IS NULL)) NOT VALID,
 ADD CONSTRAINT machine_port_names_kind_scope_check CHECK (kind = 'port' OR scope = 'machine') NOT VALID,
 ADD CONSTRAINT machine_port_names_address_check CHECK ((kind = 'host') = (address IS NOT NULL) AND (address IS NULL
  OR (address << inet '127.100.128.0/17' AND address NOT IN (inet '127.100.128.0', inet '127.100.255.255')))) NOT VALID,
 ADD CONSTRAINT machine_port_names_target_check CHECK (target IS NULL OR length(target) BETWEEN 1 AND 253) NOT VALID,
 ADD CONSTRAINT machine_port_names_ports_check CHECK (ports IS NULL OR ports ~ '^[0-9][0-9,-]{0,1023}$') NOT VALID,
 ADD CONSTRAINT machine_port_names_mac_check CHECK (mac IS NULL OR kind = 'host') NOT VALID;

-- allocate_service_address returns the lowest free host-service address of the machine's workspace (its team, or
-- its owner's personal machines). A per-workspace transaction lock serializes concurrent publishes. The workspace
-- service cap (limits PortNames) keeps it far from full; NULL when full fails the address check.
-- +goose StatementBegin
CREATE FUNCTION paperboat.allocate_service_address(target_machine text) RETURNS inet LANGUAGE plpgsql AS $$
DECLARE
 ws text;
 picked inet;
BEGIN
 SELECT coalesce(owner_team_id, user_id) INTO ws FROM paperboat.user_machines WHERE id = target_machine;
 PERFORM pg_advisory_xact_lock(hashtextextended('service-address:' || ws, 0));
 SELECT inet '127.100.128.0' + n INTO picked FROM generate_series(1, 32766) n
  LEFT JOIN (SELECT p.address FROM paperboat.machine_port_names p JOIN paperboat.user_machines m ON m.id = p.machine_id
   WHERE p.address IS NOT NULL AND coalesce(m.owner_team_id, m.user_id) = ws) used ON used.address = inet '127.100.128.0' + n
  WHERE used.address IS NULL ORDER BY n LIMIT 1;
 RETURN picked;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
