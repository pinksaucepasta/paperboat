-- +goose Up
-- A custom domain was removed from the tunnel (660).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
CREATE TRIGGER tunnel_domain_ends_preview_handover AFTER UPDATE OF deleted_at ON paperboat.tunnel_domains
    FOR EACH ROW WHEN (OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL)
    EXECUTE FUNCTION paperboat.end_preview_handover();

-- +goose Down
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
DROP TRIGGER tunnel_domain_ends_preview_handover ON paperboat.tunnel_domains;
