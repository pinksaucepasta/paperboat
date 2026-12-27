-- +goose Up
SET lock_timeout = '5s';
-- seen: whether the publishing machine's last complete scan of its network found the device.
ALTER TABLE paperboat.machine_subnet_hosts ADD COLUMN seen boolean NOT NULL DEFAULT true;

-- subnet_devices is what a published subnet shows actor: its hosts that hold an address, and, instead of those
-- published as a service of their own, that service's name and address when actor may see it (as serviceSelect does:
-- in_team is false for a personal workspace, token is the scoped API token or NULL).
-- +goose StatementBegin
CREATE FUNCTION paperboat.subnet_devices(service text, actor text, in_team boolean, admin boolean, token text)
    RETURNS TABLE(ip inet, address inet, ports text, name text, checked_at timestamptz, seen boolean, last_seen timestamptz, service_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT h.ip, h.address, coalesce(h.ports, ''), h.name, h.ports_check_requested_at, h.seen, h.last_seen, ''
  FROM machine_port_names s JOIN machine_subnet_hosts h ON h.service_id = s.id
  WHERE s.id = service AND NOT EXISTS (SELECT 1 FROM machine_port_names p WHERE p.machine_id = s.machine_id AND p.kind = 'host' AND p.target = host(h.ip))
 UNION ALL
 SELECT p.target::inet, p.address, coalesce(p.ports, ''), p.name, p.ports_check_requested_at, true, NULL, p.id
  FROM machine_port_names s JOIN machine_port_names p ON p.machine_id = s.machine_id AND p.kind = 'host'
  WHERE s.id = service AND s.kind = 'subnet' AND p.address IS NOT NULL
   AND CASE WHEN p.target ~ '^[0-9.]+$|:' THEN p.target::inet <<= s.target::inet ELSE false END
   AND (NOT in_team OR admin OR machine_management_allowed(actor, p.machine_id) OR viewer_reaches_service(actor, p.id))
   AND (token IS NULL OR api_token_scope_sees_item(token, 'service', p.id))
$$;
-- +goose StatementEnd

-- +goose Down
SET lock_timeout = '5s';
DROP FUNCTION paperboat.subnet_devices(text, text, boolean, boolean, text);
ALTER TABLE paperboat.machine_subnet_hosts DROP COLUMN seen;
