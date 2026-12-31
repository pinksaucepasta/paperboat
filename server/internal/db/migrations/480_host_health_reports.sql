-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The latest host-capacity and health state pushed for the admin panel: one row per source, overwritten by each push.
CREATE TABLE paperboat.host_health_reports (
    source text PRIMARY KEY CHECK (source IN ('hosts', 'canary')),
    payload jsonb NOT NULL,
    reported_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE paperboat.host_health_reports;
