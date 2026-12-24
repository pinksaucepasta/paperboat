-- +goose Up
-- Two columns get names that fit every tunnel. The previous server writes the old ones until it is replaced, so a trigger
-- keeps both the same; the old columns and the triggers go after the deploy.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.runtime_carrier_attachments ADD COLUMN lease_session_id text;
ALTER TABLE paperboat.browser_access_transactions ADD COLUMN owner_fingerprint text;
ALTER TABLE paperboat.browser_access_sessions ADD COLUMN owner_fingerprint text;
-- +goose StatementBegin
CREATE FUNCTION paperboat.carry_lease_session_id() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.lease_session_id := coalesce(NEW.lease_session_id, NEW.preview_session_id);
    ELSIF NEW.preview_session_id IS DISTINCT FROM OLD.preview_session_id OR NEW.lease_session_id IS NULL THEN
        NEW.lease_session_id := NEW.preview_session_id;
    END IF;
    NEW.preview_session_id := NEW.lease_session_id;
    RETURN NEW;
END;
$$;
CREATE FUNCTION paperboat.carry_owner_fingerprint() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.owner_fingerprint := coalesce(NEW.owner_fingerprint, NEW.preview_owner_session_id);
    ELSIF NEW.preview_owner_session_id IS DISTINCT FROM OLD.preview_owner_session_id OR NEW.owner_fingerprint IS NULL THEN
        NEW.owner_fingerprint := NEW.preview_owner_session_id;
    END IF;
    NEW.preview_owner_session_id := NEW.owner_fingerprint;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER carry_lease_session_id BEFORE INSERT OR UPDATE ON paperboat.runtime_carrier_attachments
    FOR EACH ROW EXECUTE FUNCTION paperboat.carry_lease_session_id();
CREATE TRIGGER carry_owner_fingerprint BEFORE INSERT OR UPDATE ON paperboat.browser_access_transactions
    FOR EACH ROW EXECUTE FUNCTION paperboat.carry_owner_fingerprint();
CREATE TRIGGER carry_owner_fingerprint BEFORE INSERT OR UPDATE ON paperboat.browser_access_sessions
    FOR EACH ROW EXECUTE FUNCTION paperboat.carry_owner_fingerprint();

-- +goose Down
-- Forward only.
SELECT 1;
