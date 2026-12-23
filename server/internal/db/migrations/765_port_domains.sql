-- +goose Up
-- port_only: a hostname that names a TCP or UDP tunnel's address (host:port). The edge serves those by port alone, so
-- such a name may also be a web tunnel's or another port's in the same workspace (766 and 767).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.tunnel_domains ADD COLUMN port_only boolean DEFAULT false NOT NULL;

-- +goose Down
-- Forward only.
SELECT 1;
