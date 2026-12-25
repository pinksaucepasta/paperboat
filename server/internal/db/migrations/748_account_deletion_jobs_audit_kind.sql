-- +goose Up
SET LOCAL lock_timeout = '5s';
-- audit_chunks: clears a deleted account from the packed audit events, a few chunks at a time (accountdeletion/outbox.go).
-- The new check is added NOT VALID and validated in the next migration.
ALTER TABLE paperboat.account_deletion_jobs
    DROP CONSTRAINT account_deletion_jobs_kind_check,
    ADD CONSTRAINT account_deletion_jobs_kind_check CHECK (kind IN ('workos_user', 'stripe_subscription', 'stripe_cancel_at_period_end', 'confirmation_mail', 'audit_chunks')) NOT VALID;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.account_deletion_jobs
    DROP CONSTRAINT account_deletion_jobs_kind_check,
    ADD CONSTRAINT account_deletion_jobs_kind_check CHECK (kind IN ('workos_user', 'stripe_subscription', 'stripe_cancel_at_period_end', 'confirmation_mail')) NOT VALID;
