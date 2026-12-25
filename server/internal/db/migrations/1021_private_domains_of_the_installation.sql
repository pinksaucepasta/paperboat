-- +goose Up
-- A private access domain without an account is the installation's: its admin adds it and every workspace's machines have names
-- under it. One of them may be the default, shown to workspaces without a domain of their own.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.workspace_domains
    ALTER COLUMN account_id DROP NOT NULL,
    ADD COLUMN is_default boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT workspace_domains_owner CHECK (account_id IS NOT NULL
        OR owner_team_id IS NULL AND purpose = 'private' AND challenge_reference = 'installation') NOT VALID,
    ADD CONSTRAINT workspace_domains_default_owner CHECK (NOT is_default OR account_id IS NULL) NOT VALID;

-- shortcut: the installation's reaches every account in one statement; publish in batches when an installation has 100,000 of them
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_private_domain() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    d paperboat.workspace_domains := CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
BEGIN
    IF d.account_id IS NULL THEN
        PERFORM paperboat.publish_account_topic(ARRAY(SELECT id FROM paperboat.users WHERE status = 'active'), 'machine_access');
    ELSIF d.owner_team_id IS NULL THEN
        PERFORM paperboat.publish_account_topic(ARRAY[d.account_id], 'machine_access');
    ELSE
        PERFORM paperboat.publish_team_topics(ARRAY[d.owner_team_id], ARRAY['machine_access']);
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE OR REPLACE TRIGGER publish_private_domain_change AFTER UPDATE ON paperboat.workspace_domains FOR EACH ROW
    WHEN (NEW.purpose = 'private' AND (OLD.verified_at, OLD.private_ready, OLD.is_default) IS DISTINCT FROM (NEW.verified_at, NEW.private_ready, NEW.is_default))
    EXECUTE FUNCTION paperboat.publish_private_domain();

-- +goose Down
-- Forward only.
