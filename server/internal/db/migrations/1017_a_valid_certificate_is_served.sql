-- +goose Up
-- Coordinator decision 2026-12-25: a customer's hostname is served as long as its certificate is valid. One failed
-- renewal set it to renewing and the second to failed, and the edges dropped it weeks before the certificate ended.
-- The one place that says so. No SET clause: PostgreSQL then inlines it into the asking query.
SET LOCAL lock_timeout = '5s';
CREATE FUNCTION paperboat.tunnel_domain_certificate_serves(state text, reference text, expires_at timestamptz)
 RETURNS boolean
 LANGUAGE sql
 STABLE
AS $$ SELECT reference IS NOT NULL AND expires_at > now() AND state IN ('ready','renewing','failed') $$;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
