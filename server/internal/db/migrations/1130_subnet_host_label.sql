-- +goose Up
-- label is what a found device is called while it has no name of its own ("Xiaomi device"): kept apart from name, so
-- that a scan it sleeps through never replaces its name.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_subnet_hosts ADD COLUMN label text NOT NULL DEFAULT 'Network device';

-- 1124's, with the label for a device without a name.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.subnet_devices(service text, actor text, in_team boolean, admin boolean, token text)
    RETURNS TABLE(ip inet, address inet, ports text, name text, checked_at timestamptz, last_seen timestamptz, service_id text, ports_more boolean)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT h.ip, h.address, coalesce(h.ports, ''), coalesce(nullif(h.name, ''), h.label), h.ports_check_requested_at, h.gone_at, '', h.ports_more
  FROM machine_port_names s JOIN machine_subnet_hosts h ON h.service_id = s.id
  WHERE s.id = service AND NOT EXISTS (SELECT 1 FROM machine_port_names p WHERE p.machine_id = s.machine_id AND p.kind = 'host' AND p.target = host(h.ip))
 UNION ALL
 SELECT p.target::inet, p.address, coalesce(p.ports, ''), p.name, p.ports_check_requested_at, p.gone_at, p.id, p.ports_more
  FROM machine_port_names s JOIN machine_port_names p ON p.machine_id = s.machine_id AND p.kind = 'host'
  WHERE s.id = service AND s.kind = 'subnet' AND p.address IS NOT NULL
   AND CASE WHEN p.target ~ '^[0-9.]+$|:' THEN p.target::inet <<= s.target::inet ELSE false END
   AND (NOT in_team OR admin OR machine_management_allowed(actor, p.machine_id) OR viewer_reaches_service(actor, p.id))
   AND (token IS NULL OR api_token_scope_sees_item(token, 'service', p.id))
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
