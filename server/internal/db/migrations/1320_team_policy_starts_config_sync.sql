-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Config sync a team's policy starts (config_sync "sync"): for a member's own machine what its owner answered each
-- team, and for every machine when to try again and why the last start failed. The rule itself lives only in the policy file.
CREATE TABLE paperboat.team_config_syncs (
    machine_id text NOT NULL REFERENCES paperboat.user_machines(id) ON DELETE CASCADE,
    team_id text NOT NULL REFERENCES paperboat.teams(team_id) ON DELETE CASCADE,
    -- Who answered and for which repository and branch: another owner, repository or branch is asked again.
    owner_account text REFERENCES paperboat.users(id) ON DELETE CASCADE,
    repository_id text REFERENCES paperboat.control_config_repositories(id) ON DELETE CASCADE,
    accepted boolean,
    answered_at timestamp with time zone,
    failure text NOT NULL DEFAULT '' CHECK (length(failure) <= 500),
    next_attempt_at timestamp with time zone NOT NULL DEFAULT now(),
    PRIMARY KEY (machine_id, team_id),
    CHECK ((accepted IS NULL) = (answered_at IS NULL)),
    CHECK (accepted IS NULL OR owner_account IS NOT NULL AND repository_id IS NOT NULL)
);
CREATE INDEX team_config_syncs_team ON paperboat.team_config_syncs (team_id);
CREATE INDEX team_config_syncs_owner ON paperboat.team_config_syncs (owner_account) WHERE owner_account IS NOT NULL;
CREATE INDEX team_config_syncs_repository ON paperboat.team_config_syncs (repository_id) WHERE repository_id IS NOT NULL;

-- A machine that leaves the team takes its owner's answer with it: shared again, it is asked again.
-- +goose StatementBegin
CREATE FUNCTION paperboat.end_team_config_sync() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 DELETE FROM paperboat.team_config_syncs WHERE machine_id = NEW.resource_id AND team_id = NEW.team_id;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER end_team_config_sync AFTER UPDATE OF active ON paperboat.team_resource_bindings
    FOR EACH ROW WHEN (NEW.resource_kind = 'machine' AND NOT NEW.active) EXECUTE FUNCTION paperboat.end_team_config_sync();

-- Whether a team's repository may reach the machine now. A machine the team owns is the team's: who added it, and whether
-- they are still a member, does not matter.
-- +goose StatementBegin
CREATE FUNCTION paperboat.config_sync_bound(account text, team text, machine text) RETURNS boolean
    LANGUAGE plpgsql
    STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT CASE WHEN m.owner_team_id IS NULL THEN team_machine_bound_for(account, team, machine)
   ELSE m.owner_team_id = team AND team_paid_entitled(team) AND EXISTS (SELECT 1 FROM team_resource_bindings b
     WHERE b.team_id = team AND b.resource_kind = 'machine' AND b.resource_id = machine AND b.active) END
  FROM live_user_machines m WHERE m.id = machine);
END $$;
-- +goose StatementEnd

ALTER TABLE paperboat.control_config_assignments DROP CONSTRAINT control_config_assignments_source_check;
ALTER TABLE paperboat.control_config_assignments ADD CONSTRAINT control_config_assignments_source_check
    CHECK (source IN ('machine', 'tag_rule', 'team_policy')) NOT VALID;

-- +goose Down
-- Forward only.
