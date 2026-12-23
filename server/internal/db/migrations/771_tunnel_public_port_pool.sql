-- +goose Up
-- The pool of Paperboat's edges a tunnel's public port numbers are unique in. A tunnel keeps it for life, because its host
-- name does; the server chooses it for a new tunnel, so a second pool ('paperboat-2', for names with their own address on
-- every edge) needs no change to existing rows. Every name starts with 'paperboat-' (hosthealth watches how full each is).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.tunnels ADD COLUMN public_port_pool text NOT NULL DEFAULT 'paperboat-1';

-- +goose Down
-- Forward only (zero users).
SELECT 1;
