-- +goose Up
SET LOCAL lock_timeout = '5s';
-- What a restore on a new machine needs beside the database: the settings file and the secrets of a self-hosted installation, sealed by
-- pbh for the recovery key (helper/internal/database/recovery.go). The server and whoever reads the database cannot open it.
CREATE TABLE paperboat.installation_recovery (
 only_row boolean PRIMARY KEY DEFAULT true CHECK (only_row),
 locked bytea NOT NULL CHECK (octet_length(locked) BETWEEN 64 AND 5242880),
 updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE paperboat.installation_recovery;
