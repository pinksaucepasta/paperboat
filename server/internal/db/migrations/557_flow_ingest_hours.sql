-- +goose Up
-- small-table: the table is created in this migration, so it is empty while its indexes are built.
-- Hourly flow counter (L11 B4): bounds flow_events at Business.FlowRowsPerMachineHour rows per machine and hour (the
-- sum over its workspaces) and keeps the rows not logged (host caps, the server caps) for the Network view's notice,
-- in the workspace the row would have been logged in. One row per machine, workspace and hour; pruned with the
-- longest flow retention.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.flow_ingest_hours (
  machine_id text NOT NULL CHECK (length(machine_id) BETWEEN 1 AND 128),
  workspace_id text NOT NULL CHECK (length(workspace_id) BETWEEN 1 AND 128),
  hour timestamptz NOT NULL,
  rows integer NOT NULL DEFAULT 0 CHECK (rows >= 0),
  dropped bigint NOT NULL DEFAULT 0 CHECK (dropped >= 0),
  PRIMARY KEY (machine_id, hour, workspace_id)
);
CREATE INDEX flow_ingest_hours_hour ON paperboat.flow_ingest_hours (hour);
-- +goose Down
DROP TABLE paperboat.flow_ingest_hours;
