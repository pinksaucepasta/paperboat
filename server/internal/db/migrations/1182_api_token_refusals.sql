-- +goose Up
-- How often a token was refused for one reason since its last activity line (at most one line an hour).
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.api_token_refusals (
  token_id text NOT NULL REFERENCES paperboat.api_tokens(id) ON DELETE CASCADE,
  reason text NOT NULL CHECK (char_length(reason) BETWEEN 1 AND 64),
  said_at timestamptz NOT NULL,
  waiting bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (token_id, reason)
);
