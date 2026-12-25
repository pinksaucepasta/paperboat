-- +goose Up
-- One link can lead to up to 100 files and folders of a machine's Inbox: their ids (16 characters each), joined by commas.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.tunnel_routes
 DROP CONSTRAINT tunnel_routes_origin_address_check,
 ADD CONSTRAINT tunnel_routes_origin_address_check CHECK (length(trim(both from origin_address)) BETWEEN 1 AND
  CASE WHEN origin_scheme = 'file' THEN 1699 ELSE 512 END) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
