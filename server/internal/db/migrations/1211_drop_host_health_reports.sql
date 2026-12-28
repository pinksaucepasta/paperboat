-- +goose Up
SET lock_timeout = '5s';
DROP TABLE paperboat.host_health_reports;

-- +goose Down
SET lock_timeout = '5s';
CREATE TABLE paperboat.host_health_reports (
    source text PRIMARY KEY CHECK (source IN ('hosts', 'canary', 'deploy')),
    payload jsonb NOT NULL,
    reported_at timestamp with time zone DEFAULT now() NOT NULL
);
