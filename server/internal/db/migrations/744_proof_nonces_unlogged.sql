-- +goose Up
-- Every signed request records its nonce until its proof expires (about 2 minutes, 2.5 for an edge's certificate
-- request), and each one went into the WAL and from there into four weeks of backups: half of the WAL of 10,000 machines
-- at rest. An unlogged table keeps the same rows and the same uniqueness, but a crash of the database empties it.
SET LOCAL lock_timeout = '5s';
-- One row: the time since when every used nonce is known. A crash empties it together with proof_nonces; the next signed
-- request writes the current time, and proofs signed before it are refused (db.ReserveProofNonce). Nothing is lost yet.
CREATE UNLOGGED TABLE paperboat.proof_nonces_since AS SELECT true AS only_row, '-infinity'::timestamptz AS since;
ALTER TABLE paperboat.proof_nonces_since ADD PRIMARY KEY (only_row);
-- Last, so signed requests wait only while this small table is rewritten.
ALTER TABLE paperboat.proof_nonces SET UNLOGGED;

-- +goose Down
-- Forward only.
