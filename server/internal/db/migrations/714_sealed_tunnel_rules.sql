-- +goose Up
-- A tunnel rule can set a header to a key, so a route's rules are stored encrypted (internal/db sealed.go):
-- rewrite_rules stays '{}' in new rows. `migrate` seals the older rows after the deploy; the next release drops it.
SET lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843); -- tunnel_routes triggers lock shared 443 names
ALTER TABLE paperboat.tunnel_routes ADD COLUMN sealed_rules bytea,
    ADD CONSTRAINT tunnel_routes_sealed_rules_check
    CHECK (sealed_rules IS NULL OR (protocol = 'http' AND octet_length(sealed_rules) <= 16384)) NOT VALID;

-- +goose Down
SET lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.tunnel_routes DROP COLUMN sealed_rules;
