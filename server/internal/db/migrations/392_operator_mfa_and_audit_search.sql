-- +goose NO TRANSACTION
-- +goose Up
-- Operator second factor and the admin audit search. The TOTP secret is encrypted; a row without confirmed_at grants
-- nothing; last_used_step makes a code usable once. Recovery codes are single-use SHA-256 hashes. A session from the
-- password step is pending until the second factor is proven and is refused outside the MFA routes. The indexes keep
-- each audit search page off a full scan.
SET lock_timeout = '5s';

CREATE TABLE paperboat.operator_totp (
    operator_id text PRIMARY KEY REFERENCES paperboat.operator_accounts(id) ON DELETE CASCADE,
    secret_cipher bytea NOT NULL,
    confirmed_at timestamptz,
    last_used_step bigint NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE paperboat.operator_recovery_codes (
    operator_id text NOT NULL REFERENCES paperboat.operator_accounts(id) ON DELETE CASCADE,
    code_hash bytea NOT NULL CHECK (octet_length(code_hash) = 32),
    used_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (operator_id, code_hash)
);

ALTER TABLE paperboat.operator_sessions ADD COLUMN mfa_pending boolean NOT NULL DEFAULT false;

DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_actor_cursor;
CREATE INDEX CONCURRENTLY audit_events_actor_cursor ON paperboat.audit_events (actor_user_id, cursor_sequence DESC) WHERE actor_user_id IS NOT NULL;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_type_cursor;
CREATE INDEX CONCURRENTLY audit_events_type_cursor ON paperboat.audit_events (event_type, cursor_sequence DESC);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_actor_cursor;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_type_cursor;
ALTER TABLE paperboat.operator_sessions DROP COLUMN mfa_pending;
DROP TABLE paperboat.operator_recovery_codes;
DROP TABLE paperboat.operator_totp;
