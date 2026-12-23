-- +goose Up
SET lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);

-- A port 443 name can only come to conflict when it is added. A preview adds its name when it is created
-- (check_inserted_preview_443_names); a renewal, a ready report or its end adds none, yet each of them took the
-- product-wide names lock and compared every name with every other. Only a new endpoint, or a preview made active
-- again (nothing does that today), is checked from here on.
DROP TRIGGER shared_443_lock ON paperboat.preview_leases;
CREATE TRIGGER shared_443_lock BEFORE INSERT OR UPDATE OF endpoint ON paperboat.preview_leases
 FOR EACH STATEMENT EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
DROP TRIGGER shared_443_check ON paperboat.preview_leases;
CREATE TRIGGER shared_443_check AFTER UPDATE OF endpoint ON paperboat.preview_leases
 FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_active_again_1_lock AFTER UPDATE ON paperboat.preview_leases FOR EACH ROW
 WHEN (OLD.terminal_state <> 'active' AND NEW.terminal_state = 'active')
 EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER shared_443_active_again_2_check AFTER UPDATE ON paperboat.preview_leases FOR EACH ROW
 WHEN (OLD.terminal_state <> 'active' AND NEW.terminal_state = 'active')
 EXECUTE FUNCTION paperboat.check_shared_443_names_v1();

-- The same rule as before, written as an equality so the names are hashed instead of compared pair by pair: a
-- passthrough name conflicts with the same terminated name and with the terminated wildcard above it.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.check_shared_443_names_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM shared_443_names_v1 a
    CROSS JOIN LATERAL unnest(ARRAY[a.hostname, '*.'||substring(a.hostname FROM position('.' IN a.hostname)+1)]) AS taken(hostname)
    JOIN shared_443_names_v1 b ON b.hostname = taken.hostname AND NOT b.passthrough
    WHERE a.passthrough
  ) THEN
    RAISE EXCEPTION 'hostname is already published in the other TLS mode on port 443; delete the conflicting route or domain, or choose another hostname'
      USING ERRCODE='23505',CONSTRAINT='shared_443_hostname_mode_conflict';
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose Down
SET lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
DROP TRIGGER shared_443_active_again_2_check ON paperboat.preview_leases;
DROP TRIGGER shared_443_active_again_1_lock ON paperboat.preview_leases;
DROP TRIGGER shared_443_check ON paperboat.preview_leases;
CREATE TRIGGER shared_443_check AFTER DELETE OR UPDATE OF endpoint, terminal_state ON paperboat.preview_leases
 FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
DROP TRIGGER shared_443_lock ON paperboat.preview_leases;
CREATE TRIGGER shared_443_lock BEFORE INSERT OR DELETE OR UPDATE OF endpoint, terminal_state ON paperboat.preview_leases
 FOR EACH STATEMENT EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.check_shared_443_names_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM shared_443_names_v1 a JOIN shared_443_names_v1 b ON a.passthrough AND NOT b.passthrough
    WHERE a.hostname=b.hostname OR
      (b.hostname LIKE '*.%' AND substring(a.hostname FROM position('.' IN a.hostname)+1)=substring(b.hostname FROM 3))
  ) THEN
    RAISE EXCEPTION 'hostname is already published in the other TLS mode on port 443; delete the conflicting route or domain, or choose another hostname'
      USING ERRCODE='23505',CONSTRAINT='shared_443_hostname_mode_conflict';
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
