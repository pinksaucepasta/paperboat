-- +goose Up
-- A workspace domain is for tunnels (public, through our edges) or for private access: names that only the workspace's own
-- computers and phones answer (homelab.example.com). A private one never carries a public name or certificate.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.workspace_domains
    ADD COLUMN purpose text NOT NULL DEFAULT 'tunnels',
    -- Public DNS sends the private names to a computer's own Paperboat (the worker's last definite answer).
    ADD COLUMN private_ready boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT workspace_domains_purpose CHECK (purpose IN ('tunnels', 'private')) NOT VALID,
    ADD CONSTRAINT workspace_domains_private_no_certificate CHECK (purpose = 'tunnels' OR certificate_ciphertext IS NULL) NOT VALID;

-- The workspace's private domain, for its computers and phones: from its first verification until the check has failed for good
-- (the worker clears verified_at then).
-- +goose StatementBegin
CREATE FUNCTION paperboat.workspace_private_domain(wanted_reference text) RETURNS TABLE(hostname text, ready boolean) LANGUAGE sql STABLE AS $$
 SELECT d.hostname, d.private_ready FROM paperboat.workspace_domains d
 WHERE d.challenge_reference=wanted_reference AND d.purpose='private' AND d.verified_at IS NOT NULL;
$$;
-- +goose StatementEnd

-- Its members' computers and phones read their workspaces again when what the function above answers may have changed.
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_private_domain() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    d paperboat.workspace_domains := CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
BEGIN
    IF d.owner_team_id IS NULL THEN
        PERFORM paperboat.publish_account_topic(ARRAY[d.account_id], 'machine_access');
    ELSE
        PERFORM paperboat.publish_team_topics(ARRAY[d.owner_team_id], ARRAY['machine_access']);
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER publish_private_domain_change AFTER UPDATE ON paperboat.workspace_domains FOR EACH ROW
    WHEN (NEW.purpose = 'private' AND (OLD.verified_at, OLD.private_ready) IS DISTINCT FROM (NEW.verified_at, NEW.private_ready))
    EXECUTE FUNCTION paperboat.publish_private_domain();
CREATE TRIGGER publish_private_domain_removal AFTER DELETE ON paperboat.workspace_domains FOR EACH ROW
    WHEN (OLD.purpose = 'private' AND OLD.verified_at IS NOT NULL)
    EXECUTE FUNCTION paperboat.publish_private_domain();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER publish_private_domain_removal ON paperboat.workspace_domains;
DROP TRIGGER publish_private_domain_change ON paperboat.workspace_domains;
DROP FUNCTION paperboat.publish_private_domain();
DROP FUNCTION paperboat.workspace_private_domain(text);
ALTER TABLE paperboat.workspace_domains DROP COLUMN purpose, DROP COLUMN private_ready;
