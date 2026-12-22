-- +goose Up
-- A preview made permanent: the tunnel takes over its address, access, domains and team shares in one transaction, and
-- the preview's lease keeps serving next to it until every edge serves the tunnel's route (then ends_at bounds how long
-- streams already open on the preview may go on). The row stays with the ended lease, so a visitor's sign-in for the
-- preview is still known to belong to the tunnel. policy_generation is what the preview's sessions carry,
-- tunnel_policy_generation the same rules on the tunnel.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.preview_handovers (
    preview_id text PRIMARY KEY REFERENCES paperboat.preview_leases(id) ON DELETE CASCADE,
    tunnel_id text NOT NULL UNIQUE REFERENCES paperboat.tunnels(id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
    policy_generation bigint NOT NULL CHECK (policy_generation > 0),
    tunnel_policy_generation bigint NOT NULL DEFAULT 1 CHECK (tunnel_policy_generation > 0),
    created_xid bigint NOT NULL DEFAULT pg_current_xact_id()::text::bigint,
    created_at timestamptz NOT NULL DEFAULT now(),
    ends_at timestamptz
);

-- The preview keeps the access it had when it was made permanent, so any later change to the tunnel's access, routes or
-- domains ends it at once: nobody may still get in by the old rules. Rows the handover's own transaction writes do not
-- (created_xid is that transaction).
-- +goose StatementBegin
CREATE FUNCTION paperboat.stop_permanent_preview(wanted text) RETURNS void LANGUAGE sql SET search_path TO paperboat, pg_catalog AS $$
 UPDATE preview_leases SET allocation_state='released', edge_state='released', terminal_state='stopped', stopped_at=now()
 WHERE id = wanted AND terminal_state = 'active';
 DELETE FROM preview_domains WHERE preview_id = wanted; -- the tunnel has them
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.end_preview_handover() RETURNS trigger LANGUAGE plpgsql SET search_path TO paperboat, pg_catalog AS $$
DECLARE changed jsonb := CASE WHEN TG_OP = 'DELETE' THEN to_jsonb(OLD) ELSE to_jsonb(NEW) END;
BEGIN
 IF changed ? 'resource_kind' AND changed->>'resource_kind' <> 'tunnel' THEN
  RETURN NULL;
 END IF;
 PERFORM stop_permanent_preview(h.preview_id) FROM preview_handovers h JOIN preview_leases p ON p.id = h.preview_id
 WHERE h.tunnel_id = coalesce(changed->>'tunnel_id', changed->>'resource_id', changed->>'id') AND h.created_xid <> pg_current_xact_id()::text::bigint
  AND p.terminal_state = 'active';
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- A custom domain is live on the preview and on the tunnel it became until the preview's lease ends.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.enforce_preview_tunnel_domain_hostname_claim_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
  candidate text := lower(trim(NEW.hostname));
  conflict_exists boolean;
BEGIN
  IF NEW.deleted_at IS NOT NULL THEN
    RETURN NEW;
  END IF;

  PERFORM pg_advisory_xact_lock(hashtextextended(candidate, 145));

  IF TG_TABLE_NAME = 'preview_domains' THEN
    SELECT EXISTS (
      SELECT 1
      FROM tunnel_domains AS other
      WHERE other.hostname = candidate
        AND (
          other.deleted_at IS NULL
          OR (other.account_id <> NEW.account_id AND other.quarantine_until > now())
        )
      UNION ALL
      SELECT 1
      FROM preview_domains AS other
      WHERE other.id <> NEW.id
        AND other.hostname = candidate
        AND (
          other.deleted_at IS NULL
          OR (other.account_id <> NEW.account_id AND other.quarantine_until > now())
        )
      LIMIT 1
    ) INTO conflict_exists;
  ELSE
    SELECT EXISTS (
      SELECT 1
      FROM preview_domains AS other
      WHERE other.hostname = candidate
        AND (
          other.deleted_at IS NULL
          OR (other.account_id <> NEW.account_id AND other.quarantine_until > now())
        )
        AND NOT EXISTS (SELECT 1 FROM preview_handovers h WHERE h.preview_id = other.preview_id AND h.tunnel_id = NEW.tunnel_id)
      UNION ALL
      SELECT 1
      FROM tunnel_domains AS other
      WHERE other.id <> NEW.id
        AND other.hostname = candidate
        AND (
          other.deleted_at IS NULL
          OR (other.account_id <> NEW.account_id AND other.quarantine_until > now())
        )
      LIMIT 1
    ) INTO conflict_exists;
  END IF;

  IF conflict_exists THEN
    RAISE unique_violation USING
      CONSTRAINT = 'domain_bindings_live_hostname_unique',
      MESSAGE = 'custom domain hostname is already claimed';
  END IF;
  RETURN NEW;
END
$$;
-- +goose StatementEnd

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.enforce_preview_tunnel_domain_hostname_claim_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
  candidate text := lower(trim(NEW.hostname));
  conflict_exists boolean;
BEGIN
  IF NEW.deleted_at IS NOT NULL THEN
    RETURN NEW;
  END IF;

  PERFORM pg_advisory_xact_lock(hashtextextended(candidate, 145));

  IF TG_TABLE_NAME = 'preview_domains' THEN
    SELECT EXISTS (
      SELECT 1
      FROM tunnel_domains AS other
      WHERE other.hostname = candidate
        AND (
          other.deleted_at IS NULL
          OR (other.account_id <> NEW.account_id AND other.quarantine_until > now())
        )
      UNION ALL
      SELECT 1
      FROM preview_domains AS other
      WHERE other.id <> NEW.id
        AND other.hostname = candidate
        AND (
          other.deleted_at IS NULL
          OR (other.account_id <> NEW.account_id AND other.quarantine_until > now())
        )
      LIMIT 1
    ) INTO conflict_exists;
  ELSE
    SELECT EXISTS (
      SELECT 1
      FROM preview_domains AS other
      WHERE other.hostname = candidate
        AND (
          other.deleted_at IS NULL
          OR (other.account_id <> NEW.account_id AND other.quarantine_until > now())
        )
      UNION ALL
      SELECT 1
      FROM tunnel_domains AS other
      WHERE other.id <> NEW.id
        AND other.hostname = candidate
        AND (
          other.deleted_at IS NULL
          OR (other.account_id <> NEW.account_id AND other.quarantine_until > now())
        )
      LIMIT 1
    ) INTO conflict_exists;
  END IF;

  IF conflict_exists THEN
    RAISE unique_violation USING
      CONSTRAINT = 'domain_bindings_live_hostname_unique',
      MESSAGE = 'custom domain hostname is already claimed';
  END IF;
  RETURN NEW;
END
$$;
-- +goose StatementEnd
DROP FUNCTION paperboat.end_preview_handover();
DROP FUNCTION paperboat.stop_permanent_preview(text);
DROP TABLE paperboat.preview_handovers;
