-- +goose Up
-- Every signed request records its nonce for at most a minute, and each one went into the WAL and from there into four
-- weeks of backups: half of the WAL of 10,000 machines at rest. An unlogged table keeps the same rows and the same
-- uniqueness. A crash of the database empties it, so a proof used in the minute before one could be used once more.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.proof_nonces SET UNLOGGED;

-- +goose Down
-- Forward only.
