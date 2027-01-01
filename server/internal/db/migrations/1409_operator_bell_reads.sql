-- +goose Up
SET LOCAL lock_timeout = '5s';
-- What an operator marked as read in the admin panel's bell: a notice (key: its id) or a problem (key: its own, which
-- also a problem of the status service has). since and level say up to what was read: a later start or a more serious
-- level is unread again.
CREATE TABLE paperboat.operator_bell_reads (
    operator_id text NOT NULL REFERENCES paperboat.operator_accounts(id) ON DELETE CASCADE,
    key text NOT NULL CHECK (length(key) BETWEEN 1 AND 512),
    since timestamptz NOT NULL,
    level text NOT NULL CHECK (level IN ('now', 'today', 'later')),
    PRIMARY KEY (operator_id, key)
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE paperboat.operator_bell_reads;
