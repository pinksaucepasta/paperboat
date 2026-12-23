-- +goose Up
-- Maintenance mode: at most one row, none until it is first switched on. Every server reads it (internal/maintenance).
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.maintenance (
 id boolean PRIMARY KEY DEFAULT true CHECK (id),
 enabled boolean NOT NULL,
 body text NOT NULL DEFAULT '' CHECK (char_length(body) <= 500),
 expected_end timestamptz,
 since timestamptz NOT NULL DEFAULT now(),
 -- The operator who switched it on, or the machine whose command did.
 operator_id text,
 host text NOT NULL DEFAULT '',
 -- When it last ended: what marks things as gone waits a while after this, and payment messages missed meanwhile are fetched.
 ended_at timestamptz,
 payments_caught_up_at timestamptz
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE paperboat.maintenance;
