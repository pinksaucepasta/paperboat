-- +goose Up
-- 660's function, except that a port_only name does not claim the hostname from its own workspace: the same verified
-- workspace domain may use it for a web tunnel and for ports. Any other workspace is refused as before.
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
        AND NOT (other.port_only AND other.workspace_domain_id IS NOT DISTINCT FROM NEW.workspace_domain_id)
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
        AND NOT (NEW.port_only AND other.workspace_domain_id IS NOT DISTINCT FROM NEW.workspace_domain_id)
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
        AND NOT ((NEW.port_only OR other.port_only) AND other.workspace_domain_id IS NOT DISTINCT FROM NEW.workspace_domain_id)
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
-- Forward only.
SELECT 1;
