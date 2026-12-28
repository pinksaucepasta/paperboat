-- +goose Up
SET lock_timeout = '5s';
DROP TABLE paperboat.team_config_default_adoptions;

-- +goose Down
SET lock_timeout = '5s';
CREATE TABLE paperboat.team_config_default_adoptions (
    team_id text NOT NULL REFERENCES paperboat.team_config_defaults(team_id) ON DELETE CASCADE,
    account_id text PRIMARY KEY REFERENCES paperboat.users(id) ON DELETE CASCADE,
    default_version bigint NOT NULL CHECK (default_version > 0),
    repository_id text NOT NULL REFERENCES paperboat.control_config_repositories(id) ON DELETE CASCADE,
    adopted_at timestamp with time zone DEFAULT now() NOT NULL
);
