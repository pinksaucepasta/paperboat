-- +goose Up
-- Taking a domain off a tunnel gives its name up and can conflict with nothing: see 835.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
DROP TRIGGER shared_443_lock ON paperboat.tunnel_domains;
CREATE TRIGGER shared_443_lock BEFORE INSERT OR UPDATE OF hostname, route_id ON paperboat.tunnel_domains
FOR EACH STATEMENT EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
DROP TRIGGER shared_443_check ON paperboat.tunnel_domains;
CREATE TRIGGER shared_443_check AFTER INSERT OR UPDATE OF hostname, route_id ON paperboat.tunnel_domains
FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_active_again_1_lock AFTER UPDATE ON paperboat.tunnel_domains FOR EACH ROW
WHEN (OLD.deleted_at IS NOT NULL AND NEW.deleted_at IS NULL) EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER shared_443_active_again_2_check AFTER UPDATE ON paperboat.tunnel_domains FOR EACH ROW
WHEN (OLD.deleted_at IS NOT NULL AND NEW.deleted_at IS NULL) EXECUTE FUNCTION paperboat.check_shared_443_names_v1();

-- +goose Down
-- Forward only.
SELECT 1;
