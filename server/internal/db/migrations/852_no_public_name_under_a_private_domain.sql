-- +goose Up
-- A tunnel or preview name is served, routed and certified through its workspace domain. One for private access can never be that
-- domain, and a domain never changes its purpose, so no private name reaches an edge whatever the code above asks for.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
-- +goose StatementBegin
CREATE FUNCTION paperboat.refuse_private_domain_binding() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM paperboat.workspace_domains WHERE id = NEW.workspace_domain_id AND purpose = 'private') THEN
        RAISE EXCEPTION 'a tunnel or preview name cannot use a private domain' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.refuse_domain_purpose_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'a workspace domain keeps its purpose' USING ERRCODE = 'check_violation';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER refuse_private_domain BEFORE INSERT OR UPDATE OF workspace_domain_id ON paperboat.tunnel_domains
    FOR EACH ROW EXECUTE FUNCTION paperboat.refuse_private_domain_binding();
CREATE TRIGGER refuse_private_domain BEFORE INSERT OR UPDATE OF workspace_domain_id ON paperboat.preview_domains
    FOR EACH ROW EXECUTE FUNCTION paperboat.refuse_private_domain_binding();
CREATE TRIGGER refuse_purpose_change BEFORE UPDATE OF purpose ON paperboat.workspace_domains
    FOR EACH ROW WHEN (OLD.purpose IS DISTINCT FROM NEW.purpose) EXECUTE FUNCTION paperboat.refuse_domain_purpose_change();

-- +goose Down
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
DROP TRIGGER refuse_purpose_change ON paperboat.workspace_domains;
DROP TRIGGER refuse_private_domain ON paperboat.preview_domains;
DROP TRIGGER refuse_private_domain ON paperboat.tunnel_domains;
DROP FUNCTION paperboat.refuse_domain_purpose_change();
DROP FUNCTION paperboat.refuse_private_domain_binding();
