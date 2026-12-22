-- +goose Up
-- small-table: approvals are deleted after a day, and each account has at most a few.
SET LOCAL lock_timeout = '5s';
-- The question the person is asked, with the names of what the call is about as they were when the agent called.
ALTER TABLE paperboat.mcp_approvals ADD COLUMN question text NOT NULL DEFAULT '';

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.mcp_approvals DROP COLUMN question;
