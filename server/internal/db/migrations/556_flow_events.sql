-- +goose Up
-- small-table: the table is created in this migration, so it is empty while its indexes are built.
-- Network flow log (L11 B4): one row per native stream a host admitted or refused, plus one row per policy refusal
-- the server decided. Insert-heavy like audit_events (475), so it gets the same autovacuum tuning from the start.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.flow_events (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  flow_key text NOT NULL UNIQUE CHECK (length(flow_key) BETWEEN 1 AND 200),
  workspace_id text NOT NULL CHECK (length(workspace_id) BETWEEN 1 AND 128),
  dst_machine_id text NOT NULL CHECK (length(dst_machine_id) BETWEEN 1 AND 128),
  dst_machine_name text NOT NULL DEFAULT '' CHECK (length(dst_machine_name) <= 256),
  src_account_id text CHECK (length(src_account_id) <= 128),
  src_email text CHECK (length(src_email) <= 320),
  src_machine_id text CHECK (length(src_machine_id) <= 128),
  src_machine_name text CHECK (length(src_machine_name) <= 256),
  access_session_id text CHECK (length(access_session_id) <= 128),
  consumer text NOT NULL CHECK (consumer IN ('terminal','exec','ssh','file_transfer','private_tcp','private_http','inspector','recording','config_compare','unknown')),
  target text CHECK (length(target) <= 256),
  path_mode text NOT NULL CHECK (path_mode IN ('direct','relay','edge','unknown','server')),
  node_id text CHECK (length(node_id) <= 128),
  started_at timestamptz NOT NULL,
  last_seen timestamptz NOT NULL,
  ended_at timestamptz,
  close_reason text CHECK (close_reason IN ('closed','revoked','host_restarted')),
  bytes_up bigint NOT NULL DEFAULT 0 CHECK (bytes_up >= 0),
  bytes_down bigint NOT NULL DEFAULT 0 CHECK (bytes_down >= 0),
  outcome text NOT NULL CHECK (outcome IN ('allowed','denied')),
  reason text CHECK (reason IN ('header_invalid','deadline_passed','credential','scope','unavailable','login_not_allowed','revoked','policy','machine_not_in_workspace','team_sso_required')),
  count integer NOT NULL DEFAULT 1 CHECK (count >= 1),
  final_sequence bigint,
  finalized_at timestamptz,
  CHECK ((final_sequence IS NULL) = (finalized_at IS NULL)),
  CHECK ((outcome = 'denied') = (reason IS NOT NULL)),
  CHECK (ended_at IS NULL OR ended_at >= started_at)
) WITH (fillfactor = 90, autovacuum_vacuum_insert_scale_factor = 0.02, autovacuum_analyze_scale_factor = 0.02, autovacuum_vacuum_scale_factor = 0.05);
CREATE SEQUENCE paperboat.flow_events_final_sequence;
CREATE INDEX flow_events_workspace ON paperboat.flow_events (workspace_id, started_at DESC, id);
CREATE INDEX flow_events_machine ON paperboat.flow_events (workspace_id, dst_machine_id, started_at DESC, id);
CREATE INDEX flow_events_final ON paperboat.flow_events (workspace_id, final_sequence) WHERE final_sequence IS NOT NULL;
CREATE INDEX flow_events_expiry ON paperboat.flow_events ((coalesce(ended_at, last_seen)));
-- Prune's personal steps (as audit_events_personal_created), the per-machine open-row cap, account erasure.
CREATE INDEX flow_events_personal_expiry ON paperboat.flow_events ((coalesce(ended_at, last_seen))) WHERE workspace_id LIKE 'personal:%';
CREATE INDEX flow_events_open ON paperboat.flow_events (dst_machine_id) WHERE final_sequence IS NULL;
CREATE INDEX flow_events_source ON paperboat.flow_events (src_account_id) WHERE src_account_id IS NOT NULL;
-- +goose Down
DROP TABLE paperboat.flow_events;
DROP SEQUENCE paperboat.flow_events_final_sequence;
