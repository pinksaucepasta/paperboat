-- +goose Up
-- A stored request's manifest key sealed to one account's vault sharing key (console file names after unlock). New and
-- empty: the foreign key is created with the table. Rows go with their request (ON DELETE CASCADE).
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.team_inbox_manifest_grants (
 request_id text NOT NULL REFERENCES paperboat.team_inbox_requests(request_id) ON DELETE CASCADE,
 account_id text NOT NULL,
 sharing_public bytea NOT NULL CHECK (length(sharing_public) = 32),
 sealed bytea NOT NULL CHECK (length(sealed) BETWEEN 1 AND 2048),
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (request_id, account_id)
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE paperboat.team_inbox_manifest_grants;
