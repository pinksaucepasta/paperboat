-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.endpoints VALIDATE CONSTRAINT endpoints_kind_check, VALIDATE CONSTRAINT endpoints_lifetime_kind, VALIDATE CONSTRAINT endpoints_tunnel_kind;
ALTER TABLE paperboat.tunnel_routes VALIDATE CONSTRAINT tunnel_routes_origin_scheme_check;
ALTER TABLE paperboat.lazy_activations VALIDATE CONSTRAINT lazy_activations_tunnel_id_fkey;

-- +goose Down
-- Forward only.
SELECT 1;
