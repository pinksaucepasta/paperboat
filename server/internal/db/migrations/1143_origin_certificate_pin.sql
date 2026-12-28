-- +goose Up
-- The certificate a route's app shows while nobody vouches for it ("sha256:" and its hash), so that its owner can pin it in place.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.tunnel_route_origin_health ADD COLUMN certificate_pin text;

-- +goose Down
-- Forward only.
