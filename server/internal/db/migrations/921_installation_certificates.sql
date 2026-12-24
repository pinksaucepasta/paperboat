-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The certificate of each machine's HTTPS proxy, for exactly the names of the parts it runs. The machine keeps its private key and
-- sends only the signing request, so nothing here is secret.
CREATE TABLE paperboat.installation_certificates (
 machine_id text PRIMARY KEY REFERENCES paperboat.installation_machines(machine_id) ON DELETE CASCADE,
 request bytea NOT NULL CHECK (octet_length(request) <= 8192), -- the signing request, DER
 names text[] NOT NULL, -- of the request, sorted
 certificate_pem text NOT NULL DEFAULT '', -- the chain in use, also while the next one is ordered
 issued_request bytea, -- the request certificate_pem answers
 not_after timestamptz,
 attempts int NOT NULL DEFAULT 0, -- failed orders in a row
 next_attempt_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE paperboat.installation_certificates;
