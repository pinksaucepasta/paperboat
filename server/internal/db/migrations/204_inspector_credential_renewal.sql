-- +goose Up
-- An open console inspector channel renews its credential instead of being re-admitted. Each term stays short: at most
-- 5 minutes after issue or renewal, and a renewal re-resolves the holder's authority.
ALTER TABLE paperboat.inspector_credentials ADD COLUMN renewed_at timestamp with time zone;
ALTER TABLE paperboat.inspector_credentials DROP CONSTRAINT inspector_credentials_check;
ALTER TABLE paperboat.inspector_credentials ADD CONSTRAINT inspector_credentials_check
    CHECK (expires_at > issued_at AND expires_at <= coalesce(renewed_at, issued_at) + interval '5 minutes');
