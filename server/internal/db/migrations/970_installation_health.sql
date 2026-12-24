-- +goose Up
SET LOCAL lock_timeout = '5s';
-- When the machine signed its last stored report: an older one, or the same one sent again, does not replace it.
ALTER TABLE paperboat.installation_machines ADD COLUMN report_signed_at timestamptz;
-- What is wrong with this installation, one row per problem, open until ended_at; ended ones are removed after a week.
CREATE TABLE paperboat.installation_problems (
 problem_id text PRIMARY KEY,
 key text NOT NULL,
 source text NOT NULL,
 title text NOT NULL,
 detail text NOT NULL,
 level text NOT NULL CHECK (level IN ('now','today','later')),
 since timestamptz NOT NULL,
 ended_at timestamptz,
 shown boolean NOT NULL,
 mailed smallint NOT NULL DEFAULT 0 CHECK (mailed BETWEEN 0 AND 2),
 muted_until timestamptz
);
CREATE UNIQUE INDEX installation_problems_open ON paperboat.installation_problems (key) WHERE ended_at IS NULL;
CREATE INDEX installation_problems_ended ON paperboat.installation_problems (ended_at) WHERE ended_at IS NOT NULL;
-- What the last check remembers. disks is {"machine:mount": {day: percent}}, elsewhere what pbh does not run.
CREATE TABLE paperboat.installation_health (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
 checked_at timestamptz NOT NULL,
 mailed_now_at timestamptz,
 mailed_morning date,
 disks jsonb NOT NULL DEFAULT '{}',
 elsewhere jsonb NOT NULL DEFAULT '[]'
);

-- +goose Down
DROP TABLE paperboat.installation_health;
DROP TABLE paperboat.installation_problems;
ALTER TABLE paperboat.installation_machines DROP COLUMN report_signed_at;
