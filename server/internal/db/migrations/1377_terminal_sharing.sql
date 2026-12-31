-- +goose Up
-- The policy file's terminal_sharing, beside allow_private_access: SQL decides every join of a shared terminal.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.workspace_policies ADD COLUMN terminal_sharing text NOT NULL DEFAULT 'anyone';

-- +goose Down
-- Forward only (zero users).
SELECT 1;
