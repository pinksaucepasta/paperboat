-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A person's own S3-compatible bucket, on a server without plans: team_buckets for a personal workspace.
CREATE TABLE paperboat.personal_buckets (
    account_id text PRIMARY KEY REFERENCES paperboat.users(id) ON DELETE CASCADE,
    endpoint text NOT NULL CHECK (char_length(endpoint) BETWEEN 8 AND 512),
    region text NOT NULL CHECK (char_length(region) BETWEEN 1 AND 32),
    bucket text NOT NULL CHECK (char_length(bucket) BETWEEN 3 AND 63),
    prefix text NOT NULL DEFAULT '' CHECK (char_length(prefix) <= 128),
    path_style boolean NOT NULL DEFAULT false,
    access_key_id text NOT NULL CHECK (char_length(access_key_id) BETWEEN 1 AND 128),
    secret bytea NOT NULL,
    checked_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    use_files boolean NOT NULL DEFAULT false
);

-- +goose Down
DROP TABLE paperboat.personal_buckets;
