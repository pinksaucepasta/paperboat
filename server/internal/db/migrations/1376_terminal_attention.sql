-- +goose Up
-- That a terminal needs its owner ('needs_you') or finished long work ('done'), and since when the owner is told: the
-- machine says only that, the words stay on it. A phone whose person wants no such notices is not woken for them.
-- Constant defaults change only the catalogue.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_terminal_sessions ADD COLUMN attention text NOT NULL DEFAULT '', ADD COLUMN attention_at timestamptz;
ALTER TABLE paperboat.phones ADD COLUMN terminal_notices boolean NOT NULL DEFAULT true;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
