-- +goose Up
-- Data only. These rows live minutes to days, so the tables are small; a row written meanwhile has both values (845).
SET LOCAL lock_timeout = '5s';
UPDATE paperboat.runtime_carrier_attachments SET lease_session_id=preview_session_id WHERE lease_session_id IS NULL;
UPDATE paperboat.browser_access_transactions SET owner_fingerprint=preview_owner_session_id WHERE preview_owner_session_id IS NOT NULL AND owner_fingerprint IS NULL;
UPDATE paperboat.browser_access_sessions SET owner_fingerprint=preview_owner_session_id WHERE preview_owner_session_id IS NOT NULL AND owner_fingerprint IS NULL;

-- +goose Down
-- Forward only.
SELECT 1;
