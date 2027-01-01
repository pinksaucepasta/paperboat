-- Config sync.

-- +goose Up
-- +goose StatementBegin

SET LOCAL check_function_bodies = false; -- a function may name tables and functions that come later

-- Tables

CREATE TABLE paperboat.config_compare_admissions (
    id text NOT NULL,
    operation_id text NOT NULL,
    account_id text NOT NULL,
    environment_id text NOT NULL,
    machine_id text NOT NULL,
    installation_generation bigint NOT NULL,
    assignment_id text NOT NULL,
    assignment_version bigint NOT NULL,
    config_path text NOT NULL,
    conflict_revision text NOT NULL,
    expected_remote_revision text NOT NULL,
    native_cli_session_id text NOT NULL,
    source_machine_id text NOT NULL,
    workspace_id text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT config_compare_admissions_assignment_version_check CHECK ((assignment_version > 0)),
    CONSTRAINT config_compare_admissions_config_path_check CHECK ((octet_length(config_path) BETWEEN 1 AND 4096)),
    CONSTRAINT config_compare_admissions_conflict_revision_check CHECK ((octet_length(conflict_revision) = 64)),
    CONSTRAINT config_compare_admissions_expected_remote_revision_check CHECK ((octet_length(expected_remote_revision) BETWEEN 1 AND 256)),
    CONSTRAINT config_compare_admissions_installation_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT config_compare_admissions_pkey PRIMARY KEY (id)
);
CREATE INDEX config_compare_admissions_expiry ON paperboat.config_compare_admissions USING btree (expires_at);

CREATE TABLE paperboat.control_config_assignments (
    id text NOT NULL,
    environment_id text NOT NULL,
    repository_id text,
    mode text DEFAULT 'pull_only'::text NOT NULL,
    consent_state text DEFAULT 'revoked'::text NOT NULL,
    warning_revision text,
    accepted_at timestamp with time zone,
    revoked_at timestamp with time zone,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    machine_id text NOT NULL,
    push_repository_id text,
    automatic_updates boolean DEFAULT false NOT NULL,
    adopted_team_id text,
    adopted_default_version bigint,
    approved_pull_revision text,
    approved_at timestamp with time zone,
    path_rules jsonb DEFAULT '[]'::jsonb NOT NULL,
    repository_bindings jsonb DEFAULT '[]'::jsonb NOT NULL,
    configuration_revision text DEFAULT ''::text NOT NULL,
    source text DEFAULT 'machine'::text NOT NULL,
    CONSTRAINT control_config_assignment_accepted_projection CHECK (((consent_state <> 'accepted'::text) OR (configuration_revision <> ''::text))),
    CONSTRAINT control_config_assignments_check CHECK ((((consent_state = 'pending'::text) AND (warning_revision IS NOT NULL)) OR (consent_state <> 'pending'::text))),
    CONSTRAINT control_config_assignments_check1 CHECK ((((consent_state = 'accepted'::text) AND (warning_revision IS NOT NULL) AND (accepted_at IS NOT NULL)) OR (consent_state <> 'accepted'::text))),
    CONSTRAINT control_config_assignments_configuration_revision_check CHECK (((configuration_revision = ''::text) OR (configuration_revision ~ '^[a-f0-9]{64}$'::text))),
    CONSTRAINT control_config_assignments_consent_state_check CHECK ((consent_state = ANY (ARRAY['pending'::text, 'accepted'::text, 'revoked'::text]))),
    CONSTRAINT control_config_assignments_mode_check CHECK ((mode = ANY (ARRAY['pull_only'::text, 'push_only'::text, 'bidirectional'::text]))),
    CONSTRAINT control_config_assignments_path_rules_check CHECK ((jsonb_typeof(path_rules) = 'array'::text)),
    CONSTRAINT control_config_assignments_repository_bindings_check CHECK (((jsonb_typeof(repository_bindings) = 'array'::text) AND (jsonb_array_length(repository_bindings) <= 2))),
    CONSTRAINT control_config_assignments_source_check CHECK ((source = ANY (ARRAY['machine'::text, 'tag_rule'::text, 'team_policy'::text]))),
    CONSTRAINT control_config_assignments_environment_id_unique UNIQUE (environment_id),
    CONSTRAINT control_config_assignments_id_key UNIQUE (id)
);
ALTER TABLE paperboat.control_config_assignments
    ADD CONSTRAINT control_config_assignments_pkey PRIMARY KEY (machine_id);
CREATE INDEX control_config_assignments_push_repository ON paperboat.control_config_assignments USING btree (push_repository_id) WHERE (push_repository_id IS NOT NULL);
CREATE INDEX control_config_assignments_repository ON paperboat.control_config_assignments USING btree (repository_id) WHERE (repository_id IS NOT NULL);

CREATE TABLE paperboat.control_config_conflict_resolutions (
    id text NOT NULL,
    environment_id text NOT NULL,
    repository_id text NOT NULL,
    assignment_id text NOT NULL,
    conflict_revision text NOT NULL,
    path text NOT NULL,
    scope text DEFAULT 'path'::text NOT NULL,
    action text NOT NULL,
    expected_remote_revision text NOT NULL,
    requested_by_user_id text NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    landed_revision text,
    requested_at timestamp with time zone DEFAULT now() NOT NULL,
    applied_at timestamp with time zone,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_config_conflict_resolutions_action_check CHECK ((action = ANY (ARRAY['keep_local'::text, 'keep_remote'::text, 'force_pull'::text, 'force_push'::text]))),
    CONSTRAINT control_config_conflict_resolutions_check CHECK ((((scope = 'path'::text) AND (path <> '.'::text)) OR ((scope = 'config'::text) AND (path = '.'::text)))),
    CONSTRAINT control_config_conflict_resolutions_check1 CHECK (((scope = 'path'::text) OR (action = ANY (ARRAY['force_pull'::text, 'force_push'::text])))),
    CONSTRAINT control_config_conflict_resolutions_conflict_revision_check CHECK ((length(conflict_revision) = 64)),
    CONSTRAINT control_config_conflict_resolutions_scope_check CHECK ((scope = ANY (ARRAY['path'::text, 'config'::text]))),
    CONSTRAINT control_config_conflict_resolutions_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'applied'::text, 'rejected'::text]))),
    CONSTRAINT control_config_conflict_resol_environment_id_conflict_revis_key UNIQUE (environment_id, conflict_revision, path)
);
ALTER TABLE paperboat.control_config_conflict_resolutions
    ADD CONSTRAINT control_config_conflict_resolutions_pkey PRIMARY KEY (id);
CREATE INDEX control_config_conflict_resolutions_pending ON paperboat.control_config_conflict_resolutions USING btree (environment_id, assignment_id, requested_at) WHERE (state = 'pending'::text);

CREATE TABLE paperboat.control_config_credentials (
    jti text NOT NULL,
    operation_key text NOT NULL,
    request_hash bytea NOT NULL,
    environment_id text NOT NULL,
    machine_id text NOT NULL,
    assignment_id text NOT NULL,
    warning_revision text,
    credential_ciphertext bytea,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_config_credentials_operation_key_key UNIQUE (operation_key)
);
CREATE INDEX control_config_credentials_active ON paperboat.control_config_credentials USING btree (environment_id, machine_id, expires_at) WHERE (revoked_at IS NULL);
ALTER TABLE paperboat.control_config_credentials
    ADD CONSTRAINT control_config_credentials_pkey PRIMARY KEY (jti);
CREATE INDEX control_config_credentials_expires ON paperboat.control_config_credentials USING btree (expires_at);

CREATE TABLE paperboat.control_config_repositories (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    provider text NOT NULL,
    external_ref text NOT NULL,
    display_name text NOT NULL,
    state text DEFAULT 'active'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    provider_account_id text,
    external_repository_id text,
    clone_url text,
    publish_url text,
    default_branch text,
    authorization_ref text,
    credential_capability text,
    observed_revision text,
    disconnected_at timestamp with time zone,
    version bigint DEFAULT 1 NOT NULL,
    provisioned_at timestamp with time zone,
    CONSTRAINT control_config_repositories_state_check CHECK ((state = ANY (ARRAY['active'::text, 'disconnected'::text, 'revoked'::text, 'quarantined'::text]))),
    CONSTRAINT control_config_repositories_owner_user_id_provider_external_key UNIQUE (owner_user_id, provider, external_ref)
);
ALTER TABLE paperboat.control_config_repositories
    ADD CONSTRAINT control_config_repositories_pkey PRIMARY KEY (id);
CREATE UNIQUE INDEX control_config_repositories_external_identity ON paperboat.control_config_repositories USING btree (owner_user_id, provider, external_repository_id) WHERE ((external_repository_id IS NOT NULL) AND (credential_capability IS DISTINCT FROM 'team_repository'::text));

CREATE TABLE paperboat.control_config_repository_access_operations (
    operation_id text NOT NULL,
    request_hash bytea NOT NULL,
    repository_id text NOT NULL,
    assignment_id text NOT NULL,
    environment_id text NOT NULL,
    machine_id text NOT NULL,
    installation_generation bigint NOT NULL,
    warning_revision text NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    access_ciphertext bytea,
    expires_at timestamp with time zone,
    revoked_at timestamp with time zone,
    provider_revoked_at timestamp with time zone,
    revoke_attempts integer DEFAULT 0 NOT NULL,
    last_error_code text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_config_repository_access_operat_helper_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT control_config_repository_access_operatio_revoke_attempts_check CHECK ((revoke_attempts >= 0)),
    CONSTRAINT control_config_repository_access_operations_check CHECK (((state <> 'issued'::text) OR (expires_at IS NOT NULL))),
    CONSTRAINT control_config_repository_access_operations_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'issued'::text, 'uncertain'::text, 'revoked'::text]))),
    CONSTRAINT control_config_repository_access_operations_pkey PRIMARY KEY (operation_id)
);
CREATE INDEX control_config_repository_access_active ON paperboat.control_config_repository_access_operations USING btree (environment_id, machine_id, expires_at) WHERE ((state = 'issued'::text) AND (revoked_at IS NULL));
CREATE INDEX control_config_repository_access_revoke_pending ON paperboat.control_config_repository_access_operations USING btree (revoked_at, expires_at) WHERE ((revoked_at IS NOT NULL) AND (provider_revoked_at IS NULL) AND (access_ciphertext IS NOT NULL));
CREATE INDEX control_config_repository_access_operations_expires ON paperboat.control_config_repository_access_operations USING btree (expires_at);

CREATE TABLE paperboat.control_config_repository_lease_authority (
    repository_id text NOT NULL,
    last_fencing_token bigint DEFAULT 0 NOT NULL,
    lease_id text,
    assignment_id text,
    environment_id text,
    machine_id text,
    installation_generation bigint,
    base_remote_revision text,
    operation_id text,
    acquired_at timestamp with time zone,
    expires_at timestamp with time zone,
    revoked_at timestamp with time zone,
    version bigint DEFAULT 0 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_config_repository_lease_author_last_fencing_token_check CHECK ((last_fencing_token >= 0)),
    CONSTRAINT control_config_repository_lease_authority_check CHECK ((((lease_id IS NULL) AND (assignment_id IS NULL) AND (environment_id IS NULL) AND (machine_id IS NULL) AND (installation_generation IS NULL) AND (operation_id IS NULL) AND (acquired_at IS NULL) AND (expires_at IS NULL)) OR ((lease_id IS NOT NULL) AND (assignment_id IS NOT NULL) AND (environment_id IS NOT NULL) AND (machine_id IS NOT NULL) AND (installation_generation > 0) AND (operation_id IS NOT NULL) AND (acquired_at IS NOT NULL) AND (expires_at > acquired_at)))),
    CONSTRAINT control_config_repository_lease_authority_version_check CHECK ((version >= 0)),
    CONSTRAINT control_config_repository_lease_authority_lease_id_key UNIQUE (lease_id)
);
ALTER TABLE paperboat.control_config_repository_lease_authority
    ADD CONSTRAINT control_config_repository_lease_authority_pkey PRIMARY KEY (repository_id);
CREATE INDEX control_config_repository_lease_expiry ON paperboat.control_config_repository_lease_authority USING btree (expires_at) WHERE ((lease_id IS NOT NULL) AND (revoked_at IS NULL));

CREATE TABLE paperboat.control_config_repository_lease_operations (
    operation_id text NOT NULL,
    operation_type text NOT NULL,
    request_hash bytea NOT NULL,
    repository_id text NOT NULL,
    lease_id text,
    fencing_token bigint,
    result_state text NOT NULL,
    expires_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    assignment_id text,
    environment_id text,
    machine_id text,
    base_remote_revision text,
    CONSTRAINT control_config_repository_lease_operations_fencing_token_check CHECK (((fencing_token IS NULL) OR (fencing_token > 0))),
    CONSTRAINT control_config_repository_lease_operations_operation_type_check CHECK ((operation_type = ANY (ARRAY['acquire'::text, 'renew'::text, 'release'::text, 'revoke'::text]))),
    CONSTRAINT control_config_repository_lease_operations_result_state_check CHECK ((result_state = ANY (ARRAY['acquired'::text, 'renewed'::text, 'released'::text, 'revoked'::text, 'busy'::text, 'lost'::text]))),
    CONSTRAINT control_config_repository_lease_operations_pkey PRIMARY KEY (operation_id)
);
CREATE INDEX control_config_repository_lease_operations_repository ON paperboat.control_config_repository_lease_operations USING btree (repository_id, created_at);

CREATE TABLE paperboat.control_config_repository_migration_reviews (
    source text NOT NULL,
    source_id text NOT NULL,
    repository_id text,
    reason text NOT NULL,
    details jsonb DEFAULT '{}'::jsonb NOT NULL,
    reviewed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_config_repository_migration_reviews_reason_check CHECK ((reason = ANY (ARRAY['missing_external_repository_id'::text, 'missing_authorization'::text, 'canonical_identity_already_exists'::text, 'incomplete_canonical_connection'::text]))),
    CONSTRAINT control_config_repository_migration_reviews_pkey PRIMARY KEY (source, source_id)
);

CREATE TABLE paperboat.control_config_sync_migration_reviews (
    source text NOT NULL,
    project_id text NOT NULL,
    machine_id text NOT NULL,
    environment_id text,
    reason text NOT NULL,
    details jsonb DEFAULT '{}'::jsonb NOT NULL,
    reviewed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_config_sync_migration_reviews_reason_check CHECK ((reason = ANY (ARRAY['helper_binding_required'::text, 'baseline_verification_required'::text, 'repository_reauthorization_required'::text]))),
    CONSTRAINT control_config_sync_migration_reviews_pkey PRIMARY KEY (source, project_id, machine_id)
);

CREATE TABLE paperboat.control_config_sync_statuses (
    environment_id text NOT NULL,
    repository_id text NOT NULL,
    assignment_id text NOT NULL,
    machine_id text NOT NULL,
    installation_generation bigint NOT NULL,
    warning_revision text NOT NULL,
    policy_revision text NOT NULL,
    sync_revision bigint NOT NULL,
    state text NOT NULL,
    mode text DEFAULT 'pull_only'::text NOT NULL,
    remote_revision text,
    manifest_health text DEFAULT ''::text NOT NULL,
    manifest_revision text,
    managed_path_count integer DEFAULT 0 NOT NULL,
    pending_clean_path_count integer DEFAULT 0 NOT NULL,
    last_applied_revision text,
    last_published_revision text,
    lease_id text,
    fencing_token bigint,
    skipped jsonb DEFAULT '[]'::jsonb NOT NULL,
    conflicts jsonb DEFAULT '[]'::jsonb NOT NULL,
    error_code text,
    recovery_actions jsonb DEFAULT '[]'::jsonb NOT NULL,
    last_attempt_at timestamp with time zone,
    last_successful_at timestamp with time zone,
    machine_updated_at timestamp with time zone NOT NULL,
    observed_at timestamp with time zone DEFAULT now() NOT NULL,
    review jsonb DEFAULT '[]'::jsonb NOT NULL,
    CONSTRAINT control_config_sync_statuses_check CHECK (((fencing_token IS NULL) OR ((fencing_token > 0) AND (lease_id IS NOT NULL)))),
    CONSTRAINT control_config_sync_statuses_check1 CHECK (((jsonb_typeof(skipped) = 'array'::text) AND (jsonb_typeof(conflicts) = 'array'::text) AND (jsonb_typeof(recovery_actions) = 'array'::text))),
    CONSTRAINT control_config_sync_statuses_helper_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT control_config_sync_statuses_managed_path_count_check CHECK ((managed_path_count >= 0)),
    CONSTRAINT control_config_sync_statuses_manifest_health_check CHECK ((manifest_health = ANY (ARRAY[''::text, 'healthy'::text, 'empty'::text, 'missing'::text, 'invalid'::text]))),
    CONSTRAINT control_config_sync_statuses_mode_check CHECK ((mode = ANY (ARRAY['pull_only'::text, 'push_only'::text, 'bidirectional'::text]))),
    CONSTRAINT control_config_sync_statuses_pending_clean_path_count_check CHECK ((pending_clean_path_count >= 0)),
    CONSTRAINT control_config_sync_statuses_state_check CHECK ((state = ANY (ARRAY['disabled'::text, 'consent_required'::text, 'restoring'::text, 'watching'::text, 'pending'::text, 'syncing'::text, 'healthy'::text, 'warning'::text, 'conflict'::text, 'offline'::text, 'revoked'::text, 'error'::text, 'sync_uncertain'::text]))),
    CONSTRAINT control_config_sync_statuses_sync_revision_check CHECK ((sync_revision >= 0)),
    CONSTRAINT control_config_sync_statuses_pkey PRIMARY KEY (environment_id)
);
CREATE INDEX control_config_sync_statuses_repository_state ON paperboat.control_config_sync_statuses USING btree (repository_id, state, observed_at);

CREATE TABLE paperboat.control_sync_leases (
    machine_id text NOT NULL,
    address_slot integer NOT NULL,
    account_id text NOT NULL,
    CONSTRAINT control_sync_leases_address_slot_check CHECK (((address_slot BETWEEN 257 AND 32766) AND ((address_slot % 256) BETWEEN 1 AND 254))),
    CONSTRAINT control_sync_leases_account_machine PRIMARY KEY (account_id, machine_id)
);
CREATE UNIQUE INDEX control_sync_leases_account_slot ON paperboat.control_sync_leases USING btree (account_id, address_slot);

CREATE TABLE paperboat.team_config_repositories (
    team_id text NOT NULL,
    external_repository_id text NOT NULL,
    installation_id bigint,
    display_name text NOT NULL,
    clone_url text NOT NULL,
    default_branch text NOT NULL,
    connected_by text,
    connected_at timestamp with time zone DEFAULT now() NOT NULL,
    ended_at timestamp with time zone,
    token_ciphertext bytea,
    token_expires_at timestamp with time zone,
    app_removed boolean DEFAULT false NOT NULL,
    CONSTRAINT team_config_repositories_clone_url_check CHECK ((length(clone_url) BETWEEN 1 AND 512)),
    CONSTRAINT team_config_repositories_default_branch_check CHECK ((length(default_branch) BETWEEN 1 AND 255)),
    CONSTRAINT team_config_repositories_display_name_check CHECK ((length(display_name) BETWEEN 1 AND 256)),
    CONSTRAINT team_config_repositories_external_repository_id_check CHECK ((external_repository_id ~ '^([1-9][0-9]{0,18}|git_[0-9a-f]{32})$'::text)),
    CONSTRAINT team_config_repositories_installation_id_check CHECK ((installation_id > 0)),
    CONSTRAINT team_config_repositories_one_credential CHECK ((num_nonnulls(installation_id, token_ciphertext) =
CASE
    WHEN (external_repository_id ~~ 'git\_%'::text) THEN 0
    ELSE 1
END)),
    CONSTRAINT team_config_repositories_pkey PRIMARY KEY (team_id, external_repository_id)
);
CREATE INDEX team_config_repositories_connected_by ON paperboat.team_config_repositories USING btree (connected_by);

CREATE TABLE paperboat.team_config_syncs (
    machine_id text NOT NULL,
    team_id text NOT NULL,
    owner_account text,
    repository_id text,
    accepted boolean,
    answered_at timestamp with time zone,
    failure text DEFAULT ''::text NOT NULL,
    next_attempt_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT team_config_syncs_check CHECK (((accepted IS NULL) = (answered_at IS NULL))),
    CONSTRAINT team_config_syncs_check1 CHECK (((accepted IS NULL) OR ((owner_account IS NOT NULL) AND (repository_id IS NOT NULL)))),
    CONSTRAINT team_config_syncs_failure_check CHECK ((length(failure) <= 500)),
    CONSTRAINT team_config_syncs_pkey PRIMARY KEY (machine_id, team_id)
);
CREATE INDEX team_config_syncs_team ON paperboat.team_config_syncs USING btree (team_id);
CREATE INDEX team_config_syncs_owner ON paperboat.team_config_syncs USING btree (owner_account) WHERE (owner_account IS NOT NULL);
CREATE INDEX team_config_syncs_repository ON paperboat.team_config_syncs USING btree (repository_id) WHERE (repository_id IS NOT NULL);

-- Functions

CREATE FUNCTION paperboat.config_sync_bound(account text, team text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT CASE WHEN m.owner_team_id IS NULL THEN team_machine_bound_for(account, team, machine)
   ELSE m.owner_team_id = team AND team_paid_entitled(team) AND EXISTS (SELECT 1 FROM team_resource_bindings b
     WHERE b.team_id = team AND b.resource_kind = 'machine' AND b.resource_id = machine AND b.active) END
  FROM live_user_machines m WHERE m.id = machine);
END $$;

CREATE FUNCTION paperboat.control_repository_config_sync_revocation() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_temp'
    AS $$
DECLARE
  environment record;
BEGIN
  IF OLD.state = 'active' AND NEW.state <> 'active' THEN
    FOR environment IN
      SELECT assignment.environment_id
      FROM control_config_assignments assignment
      WHERE assignment.repository_id = NEW.id OR assignment.push_repository_id = NEW.id
    LOOP
      PERFORM revoke_config_sync_for_environment(environment.environment_id);
    END LOOP;
  END IF;
  RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.peer_network_config_compares(wanted_account text, wanted_endpoint text, at_time timestamp with time zone, admitted text[]) RETURNS TABLE(id text, cli text, machine text, cli_account text, machine_account text, expiry timestamp with time zone)
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN RETURN QUERY
 SELECT DISTINCT ON (a.assignment_id,a.native_cli_session_id,a.machine_id) a.assignment_id,a.native_cli_session_id,a.machine_id,a.account_id,a.account_id,a.expires_at
 FROM paperboat.config_compare_admissions a
 JOIN paperboat.cli_client_sessions c ON c.id=a.native_cli_session_id AND c.user_id=a.account_id AND c.state='active' AND c.revoked_at IS NULL
 JOIN paperboat.users u ON u.id=a.account_id AND u.status='active'
 JOIN paperboat.user_machines m ON m.id=a.machine_id AND m.user_id=a.account_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.installation_generation=a.installation_generation
 JOIN paperboat.control_config_assignments assignment ON assignment.id=a.assignment_id AND assignment.version=a.assignment_version AND assignment.machine_id=a.machine_id AND assignment.consent_state='accepted'
 JOIN paperboat.control_config_sync_statuses status ON status.environment_id=a.environment_id AND status.assignment_id=a.assignment_id AND status.machine_id=a.machine_id AND status.installation_generation=a.installation_generation AND status.remote_revision=a.expected_remote_revision
 WHERE ((a.native_cli_session_id=wanted_endpoint AND a.account_id=wanted_account) OR (a.machine_id=wanted_endpoint AND a.account_id=wanted_account))
 AND (a.expires_at>at_time OR a.assignment_id=ANY(admitted))
 AND ((a.workspace_id='personal' AND assignment.adopted_team_id IS NULL) OR (assignment.adopted_team_id=a.workspace_id AND EXISTS(SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members member USING(team_id) WHERE t.team_id=a.workspace_id AND t.deleted_at IS NULL AND NOT t.suspended AND member.account_id=a.account_id AND member.active)))
 AND EXISTS(SELECT 1 FROM jsonb_array_elements(status.conflicts) conflict WHERE conflict->>'path'=a.config_path AND conflict->>'revision'=a.conflict_revision) ORDER BY a.assignment_id,a.native_cli_session_id,a.machine_id,a.expires_at DESC LIMIT 257;
END $$;

CREATE FUNCTION paperboat.publish_config_assignment() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(ARRAY[NEW.machine_id], 'config');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_config_credential_revocations() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(ARRAY(SELECT DISTINCT c.machine_id FROM (
    SELECT jti, machine_id, revoked_at FROM new_rows WHERE revoked_at IS NOT NULL
    EXCEPT SELECT jti, machine_id, revoked_at FROM old_rows) c), 'machine_access');
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_config_repository_revision() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(
    (SELECT coalesce(array_agg(peer.machine_id), '{}'::text[])
       FROM paperboat.control_config_assignments publisher
       JOIN paperboat.control_config_assignments peer
         ON peer.repository_id = coalesce(publisher.push_repository_id, publisher.repository_id)
      WHERE publisher.id = NEW.assignment_id AND peer.machine_id <> NEW.machine_id
        AND peer.revoked_at IS NULL AND peer.mode <> 'push_only'),
    'config');
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_lease_inventory() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_account_topic(ARRAY[NEW.account_id], 'inventory');
  PERFORM paperboat.publish_account_topic(ARRAY[NEW.account_id], 'peer_network');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.revoke_config_sync_for_environment(target_environment text) RETURNS void
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_temp'
    AS $$
DECLARE
  revoked_time timestamptz := now();
BEGIN
  UPDATE control_config_credentials
  SET revoked_at = coalesce(revoked_at, revoked_time)
  WHERE environment_id = target_environment AND revoked_at IS NULL;

  UPDATE control_config_repository_access_operations
  SET state = 'revoked', revoked_at = coalesce(revoked_at, revoked_time), updated_at = revoked_time
  WHERE environment_id = target_environment AND revoked_at IS NULL;

  UPDATE control_config_repository_lease_authority
  SET lease_id = NULL, assignment_id = NULL, environment_id = NULL, machine_id = NULL,
      installation_generation = NULL, base_remote_revision = NULL, operation_id = NULL,
      acquired_at = NULL, expires_at = NULL, revoked_at = revoked_time,
      version = version + 1, updated_at = revoked_time
  WHERE environment_id = target_environment AND lease_id IS NOT NULL;
END;
$$;

CREATE FUNCTION paperboat.snapshot_config_compare_native_usage() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF NEW.native_cli_session_id IS NOT NULL THEN
 INSERT INTO paperboat.native_usage_authorities(access_session_id,machine_id,installation_generation,workspace_id,resource_kind,resource_id,resource_name,machine_name,capabilities,admitted_at,expires_at,retain_until,actor_account_id)
 SELECT NEW.id,m.id,m.installation_generation,coalesce('team:'||a.adopted_team_id,'personal:'||NEW.account_id),'config',a.id,coalesce(r.display_name,'Configuration')||' config',m.alias,ARRAY['config_compare'],now(),NEW.expires_at,NEW.expires_at+interval '7 days',NEW.account_id
 FROM paperboat.control_config_assignments a JOIN paperboat.user_machines m ON m.id=a.machine_id LEFT JOIN paperboat.control_config_repositories r ON r.id=a.repository_id
 WHERE a.id=NEW.assignment_id AND a.version=NEW.assignment_version AND m.id=NEW.machine_id AND m.user_id=NEW.account_id AND m.installation_generation=NEW.installation_generation
 ON CONFLICT(access_session_id) DO NOTHING;
 END IF;
 RETURN NEW;
END $$;

-- Triggers

CREATE TRIGGER peer_policy AFTER INSERT OR DELETE OR UPDATE ON paperboat.config_compare_admissions FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER snapshot_config_compare_native_usage AFTER INSERT ON paperboat.config_compare_admissions FOR EACH ROW EXECUTE FUNCTION paperboat.snapshot_config_compare_native_usage();
CREATE TRIGGER control_config_assignments_publish_insert AFTER INSERT ON paperboat.control_config_assignments FOR EACH ROW EXECUTE FUNCTION paperboat.publish_config_assignment();
CREATE TRIGGER control_config_assignments_publish_update AFTER UPDATE OF version ON paperboat.control_config_assignments FOR EACH ROW WHEN ((old.version IS DISTINCT FROM new.version)) EXECUTE FUNCTION paperboat.publish_config_assignment();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE ON paperboat.control_config_assignments FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.control_config_assignments FOR EACH ROW WHEN (((old.version, old.machine_id, old.consent_state, old.adopted_team_id, old.revoked_at) IS DISTINCT FROM (new.version, new.machine_id, new.consent_state, new.adopted_team_id, new.revoked_at))) EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER control_config_credentials_revoked AFTER UPDATE ON paperboat.control_config_credentials REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_config_credential_revocations();
CREATE TRIGGER control_repository_config_sync_revocation_trigger AFTER UPDATE OF state ON paperboat.control_config_repositories FOR EACH ROW EXECUTE FUNCTION paperboat.control_repository_config_sync_revocation();
CREATE TRIGGER control_config_sync_statuses_publish_revision_insert AFTER INSERT ON paperboat.control_config_sync_statuses FOR EACH ROW WHEN ((new.last_published_revision IS NOT NULL)) EXECUTE FUNCTION paperboat.publish_config_repository_revision();
CREATE TRIGGER control_config_sync_statuses_publish_revision_update AFTER UPDATE OF last_published_revision ON paperboat.control_config_sync_statuses FOR EACH ROW WHEN (((new.last_published_revision IS NOT NULL) AND (old.last_published_revision IS DISTINCT FROM new.last_published_revision))) EXECUTE FUNCTION paperboat.publish_config_repository_revision();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE ON paperboat.control_config_sync_statuses FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.control_config_sync_statuses FOR EACH ROW WHEN (((old.installation_generation, old.remote_revision, old.conflicts) IS DISTINCT FROM (new.installation_generation, new.remote_revision, new.conflicts))) EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER control_sync_leases_publish_inventory_insert AFTER INSERT ON paperboat.control_sync_leases FOR EACH ROW EXECUTE FUNCTION paperboat.publish_lease_inventory();
CREATE TRIGGER control_sync_leases_publish_inventory_update AFTER UPDATE OF machine_id, address_slot ON paperboat.control_sync_leases FOR EACH ROW WHEN (((old.machine_id, old.address_slot) IS DISTINCT FROM (new.machine_id, new.address_slot))) EXECUTE FUNCTION paperboat.publish_lease_inventory();

-- +goose StatementEnd
