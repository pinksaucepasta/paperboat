-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A self-hosted installation. installation_settings holds what an admin sets in the admin panel, one row per setting (the settings
-- file of pbh holds the rest, never the same thing); a setting without a row has its default, which the code that reads it knows.
CREATE TABLE paperboat.installation_settings (
 name text PRIMARY KEY CHECK (name ~ '^[a-z][a-z0-9_]{0,63}$'),
 value jsonb NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL
);
-- The machines that run a part of the installation (shared/installation Parts), each with its pbh. Nodes people added themselves are
-- not here (selfhost_installations).
CREATE TABLE paperboat.installation_machines (
 machine_id text PRIMARY KEY,
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
 parts text[] NOT NULL CHECK (cardinality(parts) > 0),
 public_key bytea NOT NULL UNIQUE CHECK (octet_length(public_key) = 32), -- signs every request of its pbh
 address text NOT NULL DEFAULT '',
 version text NOT NULL DEFAULT '',
 joined_at timestamptz NOT NULL DEFAULT now(),
 last_report_at timestamptz,
 report jsonb NOT NULL DEFAULT '{}' -- the last one: disks, memory, certificates, backups
);
-- The one-time code in the line that adds a machine. Only its hash is kept.
CREATE TABLE paperboat.installation_join_codes (
 code_hash bytea PRIMARY KEY CHECK (octet_length(code_hash) = 32),
 parts text[] NOT NULL CHECK (cardinality(parts) > 0),
 created_by text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL,
 machine_id text REFERENCES paperboat.installation_machines(machine_id) ON DELETE CASCADE, -- the machine that used it
 used_at timestamptz
);
CREATE INDEX installation_join_codes_machine ON paperboat.installation_join_codes (machine_id);

-- +goose Down
DROP TABLE paperboat.installation_join_codes;
DROP TABLE paperboat.installation_machines;
DROP TABLE paperboat.installation_settings;
