-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Every DNS record this server made. A record at the DNS company that is not here belongs to somebody else and is never changed or
-- deleted. The row is written before the record: a server that stops in between leaves a row too many, never a record nobody knows.
CREATE TABLE paperboat.dns_records (
 id text PRIMARY KEY,
 zone text NOT NULL,
 name text NOT NULL,
 type text NOT NULL CHECK (type IN ('A','AAAA','CNAME','TXT')),
 value text NOT NULL,
 owner_id text NOT NULL,
 generation bigint NOT NULL CHECK (generation > 0),
 created_at timestamptz NOT NULL DEFAULT now(),
 added_at timestamptz, -- when the company confirmed it; without it the record is never deleted
 kept_at timestamptz, -- when it was not deleted, because the name also has records of somebody else
 UNIQUE (name, type, value)
);
CREATE INDEX dns_records_owner ON paperboat.dns_records (owner_id, created_at);

-- +goose Down
DROP TABLE paperboat.dns_records;
