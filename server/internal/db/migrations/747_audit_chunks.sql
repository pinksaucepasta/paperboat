-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- One audit event took about 1.9 KB: 0.85 KB of row and 1.1 KB in eleven indexes. Events past audit.PackAfter now sit
-- compressed in audit_chunks, up to audit.ChunkEvents of one workspace in one row (audit/chunk.go has the format), and
-- the indexes left on audit_events are the ones a query needs. Every statement can run again after a lock timeout.
CREATE TABLE IF NOT EXISTS paperboat.audit_chunks (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id text NOT NULL, -- audit_events.activity_workspace_id; '' for events of no workspace
  first_sequence bigint NOT NULL,
  last_sequence bigint NOT NULL,
  first_at timestamptz NOT NULL,
  last_at timestamptz NOT NULL,
  event_count integer NOT NULL,
  terms integer[] NOT NULL, -- audit.Term of every actor, machine, resource, type and result in it
  events bytea NOT NULL,
  CHECK (first_sequence <= last_sequence AND first_at <= last_at AND event_count > 0)
);
ALTER TABLE paperboat.audit_chunks ALTER COLUMN events SET STORAGE EXTERNAL; -- compressed already
CREATE UNIQUE INDEX IF NOT EXISTS audit_chunks_workspace ON paperboat.audit_chunks (workspace_id, last_sequence);
CREATE INDEX IF NOT EXISTS audit_chunks_sequence ON paperboat.audit_chunks (last_sequence);
CREATE INDEX IF NOT EXISTS audit_chunks_terms ON paperboat.audit_chunks USING gin (terms);
CREATE INDEX IF NOT EXISTS audit_chunks_expiry ON paperboat.audit_chunks (first_at);
CREATE INDEX IF NOT EXISTS audit_chunks_personal_expiry ON paperboat.audit_chunks (first_at) WHERE workspace_id LIKE 'personal:%';

-- Migration 167's guard with one more exception: a row goes once a chunk of its workspace holds its sequence.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.reject_audit_event_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF TG_OP = 'DELETE' AND current_setting('paperboat.audit_prune', true) = 'on'
     AND OLD.created_at < now() - interval '30 days' THEN
    RETURN OLD;
  END IF;
  IF TG_OP = 'DELETE' AND current_setting('paperboat.audit_pack', true) = 'on'
     AND EXISTS(SELECT 1 FROM paperboat.audit_chunks c WHERE c.workspace_id = coalesce(OLD.activity_workspace_id, '')
      AND c.last_sequence >= OLD.cursor_sequence AND c.first_sequence <= OLD.cursor_sequence) THEN
    RETURN OLD;
  END IF;
  -- Automatic events no server writes any more (config syncs, a host's preview renewals, migration 167) may be
  -- deleted at any age, only under their own setting and only these types.
  IF TG_OP = 'DELETE' AND current_setting('paperboat.audit_drop_automatic', true) = 'on'
     AND (OLD.event_type IN ('config.credential_issued', 'config.repository_access_issued', 'config.status_recorded')
       OR (OLD.event_type = 'preview.lease_renewed' AND OLD.actor_type <> 'user')) THEN
    RETURN OLD;
  END IF;
  IF TG_OP = 'UPDATE' AND current_setting('paperboat.audit_anonymize', true) = 'on'
     AND NEW.actor_user_id IS NULL AND NEW.actor_email IS NULL AND NEW.actor_id IS NULL
     AND (to_jsonb(NEW) - ARRAY['actor_type', 'actor_user_id', 'actor_email', 'actor_id', 'account_id'])
       = (to_jsonb(OLD) - ARRAY['actor_type', 'actor_user_id', 'actor_email', 'actor_id', 'account_id']) THEN
    RETURN NEW;
  END IF;
  RAISE EXCEPTION 'audit events are append-only within retention' USING ERRCODE = '55000';
END;
$$;

-- The same for chunks: the prune job drops expired ones and trims the expired events off one, account deletion clears the
-- actor of events, which changes neither their number nor their range.
CREATE OR REPLACE FUNCTION paperboat.reject_audit_chunk_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF TG_OP = 'DELETE' AND current_setting('paperboat.audit_prune', true) = 'on'
     AND OLD.last_at < now() - interval '30 days' THEN
    RETURN OLD;
  END IF;
  IF TG_OP = 'UPDATE' AND NEW.workspace_id = OLD.workspace_id THEN
    IF current_setting('paperboat.audit_prune', true) = 'on' AND NEW.event_count < OLD.event_count
       AND OLD.first_at < now() - interval '30 days' AND NEW.first_at > OLD.first_at AND NEW.last_at = OLD.last_at THEN
      RETURN NEW;
    END IF;
    IF current_setting('paperboat.audit_anonymize', true) = 'on'
       AND (NEW.event_count, NEW.first_sequence, NEW.last_sequence, NEW.first_at, NEW.last_at)
         = (OLD.event_count, OLD.first_sequence, OLD.last_sequence, OLD.first_at, OLD.last_at) THEN
      RETURN NEW;
    END IF;
  END IF;
  RAISE EXCEPTION 'audit events are append-only within retention' USING ERRCODE = '55000';
END;
$$;
-- +goose StatementEnd
CREATE OR REPLACE TRIGGER audit_chunks_append_only BEFORE DELETE OR UPDATE ON paperboat.audit_chunks
 FOR EACH ROW EXECUTE FUNCTION paperboat.reject_audit_chunk_mutation();

-- One unique index with the same columns replaces the arbiter of ON CONFLICT (it matches by the set of columns, in any
-- order), the offline upload's lookup of known keys and the lookup by resource.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_resource_key;
CREATE UNIQUE INDEX CONCURRENTLY audit_events_resource_key ON paperboat.audit_events (resource_id, resource_type, idempotency_key, event_type);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_idempotency_scope;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_resource_dedup;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.idx_audit_events_resource;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_team_activity_cursor;
-- A tunnel's or preview's events are found by the resource; no query needs the account alone.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_account_cursor;
-- Rows are at most two weeks old, so the prune steps need no index of their own and no id to break ties.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_created_at;
CREATE INDEX CONCURRENTLY audit_events_created_at ON paperboat.audit_events (created_at);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_created;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_personal_created;
-- Without these the planner takes a person or an action for rare, and sorts all of a workspace's rows for one page.
CREATE STATISTICS IF NOT EXISTS paperboat.audit_events_actor_email ON (lower(actor_email)) FROM paperboat.audit_events;
CREATE STATISTICS IF NOT EXISTS paperboat.audit_events_type_prefix ON (event_type || '.') FROM paperboat.audit_events;
ANALYZE paperboat.audit_events;
-- Nothing looks an event up by its random id: the sequence, unique already, becomes the primary key.
-- +goose StatementBegin
DO $$
BEGIN
  IF to_regclass('paperboat.audit_events_cursor_sequence') IS NOT NULL THEN
    ALTER TABLE paperboat.audit_events DROP CONSTRAINT audit_events_pkey,
      ADD CONSTRAINT audit_events_pkey PRIMARY KEY USING INDEX audit_events_cursor_sequence;
  END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
