-- +goose Up
SET LOCAL lock_timeout = '5s';
-- What the admin panel's Analytics page counts without PostHog (productusage): that a person used a feature on a UTC day, and in
-- which of its hours (bit 0 is 00:00 to 01:00). No event, address, page or name. seen_at is written only for the last visit to
-- the console. It has no index, so that writing it again stays on the page.
CREATE TABLE paperboat.product_usage_days (
    feature text NOT NULL,
    day date NOT NULL,
    account_id text NOT NULL,
    hours integer NOT NULL,
    seen_at timestamptz NOT NULL,
    PRIMARY KEY (feature, day, account_id)
) WITH (fillfactor=80, autovacuum_vacuum_insert_scale_factor=0.02, autovacuum_analyze_scale_factor=0.02, autovacuum_vacuum_scale_factor=0.05);
CREATE INDEX product_usage_days_account ON paperboat.product_usage_days (account_id, feature, day);
CREATE INDEX product_usage_days_day ON paperboat.product_usage_days (day);

-- How far the audit log is counted: one row.
CREATE TABLE paperboat.product_usage_progress (
    only_row boolean PRIMARY KEY DEFAULT true CHECK (only_row),
    audit_sequence bigint NOT NULL
);
INSERT INTO paperboat.product_usage_progress (audit_sequence) VALUES (0);

-- +goose Down
DROP TABLE paperboat.product_usage_progress;
DROP TABLE paperboat.product_usage_days;
