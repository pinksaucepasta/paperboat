-- +goose Up
-- A bug-report bundle is found under every support reference of the failures it carries: the client lists them when it
-- asks to upload, so a reference printed for a client-only failure resolves after `pb bugreport --upload`.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.diagnostic_upload_intents ADD COLUMN failure_references text[] NOT NULL DEFAULT '{}';

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.diagnostic_upload_intents DROP COLUMN failure_references;
