-- +goose Up
-- kind says how an endpoint reaches the edges: 'tunnel' with the edge's configuration, 'lease' with the quick admission
-- pull that previews used ('preview' until their tables go).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.endpoints
 DROP CONSTRAINT endpoints_kind_check,
 DROP CONSTRAINT endpoints_check,
 DROP CONSTRAINT endpoints_tunnel_kind,
 DROP CONSTRAINT endpoints_tunnel_id_key,
 ADD CONSTRAINT endpoints_kind_check CHECK (kind IN ('preview', 'tunnel', 'lease')) NOT VALID,
 ADD CONSTRAINT endpoints_lifetime_kind CHECK ((kind IN ('preview', 'lease')) = (lifetime = 'lease')) NOT VALID,
 ADD CONSTRAINT endpoints_tunnel_kind CHECK ((kind IN ('tunnel', 'lease')) = (tunnel_id IS NOT NULL)) NOT VALID;

-- +goose Down
-- Forward only.
SELECT 1;
