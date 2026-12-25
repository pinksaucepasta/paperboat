-- +goose Up
-- Private access to a machine's web service runs through a temporary tunnel of the machine.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.lazy_activations ADD COLUMN tunnel_id text;
ALTER TABLE paperboat.lazy_activations ADD CONSTRAINT lazy_activations_tunnel_id_fkey
 FOREIGN KEY (tunnel_id) REFERENCES paperboat.tunnels(id) ON DELETE CASCADE NOT VALID;
-- small-table
CREATE INDEX lazy_activations_tunnel ON paperboat.lazy_activations (tunnel_id);

-- +goose Down
-- Forward only.
SELECT 1;
