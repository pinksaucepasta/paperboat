-- Teams, company sign-in, workspace policy and recipes.

-- +goose Up
-- +goose StatementBegin

SET LOCAL check_function_bodies = false; -- a function may name tables and functions that come later

-- Tables

CREATE TABLE paperboat.recipe_machine_keys (
    machine_id text NOT NULL,
    recipe_id text NOT NULL,
    sealed bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT recipe_machine_keys_sealed_check CHECK ((octet_length(sealed) BETWEEN 1 AND 1168)),
    CONSTRAINT recipe_machine_keys_pkey PRIMARY KEY (machine_id)
);

CREATE TABLE paperboat.recipe_machines (
    machine_id text NOT NULL,
    recipe_id text NOT NULL,
    applied_revision integer DEFAULT 0 NOT NULL,
    apply_state jsonb DEFAULT '{}'::jsonb NOT NULL,
    paired_at timestamp with time zone DEFAULT now() NOT NULL,
    remove_at timestamp with time zone,
    offline_remove_at timestamp with time zone,
    public_key bytea,
    CONSTRAINT recipe_machines_apply_state_check CHECK ((jsonb_typeof(apply_state) = 'object'::text)),
    CONSTRAINT recipe_machines_pkey PRIMARY KEY (machine_id)
);
CREATE INDEX recipe_machines_recipe ON paperboat.recipe_machines USING btree (recipe_id);
CREATE INDEX recipe_machines_due ON paperboat.recipe_machines USING btree (LEAST(remove_at, offline_remove_at)) WHERE ((remove_at IS NOT NULL) OR (offline_remove_at IS NOT NULL));

CREATE TABLE paperboat.recipe_reach_rules (
    recipe_id text NOT NULL,
    entry integer NOT NULL,
    target_kind text NOT NULL,
    target_id text NOT NULL,
    action text NOT NULL,
    ports int4range NOT NULL,
    service_range text,
    CONSTRAINT recipe_reach_rules_entry_check CHECK ((entry >= 0)),
    CONSTRAINT recipe_reach_rules_target_kind_check CHECK ((target_kind = ANY (ARRAY['all_machines'::text, 'machine'::text, 'tag'::text, 'preview'::text, 'tunnel'::text, 'env'::text, 'service'::text, 'machine_services'::text, 'all_services'::text])))
);
CREATE INDEX recipe_reach_rules_lookup ON paperboat.recipe_reach_rules USING btree (recipe_id, action);

CREATE TABLE paperboat.recipe_tunnels (
    tunnel_id text NOT NULL,
    recipe_id text NOT NULL,
    entry text NOT NULL,
    CONSTRAINT recipe_tunnels_entry_check CHECK ((entry ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT recipe_tunnels_pkey PRIMARY KEY (tunnel_id)
);
CREATE INDEX recipe_tunnels_recipe ON paperboat.recipe_tunnels USING btree (recipe_id);

CREATE TABLE paperboat.recipe_vault_wraps (
    recipe_id text NOT NULL,
    vault_id text NOT NULL,
    key_epoch integer NOT NULL,
    wrapped bytea NOT NULL,
    CONSTRAINT recipe_vault_wraps_wrapped_check CHECK ((octet_length(wrapped) BETWEEN 1 AND 1168)),
    CONSTRAINT recipe_vault_wraps_pkey PRIMARY KEY (recipe_id, vault_id)
);
CREATE INDEX recipe_vault_wraps_vault ON paperboat.recipe_vault_wraps USING btree (vault_id);

CREATE TABLE paperboat.recipes (
    id text NOT NULL,
    token_id text NOT NULL,
    account_id text NOT NULL,
    team_id text,
    name text NOT NULL,
    revision integer DEFAULT 1 NOT NULL,
    auth_hash bytea NOT NULL,
    previous_auth_hash bytea,
    rotated_at timestamp with time zone,
    max_machines integer,
    remove_after_offline interval,
    machine_lifetime interval,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    last_used_at timestamp with time zone,
    revoked_at timestamp with time zone,
    revoked_by text,
    public_key bytea,
    sealed bytea,
    config_repository text DEFAULT ''::text NOT NULL,
    people_by jsonb DEFAULT '{}'::jsonb NOT NULL,
    CONSTRAINT recipes_auth_hash_check CHECK ((octet_length(auth_hash) = 32)),
    CONSTRAINT recipes_expiry CHECK ((expires_at > created_at)),
    CONSTRAINT recipes_max_machines_check CHECK ((max_machines >= 1)),
    CONSTRAINT recipes_previous_auth_hash_check CHECK ((octet_length(previous_auth_hash) = 32)),
    CONSTRAINT recipes_revision_check CHECK ((revision >= 1)),
    CONSTRAINT recipes_revocation CHECK (((revoked_at IS NULL) = (revoked_by IS NULL))),
    CONSTRAINT recipes_pkey PRIMARY KEY (id),
    CONSTRAINT recipes_token_id_key UNIQUE (token_id),
    CONSTRAINT recipes_auth_hash_key UNIQUE (auth_hash)
);
CREATE UNIQUE INDEX recipes_live_name ON paperboat.recipes USING btree (COALESCE(team_id, ('personal:'::text || account_id)), name) WHERE (revoked_at IS NULL);
CREATE INDEX recipes_workspace ON paperboat.recipes USING btree (COALESCE(team_id, ''::text), created_at DESC);

CREATE TABLE paperboat.team_agents (
    team_id text NOT NULL,
    consent_id text NOT NULL,
    account_id text NOT NULL,
    approved_at timestamp with time zone,
    removed_at timestamp with time zone,
    CONSTRAINT team_agents_pkey PRIMARY KEY (team_id, consent_id)
);
CREATE INDEX team_agents_consent ON paperboat.team_agents USING btree (consent_id);

CREATE TABLE paperboat.team_company_failures (
    team_id text NOT NULL,
    source text NOT NULL,
    since timestamp with time zone DEFAULT now() NOT NULL,
    times integer DEFAULT 1 NOT NULL,
    told boolean DEFAULT false NOT NULL,
    CONSTRAINT team_company_failures_source_check CHECK ((source = ANY (ARRAY['sign_in'::text, 'directory'::text]))),
    CONSTRAINT team_company_failures_pkey PRIMARY KEY (team_id, source)
);

CREATE TABLE paperboat.team_company_identities (
    team_id text NOT NULL,
    issuer text NOT NULL,
    subject text NOT NULL,
    account_id text NOT NULL,
    email text NOT NULL,
    work boolean NOT NULL,
    connected_at timestamp with time zone DEFAULT now() NOT NULL,
    signed_in_at timestamp with time zone DEFAULT now() NOT NULL,
    groups text[] DEFAULT '{}'::text[] NOT NULL,
    groups_state text DEFAULT 'never'::text NOT NULL,
    CONSTRAINT team_company_identities_groups_state_check CHECK ((groups_state = ANY (ARRAY['never'::text, 'known'::text, 'left_out'::text]))),
    CONSTRAINT team_company_identities_pkey PRIMARY KEY (team_id, issuer, subject),
    CONSTRAINT team_company_identities_account UNIQUE (team_id, account_id)
);
CREATE INDEX team_company_identities_by_account ON paperboat.team_company_identities USING btree (account_id);

CREATE TABLE paperboat.team_company_log (
    id bigint GENERATED ALWAYS AS IDENTITY,
    team_id text NOT NULL,
    at timestamp with time zone DEFAULT now() NOT NULL,
    source text NOT NULL,
    action text NOT NULL,
    subject text NOT NULL,
    ok boolean NOT NULL,
    answer text NOT NULL,
    CONSTRAINT team_company_log_action_check CHECK ((char_length(action) <= 40)),
    CONSTRAINT team_company_log_answer_check CHECK ((char_length(answer) <= 300)),
    CONSTRAINT team_company_log_source_check CHECK ((source = ANY (ARRAY['sign_in'::text, 'directory'::text]))),
    CONSTRAINT team_company_log_subject_check CHECK ((char_length(subject) <= 320)),
    CONSTRAINT team_company_log_pkey PRIMARY KEY (id)
);
CREATE INDEX team_company_log_team ON paperboat.team_company_log USING btree (team_id, source, id DESC);
CREATE INDEX team_company_log_at ON paperboat.team_company_log USING btree (at);

CREATE TABLE paperboat.team_directory_group_roles (
    team_id text NOT NULL,
    group_id text NOT NULL,
    role text NOT NULL,
    CONSTRAINT team_directory_group_roles_role_check CHECK ((role = ANY (ARRAY['admin'::text, 'billing'::text, 'auditor'::text, 'member'::text]))),
    CONSTRAINT team_directory_group_roles_pkey PRIMARY KEY (team_id, group_id)
);

CREATE TABLE paperboat.team_directory_removed (
    team_id text NOT NULL,
    address bytea NOT NULL,
    CONSTRAINT team_directory_removed_pkey PRIMARY KEY (team_id, address)
);

CREATE TABLE paperboat.team_domain_proofs (
    team_id text NOT NULL,
    domain text NOT NULL,
    token text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT team_domain_proofs_domain_check CHECK (((domain = lower(domain)) AND (length(domain) BETWEEN 3 AND 253))),
    CONSTRAINT team_domain_proofs_pkey PRIMARY KEY (team_id, domain)
);

CREATE TABLE paperboat.team_google_directory (
    team_id text NOT NULL,
    client_email text NOT NULL,
    key_cipher bytea NOT NULL,
    saved_by text NOT NULL,
    by_link boolean DEFAULT false NOT NULL,
    saved_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    due_at timestamp with time zone DEFAULT now() NOT NULL,
    read_at timestamp with time zone,
    mapped_at timestamp with time zone,
    read_error text,
    held integer DEFAULT 0 NOT NULL,
    confirmed boolean DEFAULT false NOT NULL,
    CONSTRAINT team_google_directory_client_email_check CHECK ((char_length(client_email) <= 320)),
    CONSTRAINT team_google_directory_read_error_check CHECK ((char_length(read_error) <= 300)),
    CONSTRAINT team_google_directory_pkey PRIMARY KEY (team_id)
);
CREATE INDEX team_google_directory_due ON paperboat.team_google_directory USING btree (due_at);

CREATE TABLE paperboat.team_identity_state (
    team_id text NOT NULL,
    domains jsonb DEFAULT '[]'::jsonb NOT NULL,
    connections jsonb DEFAULT '[]'::jsonb NOT NULL,
    synced_at timestamp with time zone,
    sync_error text,
    dirty boolean DEFAULT true NOT NULL,
    retry_after timestamp with time zone,
    CONSTRAINT team_identity_state_sync_error_check CHECK (((sync_error IS NULL) OR (length(sync_error) <= 200))),
    CONSTRAINT team_identity_state_pkey PRIMARY KEY (team_id)
);

CREATE TABLE paperboat.team_invitations (
    invitation_id text NOT NULL,
    team_id text NOT NULL,
    recipient_account text,
    created_by text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    accepted_at timestamp with time zone,
    cancelled_at timestamp with time zone,
    recipient_email text,
    role text DEFAULT 'member'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    mail_requested_at timestamp with time zone,
    latest_mail_id text,
    directory_user_id text,
    CONSTRAINT team_invitation_email CHECK (((recipient_email IS NULL) OR ((recipient_email = lower(recipient_email)) AND (length(recipient_email) BETWEEN 3 AND 254)))),
    CONSTRAINT team_invitation_recipient CHECK (((recipient_account IS NOT NULL) OR (recipient_email IS NOT NULL))),
    CONSTRAINT team_invitations_check CHECK (((accepted_at IS NULL) OR (cancelled_at IS NULL))),
    CONSTRAINT team_invitations_role_check CHECK ((role = ANY (ARRAY['admin'::text, 'billing'::text, 'auditor'::text, 'member'::text]))),
    CONSTRAINT team_invitations_pkey PRIMARY KEY (invitation_id)
);
CREATE INDEX team_invitation_history ON paperboat.team_invitations USING btree (team_id, COALESCE(accepted_at, cancelled_at) DESC, invitation_id DESC) WHERE ((accepted_at IS NOT NULL) OR (cancelled_at IS NOT NULL));
CREATE UNIQUE INDEX team_pending_invitation ON paperboat.team_invitations USING btree (team_id, recipient_account) WHERE ((accepted_at IS NULL) AND (cancelled_at IS NULL));
CREATE UNIQUE INDEX team_pending_email_invitation ON paperboat.team_invitations USING btree (team_id, recipient_email) WHERE ((accepted_at IS NULL) AND (cancelled_at IS NULL) AND (recipient_email IS NOT NULL));
CREATE INDEX team_invitations_latest_mail ON paperboat.team_invitations USING btree (latest_mail_id) WHERE (latest_mail_id IS NOT NULL);

CREATE TABLE paperboat.team_jit_requests (
    team_id text NOT NULL,
    account_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    retry_after timestamp with time zone,
    signed_in_at timestamp with time zone DEFAULT now() NOT NULL,
    sso_session text,
    CONSTRAINT team_jit_requests_pkey PRIMARY KEY (team_id, account_id)
);

CREATE TABLE paperboat.team_machine_grants (
    team_id text NOT NULL,
    resource_kind text DEFAULT 'machine'::text NOT NULL,
    machine_id text NOT NULL,
    audience text NOT NULL,
    account_id text,
    capabilities text[] NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    active boolean DEFAULT true NOT NULL,
    CONSTRAINT team_machine_grants_audience_check CHECK ((audience = ANY (ARRAY['all_members'::text, 'selected_member'::text]))),
    CONSTRAINT team_machine_grants_capabilities_check CHECK (((cardinality(capabilities) >= 1) AND (cardinality(capabilities) <= 7) AND (capabilities <@ ARRAY['terminal'::text, 'exec'::text, 'managed_ssh'::text, 'files'::text, 'preview_manage'::text, 'tunnel_manage'::text, 'private_access'::text]) AND (array_position(capabilities, NULL::text) IS NULL))),
    CONSTRAINT team_machine_grants_check CHECK ((((audience = 'all_members'::text) AND (account_id IS NULL)) OR ((audience = 'selected_member'::text) AND (account_id IS NOT NULL)))),
    CONSTRAINT team_machine_grants_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT team_machine_grants_resource_kind_check CHECK ((resource_kind = 'machine'::text))
);
CREATE UNIQUE INDEX team_machine_grants_all ON paperboat.team_machine_grants USING btree (team_id, machine_id) WHERE (audience = 'all_members'::text);
CREATE UNIQUE INDEX team_machine_grants_selected ON paperboat.team_machine_grants USING btree (team_id, machine_id, account_id) WHERE (audience = 'selected_member'::text);

CREATE TABLE paperboat.team_machine_requests (
    team_id text NOT NULL,
    machine_id text NOT NULL,
    requested_by text NOT NULL,
    state text NOT NULL,
    requested_at timestamp with time zone DEFAULT now() NOT NULL,
    decided_by text,
    decided_at timestamp with time zone,
    CONSTRAINT team_machine_requests_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'declined'::text]))),
    CONSTRAINT team_machine_requests_pkey PRIMARY KEY (team_id, machine_id)
);
CREATE INDEX team_machine_requests_requester ON paperboat.team_machine_requests USING btree (requested_by);
CREATE INDEX team_machine_requests_decided ON paperboat.team_machine_requests USING btree (decided_at) WHERE (decided_at IS NOT NULL);

CREATE TABLE paperboat.team_members (
    team_id text NOT NULL,
    account_id text NOT NULL,
    membership_generation bigint NOT NULL,
    role text NOT NULL,
    active boolean NOT NULL,
    joined_at timestamp with time zone DEFAULT now() NOT NULL,
    sso_verified_at timestamp with time zone,
    sso_exempt boolean DEFAULT false NOT NULL,
    sso_bypass_recorded_at timestamp with time zone,
    directory_user_id text,
    directory_role_kept boolean DEFAULT false NOT NULL,
    sso_session text,
    directory_returns text,
    CONSTRAINT team_members_membership_generation_check CHECK ((membership_generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT team_members_role_check CHECK ((role = ANY (ARRAY['admin'::text, 'billing'::text, 'auditor'::text, 'member'::text]))),
    CONSTRAINT team_members_pkey PRIMARY KEY (team_id, account_id)
);
CREATE INDEX team_members_account_active ON paperboat.team_members USING btree (account_id, team_id) WHERE active;
CREATE UNIQUE INDEX team_members_directory_user ON paperboat.team_members USING btree (team_id, directory_user_id) WHERE ((directory_user_id IS NOT NULL) AND active);

CREATE TABLE paperboat.team_oidc_providers (
    team_id text NOT NULL,
    live boolean NOT NULL,
    kind text NOT NULL,
    issuer text NOT NULL,
    client_id text NOT NULL,
    client_secret_cipher bytea NOT NULL,
    changed_at timestamp with time zone DEFAULT now() NOT NULL,
    setup_link text,
    groups_tested_at timestamp with time zone,
    groups_tested text[],
    groups_problem text,
    CONSTRAINT team_oidc_providers_client_id_check CHECK ((char_length(client_id) BETWEEN 1 AND 256)),
    CONSTRAINT team_oidc_providers_issuer_check CHECK ((char_length(issuer) BETWEEN 1 AND 512)),
    CONSTRAINT team_oidc_providers_kind_check CHECK ((kind = ANY (ARRAY['okta'::text, 'microsoft'::text, 'google'::text, 'other'::text]))),
    CONSTRAINT team_oidc_providers_pkey PRIMARY KEY (team_id, live)
);

CREATE TABLE paperboat.team_operations (
    account_id text NOT NULL,
    operation_id text NOT NULL,
    request_digest bytea NOT NULL,
    result bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT team_operations_request_digest_check CHECK ((octet_length(request_digest) = 32)),
    CONSTRAINT team_operations_result_check CHECK ((octet_length(result) BETWEEN 1 AND 1024)),
    CONSTRAINT team_operations_pkey PRIMARY KEY (account_id, operation_id)
);
CREATE INDEX team_operations_recent ON paperboat.team_operations USING btree (account_id, created_at DESC, operation_id DESC);

CREATE TABLE paperboat.team_resource_bindings (
    team_id text NOT NULL,
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    owner_account text NOT NULL,
    active boolean DEFAULT true NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    terminal_process_generation bigint,
    CONSTRAINT team_resource_bindings_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT team_resource_bindings_resource_kind_check CHECK ((resource_kind = ANY (ARRAY['env'::text, 'preview'::text, 'tunnel'::text, 'lazy_policy'::text, 'machine'::text, 'terminal_session'::text]))),
    CONSTRAINT team_resource_bindings_terminal_process_generation_check CHECK ((((resource_kind = 'terminal_session'::text) AND ((NOT active) OR (terminal_process_generation > 0))) OR ((resource_kind <> 'terminal_session'::text) AND (terminal_process_generation IS NULL)))),
    CONSTRAINT team_resource_bindings_pkey PRIMARY KEY (team_id, resource_kind, resource_id)
);
CREATE INDEX team_resource_bindings_kind_resource_active ON paperboat.team_resource_bindings USING btree (resource_kind, resource_id) INCLUDE (team_id, generation) WHERE active;

CREATE TABLE paperboat.team_resource_grants (
    team_id text NOT NULL,
    account_id text NOT NULL,
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    permission text NOT NULL,
    generation bigint NOT NULL,
    active boolean NOT NULL,
    automatic boolean DEFAULT false NOT NULL,
    CONSTRAINT team_resource_grants_check CHECK ((((resource_kind = 'env'::text) AND (permission = ANY (ARRAY['read'::text, 'write'::text]))) OR ((resource_kind = ANY (ARRAY['preview'::text, 'tunnel'::text])) AND (permission = ANY (ARRAY['use'::text, 'manage'::text, 'inspect'::text, 'replay'::text]))) OR ((resource_kind = 'lazy_policy'::text) AND (permission = ANY (ARRAY['use'::text, 'manage'::text]))))),
    CONSTRAINT team_resource_grants_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT team_resource_grants_pkey PRIMARY KEY (team_id, account_id, resource_kind, resource_id, permission)
);

CREATE TABLE paperboat.team_scim (
    team_id text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    synced_revision bigint DEFAULT 0 NOT NULL,
    synced_at timestamp with time zone,
    sync_error text,
    retry_after timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    left_since timestamp with time zone,
    left_last timestamp with time zone,
    left_count integer DEFAULT 0 NOT NULL,
    left_told boolean DEFAULT false NOT NULL,
    removed_key bytea DEFAULT sha256(convert_to(((gen_random_uuid())::text || (gen_random_uuid())::text), 'UTF8'::name)) NOT NULL,
    CONSTRAINT team_scim_sync_error_check CHECK (((sync_error IS NULL) OR (char_length(sync_error) <= 200))),
    CONSTRAINT team_scim_pkey PRIMARY KEY (team_id)
);

CREATE TABLE paperboat.team_scim_expected (
    team_id text NOT NULL,
    group_id text NOT NULL,
    value text NOT NULL,
    CONSTRAINT team_scim_expected_value_check CHECK ((char_length(value) BETWEEN 1 AND 320)),
    CONSTRAINT team_scim_expected_pkey PRIMARY KEY (team_id, group_id, value)
);
CREATE INDEX team_scim_expected_value ON paperboat.team_scim_expected USING btree (team_id, lower(value));

CREATE TABLE paperboat.team_scim_groups (
    team_id text NOT NULL,
    id text NOT NULL,
    name text NOT NULL,
    external_id text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT team_scim_groups_pkey PRIMARY KEY (team_id, id)
);
CREATE UNIQUE INDEX team_scim_groups_name ON paperboat.team_scim_groups USING btree (team_id, lower(name));

CREATE TABLE paperboat.team_scim_members (
    team_id text NOT NULL,
    group_id text NOT NULL,
    user_id text NOT NULL,
    CONSTRAINT team_scim_members_pkey PRIMARY KEY (team_id, group_id, user_id)
);
CREATE INDEX team_scim_members_user ON paperboat.team_scim_members USING btree (team_id, user_id);

CREATE TABLE paperboat.team_scim_tokens (
    id text NOT NULL,
    team_id text NOT NULL,
    secret_hash bytea NOT NULL,
    created_by text NOT NULL,
    by_link boolean DEFAULT false NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_used_at timestamp with time zone,
    CONSTRAINT team_scim_tokens_pkey PRIMARY KEY (id),
    CONSTRAINT team_scim_tokens_secret_hash_key UNIQUE (secret_hash)
);
CREATE INDEX team_scim_tokens_team ON paperboat.team_scim_tokens USING btree (team_id);

CREATE TABLE paperboat.team_scim_users (
    team_id text NOT NULL,
    id text NOT NULL,
    user_name text NOT NULL,
    external_id text DEFAULT ''::text NOT NULL,
    email text DEFAULT ''::text NOT NULL,
    active boolean NOT NULL,
    attributes jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT team_scim_users_pkey PRIMARY KEY (team_id, id)
);
CREATE UNIQUE INDEX team_scim_users_name ON paperboat.team_scim_users USING btree (team_id, lower(user_name));
CREATE INDEX team_scim_users_email ON paperboat.team_scim_users USING btree (team_id, email);
CREATE INDEX team_scim_users_external ON paperboat.team_scim_users USING btree (team_id, external_id);

CREATE TABLE paperboat.team_setup_links (
    id text NOT NULL,
    team_id text NOT NULL,
    created_by text NOT NULL,
    token_hash bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    opened_at timestamp with time zone,
    CONSTRAINT team_setup_links_token_hash_check CHECK ((octet_length(token_hash) = 32)),
    CONSTRAINT team_setup_links_pkey PRIMARY KEY (id),
    CONSTRAINT team_setup_links_team_id_key UNIQUE (team_id),
    CONSTRAINT team_setup_links_token_hash_key UNIQUE (token_hash)
);

CREATE TABLE paperboat.team_setup_sessions (
    session_hash bytea NOT NULL,
    link_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT team_setup_sessions_session_hash_check CHECK ((octet_length(session_hash) = 32)),
    CONSTRAINT team_setup_sessions_pkey PRIMARY KEY (session_hash)
);
CREATE INDEX team_setup_sessions_link ON paperboat.team_setup_sessions USING btree (link_id);

CREATE TABLE paperboat.team_sso_domains (
    domain text NOT NULL,
    team_id text NOT NULL,
    source text DEFAULT 'workos'::text NOT NULL,
    CONSTRAINT team_sso_domains_domain_check CHECK (((domain = lower(domain)) AND (length(domain) BETWEEN 3 AND 253))),
    CONSTRAINT team_sso_domains_pkey PRIMARY KEY (domain)
);
CREATE INDEX team_sso_domains_team ON paperboat.team_sso_domains USING btree (team_id);

CREATE TABLE paperboat.team_topic_base (
    team_id text NOT NULL,
    topic text NOT NULL,
    generation bigint NOT NULL,
    CONSTRAINT team_topic_base_pkey PRIMARY KEY (team_id, topic)
);

CREATE TABLE paperboat.team_topic_bumps (
    id bigint GENERATED ALWAYS AS IDENTITY,
    team_id text NOT NULL,
    topic text NOT NULL,
    CONSTRAINT team_topic_bumps_pkey PRIMARY KEY (id)
);
CREATE INDEX team_topic_bumps_team ON paperboat.team_topic_bumps USING btree (team_id, topic);

CREATE TABLE paperboat.team_write_fence (
);

CREATE TABLE paperboat.team_write_fence_00 (
);

CREATE TABLE paperboat.team_write_fence_01 (
);

CREATE TABLE paperboat.team_write_fence_02 (
);

CREATE TABLE paperboat.team_write_fence_03 (
);

CREATE TABLE paperboat.team_write_fence_04 (
);

CREATE TABLE paperboat.team_write_fence_05 (
);

CREATE TABLE paperboat.team_write_fence_06 (
);

CREATE TABLE paperboat.team_write_fence_07 (
);

CREATE TABLE paperboat.team_write_fence_08 (
);

CREATE TABLE paperboat.team_write_fence_09 (
);

CREATE TABLE paperboat.team_write_fence_10 (
);

CREATE TABLE paperboat.team_write_fence_11 (
);

CREATE TABLE paperboat.team_write_fence_12 (
);

CREATE TABLE paperboat.team_write_fence_13 (
);

CREATE TABLE paperboat.team_write_fence_14 (
);

CREATE TABLE paperboat.team_write_fence_15 (
);

CREATE TABLE paperboat.teams (
    team_id text NOT NULL,
    owner_account text NOT NULL,
    generation bigint NOT NULL,
    deleted_at timestamp with time zone,
    suspended boolean DEFAULT false NOT NULL,
    suspended_at timestamp with time zone,
    suspended_by text,
    display_name text,
    approve_new_machines boolean DEFAULT true NOT NULL,
    allow_private_access boolean DEFAULT false NOT NULL,
    workos_organization_id text,
    sso_required boolean DEFAULT false NOT NULL,
    sso_session_seconds integer,
    sso_jit boolean DEFAULT false NOT NULL,
    directory_mapped_only boolean DEFAULT false NOT NULL,
    env_names_listable boolean DEFAULT true NOT NULL,
    recording_admins_only boolean DEFAULT false NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    allow_private_accounts boolean DEFAULT false NOT NULL,
    CONSTRAINT team_display_name_valid CHECK (((display_name IS NULL) OR ((octet_length(display_name) BETWEEN 1 AND 128) AND (display_name !~ '[[:cntrl:]]'::text)))),
    CONSTRAINT teams_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT teams_personal_workspace_reserved CHECK ((team_id <> 'personal'::text)),
    CONSTRAINT teams_sso_required_session CHECK (((NOT sso_required) OR (sso_session_seconds IS NOT NULL))),
    CONSTRAINT teams_sso_session_seconds_check CHECK (((sso_session_seconds IS NULL) OR (sso_session_seconds > 0))),
    CONSTRAINT teams_suspension_state CHECK (((suspended AND (suspended_at IS NOT NULL) AND (suspended_by IS NOT NULL)) OR ((NOT suspended) AND (suspended_at IS NULL) AND (suspended_by IS NULL)))),
    CONSTRAINT teams_pkey PRIMARY KEY (team_id),
    CONSTRAINT teams_workos_organization_id_key UNIQUE (workos_organization_id)
);
CREATE INDEX teams_newest ON paperboat.teams USING btree (created_at DESC, team_id DESC);

CREATE TABLE paperboat.workspace_names (
    workspace text NOT NULL,
    name text NOT NULL,
    machine_id text,
    service_id text,
    CONSTRAINT workspace_names_check CHECK (((machine_id IS NULL) <> (service_id IS NULL))),
    CONSTRAINT workspace_names_pkey PRIMARY KEY (workspace, name),
    CONSTRAINT workspace_names_machine_id_key UNIQUE (machine_id),
    CONSTRAINT workspace_names_service_id_key UNIQUE (service_id)
);

CREATE TABLE paperboat.workspace_policies (
    id bigserial NOT NULL,
    team_id text,
    owner_account text,
    version bigint NOT NULL,
    source text NOT NULL,
    digest text NOT NULL,
    allow_private_access boolean DEFAULT false NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_by text,
    updated_with_api_token text,
    message text DEFAULT ''::text NOT NULL,
    updated_with_recipe text,
    terminal_sharing text DEFAULT 'anyone'::text NOT NULL,
    CONSTRAINT workspace_policies_check CHECK (((team_id IS NULL) <> (owner_account IS NULL))),
    CONSTRAINT workspace_policies_check1 CHECK (((team_id IS NOT NULL) OR (NOT allow_private_access))),
    CONSTRAINT workspace_policies_version_check CHECK ((version BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT workspace_policies_pkey PRIMARY KEY (id)
);
CREATE UNIQUE INDEX workspace_policies_team ON paperboat.workspace_policies USING btree (team_id) WHERE (team_id IS NOT NULL);
CREATE UNIQUE INDEX workspace_policies_owner ON paperboat.workspace_policies USING btree (owner_account) WHERE (owner_account IS NOT NULL);

CREATE TABLE paperboat.workspace_policy_groups (
    policy_id bigint NOT NULL,
    group_name text NOT NULL,
    account_id text NOT NULL,
    CONSTRAINT workspace_policy_groups_pkey PRIMARY KEY (policy_id, group_name, account_id)
);

CREATE TABLE paperboat.workspace_policy_rules (
    policy_id bigint NOT NULL,
    rule integer NOT NULL,
    deny boolean NOT NULL,
    subject_kind text NOT NULL,
    subject_id text NOT NULL,
    target_kind text NOT NULL,
    target_id text NOT NULL,
    action text NOT NULL,
    ports int4range NOT NULL,
    service_machine text,
    service_kind text,
    service_target text,
    service_port integer,
    service_range text,
    CONSTRAINT workspace_policy_rules_rule_check CHECK ((rule >= 0)),
    CONSTRAINT workspace_policy_rules_subject_kind_check CHECK ((subject_kind = ANY (ARRAY['all'::text, 'role'::text, 'account'::text, 'group'::text]))),
    CONSTRAINT workspace_policy_rules_target_kind_check CHECK ((target_kind = ANY (ARRAY['all_machines'::text, 'machine'::text, 'tag'::text, 'preview'::text, 'tunnel'::text, 'env'::text, 'service'::text, 'machine_services'::text, 'all_services'::text])))
);
CREATE INDEX workspace_policy_rules_target ON paperboat.workspace_policy_rules USING btree (policy_id, action, target_kind, target_id);
CREATE INDEX workspace_policy_rules_deny ON paperboat.workspace_policy_rules USING btree (policy_id, action) WHERE deny;

CREATE TABLE paperboat.workspace_policy_tags (
    policy_id bigint NOT NULL,
    tag text NOT NULL,
    machine_id text NOT NULL,
    CONSTRAINT workspace_policy_tags_pkey PRIMARY KEY (policy_id, tag, machine_id)
);
CREATE INDEX workspace_policy_tags_machine ON paperboat.workspace_policy_tags USING btree (machine_id);

CREATE TABLE paperboat.workspace_policy_versions (
    policy_id bigint NOT NULL,
    version bigint NOT NULL,
    kind text NOT NULL,
    source text NOT NULL,
    digest text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    author text,
    api_token text,
    message text DEFAULT ''::text NOT NULL,
    gained integer DEFAULT 0 NOT NULL,
    lost integer DEFAULT 0 NOT NULL,
    recipe text,
    CONSTRAINT workspace_policy_versions_kind_check CHECK ((kind = ANY (ARRAY['migrated'::text, 'saved'::text, 'restored'::text, 'rewritten'::text]))),
    CONSTRAINT workspace_policy_versions_pkey PRIMARY KEY (policy_id, version)
);

-- Functions

CREATE FUNCTION paperboat.check_named_operator_actor() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE actor text := to_jsonb(NEW)->>TG_ARGV[0];
BEGIN
 IF actor IS NOT NULL
    AND NOT EXISTS (SELECT 1 FROM paperboat.operator_accounts WHERE id=actor)
    AND NOT EXISTS (SELECT 1 FROM paperboat.users WHERE id=actor) THEN
  RAISE EXCEPTION 'unknown actor identity' USING ERRCODE='23503';
 END IF;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.cleanup_team_folder() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 PERFORM paperboat.queue_storage_cleanup(paperboat.workspace_folder(OLD.team_id));
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.end_added_by_targets_of_deleted_bindings() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 DELETE FROM paperboat.workspace_policy_tags t USING paperboat.workspace_policies p, deleted d
 WHERE d.resource_kind = 'machine' AND p.team_id = d.team_id AND t.policy_id = p.id AND t.machine_id = d.resource_id AND starts_with(t.tag, 'added-by:');
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.end_changed_preview_handovers() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 PERFORM stop_permanent_preview(h.preview_id) FROM preview_handovers h JOIN preview_leases p ON p.id = h.preview_id
 WHERE h.tunnel_id IN (SELECT resource_id FROM changed WHERE resource_kind = 'tunnel')
  AND h.created_xid <> pg_current_xact_id()::text::bigint AND p.terminal_state = 'active';
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.end_exit_offers_of_deleted_bindings() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 DELETE FROM paperboat.machine_exit_offers o USING deleted d WHERE d.resource_kind = 'machine' AND o.machine_id = d.resource_id AND o.team_id = d.team_id;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.end_services_of_unshared_machine() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 IF EXISTS(SELECT 1 FROM user_machines m WHERE m.id = NEW.resource_id AND m.owner_team_id = NEW.team_id) THEN RETURN NULL; END IF;
 DELETE FROM machine_port_names WHERE machine_id = NEW.resource_id AND owner_team_id = NEW.team_id;
 DELETE FROM machine_front_desks WHERE machine_id = NEW.resource_id AND workspace = NEW.team_id;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.end_team_config_sync() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 DELETE FROM paperboat.team_config_syncs WHERE machine_id = NEW.resource_id AND team_id = NEW.team_id;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.grant_counts(g paperboat.team_resource_grants) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN NOT g.automatic OR NOT EXISTS(SELECT 1 FROM user_machines m
  WHERE m.id = CASE g.resource_kind WHEN 'tunnel' THEN (SELECT t.created_by_host_id FROM tunnels t WHERE t.id = g.resource_id)
    WHEN 'lazy_policy' THEN (SELECT p.machine_id FROM lazy_access_policies p WHERE p.id = g.resource_id) END
   AND m.owner_team_id = g.team_id AND isempty(workspace_policy_ports(g.account_id, g.team_id, m.id, 'tunnel_manage')));
END
$$;

CREATE FUNCTION paperboat.keep_added_by_targets() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 IF NEW.active THEN
  INSERT INTO workspace_policy_tags(policy_id, tag, machine_id)
  SELECT p.id, a.tag, m.id FROM workspace_policies p JOIN user_machines m ON m.id = NEW.resource_id
  CROSS JOIN LATERAL (SELECT 'added-by:user:#' || m.user_id AS tag
   UNION ALL SELECT 'added-by:' || g.group_name FROM workspace_policy_groups g WHERE g.policy_id = p.id AND g.account_id = m.user_id
    AND (starts_with(g.group_name, 'group:') OR g.group_name = 'unlisted:')) a
  WHERE p.team_id = NEW.team_id
   AND (EXISTS(SELECT 1 FROM workspace_policy_rules r WHERE r.policy_id = p.id AND r.target_kind = 'tag' AND r.target_id = a.tag)
    OR position('"' || a.tag || '"' IN p.source) > 0) -- config_sync names it: those rules have no rows
  ON CONFLICT DO NOTHING;
 ELSE
  DELETE FROM workspace_policy_tags t USING workspace_policies p
  WHERE p.id = t.policy_id AND p.team_id = NEW.team_id AND t.machine_id = NEW.resource_id AND starts_with(t.tag, 'added-by:');
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.keep_team_topics(teams text[], accounts text[]) RETURNS void
    LANGUAGE sql
    AS $$
 INSERT INTO paperboat.account_topic_bumps(account_id, topic, amount)
 SELECT u.id, t.topic, sum(t.n) + 1000 FROM unnest(teams, accounts) gone(team_id, account_id)
  JOIN paperboat.users u ON u.id = gone.account_id
  JOIN (SELECT team_id, topic, generation AS n FROM paperboat.team_topic_base
        UNION ALL SELECT team_id, topic, 1 FROM paperboat.team_topic_bumps) t ON t.team_id = gone.team_id
 GROUP BY u.id, t.topic;
$$;

CREATE FUNCTION paperboat.machines_audience_accounts(wanted text[], told text[] DEFAULT '{}'::text[]) RETURNS text[]
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (WITH held AS (
   SELECT own.owner_team_id AS team_id, own.id AS machine_id FROM paperboat.user_machines own WHERE own.id = ANY (wanted) AND own.owner_team_id <> ALL (told)
   UNION
   SELECT b.team_id, b.resource_id FROM paperboat.team_resource_bindings b
    WHERE b.resource_kind = 'machine' AND b.resource_id = ANY (wanted) AND b.active AND b.team_id <> ALL (told))
  SELECT coalesce(array_agg(DISTINCT audience.account_id), '{}'::text[]) FROM (
   SELECT own.user_id AS account_id FROM paperboat.user_machines own WHERE own.id = ANY (wanted) AND own.owner_team_id IS NULL
   UNION
   SELECT member.account_id FROM paperboat.teams t JOIN paperboat.team_members member ON member.team_id = t.team_id AND member.active
    WHERE t.team_id IN (SELECT team_id FROM held) AND (t.owner_account = member.account_id OR member.role = 'admin')
   UNION
   SELECT allowed.account_id FROM held CROSS JOIN LATERAL paperboat.workspace_policy_audience(held.team_id, held.machine_id) AS allowed(account_id)
  ) audience);
END $$;

CREATE FUNCTION paperboat.notify_deleted_binding_carriers() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF EXISTS(SELECT 1 FROM deleted WHERE resource_kind='machine') THEN
  PERFORM pg_notify('machine_events', 'carrier:');
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_binding_host_peer_network() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE binding_row paperboat.team_resource_bindings;
BEGIN
  binding_row := CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
  IF binding_row.resource_kind = 'machine' THEN
    PERFORM paperboat.publish_machine_topic(ARRAY[binding_row.resource_id], 'peer_network');
    PERFORM paperboat.publish_machine_topic(ARRAY[binding_row.resource_id], 'machine_access');
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_binding_hosts_peer_network() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE hosts text[];
BEGIN
 IF TG_OP = 'DELETE' THEN
  hosts := ARRAY(SELECT DISTINCT resource_id FROM old_bindings WHERE resource_kind='machine');
 ELSE
  hosts := ARRAY(SELECT DISTINCT resource_id FROM new_bindings WHERE resource_kind='machine');
 END IF;
 IF cardinality(hosts) > 0 THEN
  PERFORM paperboat.publish_machine_topic(hosts, 'peer_network');
  PERFORM paperboat.publish_machine_topic(hosts, 'machine_access');
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_binding_members() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
  changed_teams text[];
BEGIN
  IF TG_OP = 'INSERT' THEN
    changed_teams := ARRAY(SELECT DISTINCT team_id FROM new_bindings WHERE resource_kind = 'machine');
  ELSIF TG_OP = 'DELETE' THEN
    changed_teams := ARRAY(SELECT DISTINCT team_id FROM old_bindings WHERE resource_kind = 'machine');
  ELSE
    changed_teams := ARRAY(SELECT DISTINCT c.team_id FROM (
      SELECT team_id, resource_kind, resource_id, active, generation FROM new_bindings WHERE resource_kind = 'machine'
      EXCEPT SELECT team_id, resource_kind, resource_id, active, generation FROM old_bindings WHERE resource_kind = 'machine') c);
  END IF;
  PERFORM paperboat.publish_team_topics(changed_teams, ARRAY['inventory', 'machine_access']);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_grant_host_peer_network() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE grant_row paperboat.team_resource_grants;
BEGIN
  grant_row := CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
  IF grant_row.resource_kind = 'machine' THEN
    PERFORM paperboat.publish_machine_topic(ARRAY[grant_row.resource_id], 'peer_network');
    PERFORM paperboat.publish_machine_topic(ARRAY[grant_row.resource_id], 'machine_access');
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_machine_access_grant() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(ARRAY[NEW.machine_id], 'machine_access');
  PERFORM paperboat.publish_machines_audience(ARRAY[NEW.machine_id], 'inventory');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_machine_binding_recording_policy() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(ARRAY[NEW.resource_id], 'recording_policy');
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_peer_policy_team_members() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE teams text[]; accounts text[];
BEGIN
  -- Changed rows: each side's versions the other side lacks (team_id or account_id may change too).
  SELECT array_agg(DISTINCT team_id), array_agg(DISTINCT 'account:' || account_id) INTO teams, accounts FROM (
    (SELECT team_id, account_id, active, role, membership_generation, sso_exempt FROM new_rows
     EXCEPT SELECT team_id, account_id, active, role, membership_generation, sso_exempt FROM old_rows)
    UNION
    (SELECT team_id, account_id, active, role, membership_generation, sso_exempt FROM old_rows
     EXCEPT SELECT team_id, account_id, active, role, membership_generation, sso_exempt FROM new_rows)) changed;
  IF teams IS NOT NULL THEN
    PERFORM paperboat.publish_peer_policy(paperboat.peer_policy_team_keys(teams) || accounts);
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_peer_policy_team_row() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_peer_policy(paperboat.peer_policy_team_keys(ARRAY[coalesce(NEW.team_id, OLD.team_id)]) || ARRAY['account:' || OLD.owner_account, 'account:' || NEW.owner_account]);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_peer_policy_workspace() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM paperboat.publish_peer_policy(paperboat.peer_policy_workspace_keys(ARRAY(SELECT DISTINCT policy_id FROM new_rows)));
  ELSIF TG_OP = 'DELETE' THEN
    PERFORM paperboat.publish_peer_policy(paperboat.peer_policy_workspace_keys(ARRAY(SELECT DISTINCT policy_id FROM old_rows)));
  ELSE
    PERFORM paperboat.publish_peer_policy(paperboat.peer_policy_workspace_keys(ARRAY(SELECT policy_id FROM new_rows UNION SELECT policy_id FROM old_rows)));
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_peer_policy_workspace_row() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_peer_policy(
    CASE WHEN coalesce(NEW.team_id, OLD.team_id) IS NOT NULL THEN paperboat.peer_policy_team_keys(ARRAY[NEW.team_id, OLD.team_id]) ELSE '{}'::text[] END
    || ARRAY['account:' || NEW.owner_account, 'account:' || OLD.owner_account]);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_personal_policy_peer_network() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  -- machine_access too: the machines re-read which managed SSH certificates they must refuse.
  PERFORM paperboat.publish_machine_topic(ARRAY(SELECT m.id FROM paperboat.user_machines m WHERE m.user_id=NEW.owner_account
    AND m.owner_team_id IS NULL AND m.deleted_at IS NULL AND m.revoked_at IS NULL), topic)
  FROM unnest(ARRAY['peer_network','machine_access']) topic;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_team_access_session_topics(machine_ids text[]) RETURNS void
    LANGUAGE sql
    AS $$
 WITH bumped AS (
  INSERT INTO paperboat.machine_topic_generations(machine_id,topic,generation,updated_at)
  SELECT m.id,topic,1,now() FROM paperboat.user_machines m CROSS JOIN unnest(ARRAY['machine_access','peer_network']) topic
  WHERE m.id = ANY (machine_ids) ORDER BY m.id,topic
  ON CONFLICT (machine_id,topic) DO UPDATE SET generation=paperboat.machine_topic_generations.generation+1,updated_at=now()
  RETURNING machine_id)
 SELECT pg_notify('machine_events',machine_id) FROM (SELECT DISTINCT machine_id FROM bumped) b;
$$;

CREATE FUNCTION paperboat.publish_team_members_inventory(wanted_team text) RETURNS void
    LANGUAGE sql
    AS $$
 SELECT paperboat.publish_team_topics(ARRAY[wanted_team], ARRAY['inventory', 'machine_access', 'machine_services']);
$$;

CREATE FUNCTION paperboat.publish_team_members_peer_network() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE wanted text;
BEGIN
  -- Each trigger has only its own transition table, so the query naming the other one never runs.
  IF TG_OP = 'INSERT' THEN
    FOR wanted IN SELECT DISTINCT team_id FROM new_rows LOOP
      PERFORM paperboat.publish_team_hosts_peer_network(wanted);
    END LOOP;
  ELSE
    FOR wanted IN SELECT DISTINCT team_id FROM old_rows LOOP
      PERFORM paperboat.publish_team_hosts_peer_network(wanted);
    END LOOP;
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_team_members_peer_network_update() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE wanted text;
BEGIN
  FOR wanted IN
    SELECT team_id FROM (
      (SELECT team_id, account_id, active, membership_generation, role, sso_exempt FROM new_rows
       EXCEPT SELECT team_id, account_id, active, membership_generation, role, sso_exempt FROM old_rows)
      UNION
      (SELECT team_id, account_id, active, membership_generation, role, sso_exempt FROM old_rows
       EXCEPT SELECT team_id, account_id, active, membership_generation, role, sso_exempt FROM new_rows)) changed
    GROUP BY team_id
  LOOP
    PERFORM paperboat.publish_team_hosts_peer_network(wanted);
  END LOOP;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_team_members_recording_policy() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM paperboat.publish_team_recording_policy(ARRAY(SELECT DISTINCT team_id FROM new_members));
  ELSIF TG_OP = 'DELETE' THEN
    PERFORM paperboat.publish_team_recording_policy(ARRAY(SELECT DISTINCT team_id FROM old_members));
  ELSE
    PERFORM paperboat.publish_team_recording_policy(ARRAY(SELECT DISTINCT c.team_id FROM (
      SELECT team_id, account_id, active, role FROM new_members
      EXCEPT SELECT team_id, account_id, active, role FROM old_members) c));
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_team_membership() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_account_topic(ARRAY[NEW.account_id], 'inventory');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_team_memberships() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE changed text[];
BEGIN
  IF TG_OP = 'INSERT' THEN
    changed := ARRAY(SELECT DISTINCT account_id FROM new_members);
  ELSIF TG_OP = 'DELETE' THEN
    changed := ARRAY(SELECT DISTINCT account_id FROM old_members);
    PERFORM paperboat.keep_team_topics(array_agg(team_id), array_agg(account_id)) FROM old_members WHERE active;
  ELSE
    changed := ARRAY(SELECT DISTINCT c.account_id FROM (
      SELECT team_id, account_id, active, role FROM new_members
      EXCEPT SELECT team_id, account_id, active, role FROM old_members) c);
    PERFORM paperboat.keep_team_topics(array_agg(gone.team_id), array_agg(gone.account_id)) FROM (
      SELECT team_id, account_id FROM old_members WHERE active
      EXCEPT SELECT team_id, account_id FROM new_members WHERE active) gone;
  END IF;
  PERFORM paperboat.publish_account_topic(changed, 'inventory');
  PERFORM paperboat.publish_account_topic(changed, 'machine_access');
  IF TG_OP <> 'INSERT' THEN
    PERFORM paperboat.publish_machine_topic(ARRAY(SELECT DISTINCT h.machine_id FROM paperboat.managed_ssh_certificate_holders h
      WHERE h.user_id = ANY(changed)), 'machine_access');
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_team_policy_peer_network() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.team_id IS NOT NULL THEN
    PERFORM paperboat.publish_team_hosts_peer_network(NEW.team_id);
    PERFORM paperboat.publish_team_members_inventory(NEW.team_id);
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_team_private_access_setting() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_team_hosts_peer_network(NEW.team_id);
  PERFORM paperboat.publish_team_members_inventory(NEW.team_id);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_team_suspension_members() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_team_topics(ARRAY(SELECT c.team_id FROM (
      SELECT team_id, suspended, deleted_at FROM new_teams EXCEPT SELECT team_id, suspended, deleted_at FROM old_teams) c),
    ARRAY['inventory', 'machine_access']);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_team_suspension_peer_network() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_team_hosts_peer_network(NEW.team_id);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_team_topics(teams text[], topics text[]) RETURNS void
    LANGUAGE sql
    AS $$
 WITH bumped AS (
  INSERT INTO paperboat.team_topic_bumps(team_id, topic)
  SELECT t.team_id, topic FROM paperboat.teams t CROSS JOIN unnest(topics) topic WHERE t.team_id = ANY (teams)
  RETURNING team_id, topic)
 SELECT pg_notify('machine_events', CASE topic WHEN 'machine_updates' THEN 'app:team:' ELSE 'team:' END || team_id),
  CASE WHEN paperboat.topic_invalidates_peer_policy(topic) THEN pg_notify('machine_events', 'policy:team:' || team_id) END
 FROM bumped;
$$;

CREATE FUNCTION paperboat.publish_workspace_policy() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.team_id IS NOT NULL THEN
    PERFORM paperboat.publish_machine_topic(coalesce((SELECT array_agg(resource_id) FROM paperboat.team_resource_bindings
      WHERE team_id = NEW.team_id AND resource_kind = 'machine' AND active), '{}'::text[]), 'machine_access');
  END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_workspace_policy_recording_policy() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.team_id IS NOT NULL THEN
    PERFORM paperboat.publish_team_recording_policy(ARRAY[NEW.team_id]);
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.recipe_reach_allows(recipe text, machine text, capability text, port integer) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM recipes t
  JOIN recipe_reach_rules r ON r.recipe_id = t.id
  LEFT JOIN workspace_policies p ON (t.team_id IS NOT NULL AND p.team_id = t.team_id) OR (t.team_id IS NULL AND p.owner_account = t.account_id)
  WHERE t.id = recipe AND t.revoked_at IS NULL AND r.action = capability AND (recipe_reach_allows.port IS NULL OR r.ports @> recipe_reach_allows.port)
   AND (r.target_kind = 'all_machines'
     OR (r.target_kind = 'machine' AND r.target_id = machine)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine))))
 OR (capability = 'private_access' AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND n.scope = 'machine' AND n.kind = 'port'
   AND n.port = recipe_reach_allows.port AND recipe_reach_allows_service(recipe, n.id, n.port)));
$$;

CREATE FUNCTION paperboat.record_company_signin(team text, account text) RETURNS boolean
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE refused boolean := NOT team_member_sso_ok(team, account);
BEGIN
 UPDATE team_members m SET sso_verified_at=now() FROM teams t
  WHERE t.team_id=team AND t.deleted_at IS NULL AND m.team_id=t.team_id AND m.account_id=account AND m.active;
 IF NOT FOUND THEN RETURN false; END IF;
 IF refused THEN
  PERFORM publish_team_hosts_peer_network(team);
  PERFORM publish_account_topic(ARRAY[account], 'peer_network');
 END IF;
 PERFORM publish_account_topic(ARRAY[account], 'machine_access');
 RETURN true;
END $$;

CREATE FUNCTION paperboat.record_saml_domains() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 INSERT INTO saml_domains(domain) SELECT DISTINCT lower(d->>'domain') FROM jsonb_array_elements(NEW.domains) d
  WHERE d->>'state'='verified' ORDER BY 1 ON CONFLICT DO NOTHING;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.record_team_sso_signin(organization text, account text, email text) RETURNS SETOF text
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 INSERT INTO team_jit_requests(team_id, account_id)
 SELECT t.team_id, account FROM teams t JOIN team_sso_domains d ON d.team_id=t.team_id
 WHERE t.workos_organization_id=organization AND t.sso_jit AND t.deleted_at IS NULL
  AND d.domain=lower(split_part(email, '@', 2))
  AND NOT EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=t.team_id AND m.account_id=account AND m.active)
 ON CONFLICT(team_id, account_id) DO UPDATE SET signed_in_at=now();
 RETURN QUERY SELECT t.team_id FROM teams t WHERE t.workos_organization_id=organization AND t.deleted_at IS NULL
  AND record_company_signin(t.team_id, account);
END $$;

CREATE FUNCTION paperboat.revoke_invalid_team_machine_access_bindings() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE affected_teams text[];
BEGIN
 IF TG_OP = 'DELETE' THEN
  affected_teams := ARRAY(SELECT DISTINCT team_id FROM old_bindings);
 ELSE
  affected_teams := ARRAY(SELECT DISTINCT team_id FROM new_bindings);
 END IF;
 IF cardinality(affected_teams) = 0 THEN RETURN NULL; END IF;
 UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='machine_permission_revoked'
 WHERE a.state='active' AND a.team_id = ANY(affected_teams) AND (EXISTS(
  SELECT 1 FROM unnest(a.capabilities) capability
  WHERE CASE WHEN a.machine_service_source_kind IS NOT NULL THEN NOT machine_service_session_allowed(a.id) WHEN a.team_id IS NOT NULL THEN NOT login_team_machine_capability_allowed(a.cli_client_session_id,a.user_id,a.team_id,a.user_machine_id,capability)
   ELSE NOT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=a.user_machine_id AND m.user_id=a.user_id AND m.owner_team_id IS NULL AND m.revoked_at IS NULL AND m.deleted_at IS NULL) END)
 OR EXISTS(SELECT 1 FROM user_machines m WHERE m.id=a.user_machine_id AND
  (m.state IN ('revoked','disconnected','deleted')
   OR (a.capabilities && ARRAY['terminal','exec'] AND NOT m.configured_capabilities @> ARRAY['terminal_host'])
   OR ('managed_ssh'=ANY(a.capabilities) AND NOT m.configured_capabilities @> ARRAY['ssh_host'])
   OR ('files'=ANY(a.capabilities) AND NOT m.configured_capabilities @> ARRAY['file_receive']))));
 -- Whoever watches a terminal its owner shared: their access ends with the owner's, whichever team it is shared in.
 IF TG_OP = 'DELETE' THEN
   UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='terminal_session_permission_revoked',
    helper_revoked_at=CASE WHEN a.credential_kind='control_plane_signed' THEN now() ELSE a.helper_revoked_at END
   WHERE a.state='active' AND a.terminal_role IN ('viewer','interactive') AND a.user_machine_id IN (SELECT resource_id FROM old_bindings WHERE resource_kind='machine')
    AND login_terminal_session_role(a.cli_client_session_id,a.user_id,a.terminal_session_id) IS DISTINCT FROM a.terminal_role;
 ELSE
   UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='terminal_session_permission_revoked',
    helper_revoked_at=CASE WHEN a.credential_kind='control_plane_signed' THEN now() ELSE a.helper_revoked_at END
   WHERE a.state='active' AND a.terminal_role IN ('viewer','interactive') AND a.user_machine_id IN (SELECT resource_id FROM new_bindings WHERE resource_kind='machine')
    AND login_terminal_session_role(a.cli_client_session_id,a.user_id,a.terminal_session_id) IS DISTINCT FROM a.terminal_role;
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.revoke_invalid_terminal_session_access_bindings() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF TG_OP = 'DELETE' THEN
  UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='terminal_session_permission_revoked'
  FROM (SELECT DISTINCT team_id, resource_id FROM old_bindings WHERE resource_kind='terminal_session') p
  WHERE a.state='active' AND a.terminal_role IN ('viewer','interactive') AND a.team_id=p.team_id AND a.terminal_session_id=p.resource_id
   AND terminal_session_role(a.user_id,a.terminal_session_id) IS DISTINCT FROM a.terminal_role;
 ELSE
  UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='terminal_session_permission_revoked'
  FROM (SELECT team_id, resource_id FROM old_bindings WHERE resource_kind='terminal_session'
        UNION SELECT team_id, resource_id FROM new_bindings WHERE resource_kind='terminal_session') p
  WHERE a.state='active' AND a.terminal_role IN ('viewer','interactive') AND a.team_id=p.team_id AND a.terminal_session_id=p.resource_id
   AND terminal_session_role(a.user_id,a.terminal_session_id) IS DISTINCT FROM a.terminal_role;
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.team_host_acts(team text, machine text, to_everyone boolean) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $_$
#variable_conflict use_column
BEGIN
 RETURN (SELECT team_paid_entitled($1) AND EXISTS(
  SELECT 1 FROM user_machines m
  JOIN teams t ON t.team_id = m.owner_team_id AND t.deleted_at IS NULL AND NOT t.suspended
  JOIN team_resource_bindings b ON b.team_id = t.team_id AND b.resource_kind = 'machine' AND b.resource_id = m.id AND b.active
  JOIN workspace_policies w ON w.team_id = t.team_id
  CROSS JOIN LATERAL (SELECT min(p.account_id) AS account_id FROM team_members p JOIN users u ON u.id = p.account_id AND u.status = 'active'
   WHERE p.team_id = t.team_id AND p.active
   GROUP BY CASE WHEN p.account_id = t.owner_account THEN 'owner' ELSE p.role END,
    ARRAY(SELECT g.group_name FROM workspace_policy_groups g WHERE g.policy_id = w.id AND g.account_id = p.account_id ORDER BY 1),
    CASE WHEN EXISTS(SELECT 1 FROM workspace_policy_rules r WHERE r.policy_id = w.id AND r.subject_kind = 'account' AND r.subject_id = p.account_id) THEN p.account_id END) p
  WHERE m.id = $2 AND t.team_id = $1 AND m.deleted_at IS NULL AND m.revoked_at IS NULL
   AND NOT isempty(workspace_policy_ports(p.account_id, t.team_id, m.id, 'tunnel_manage'))
   AND (NOT $3 OR NOT workspace_rule_denies(p.account_id, t.team_id, m.id, 'public_tunnel'))));
END
$_$;

CREATE FUNCTION paperboat.team_machine_bound_for(actor text, team text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT team_paid_entitled(team) AND EXISTS (
  SELECT 1 FROM teams t JOIN team_members member USING(team_id)
  JOIN team_resource_bindings b USING(team_id)
  JOIN user_machines m ON m.id=b.resource_id
  WHERE t.team_id=team AND t.deleted_at IS NULL AND member.account_id=actor AND member.active
   AND b.resource_kind='machine' AND b.active AND m.id=machine AND m.revoked_at IS NULL AND m.deleted_at IS NULL
   AND ((m.owner_team_id IS NULL AND b.owner_account=m.user_id) OR m.owner_team_id=t.team_id))
  AND team_member_sso_ok(team, actor));
END
$$;

CREATE FUNCTION paperboat.team_machine_capability_allowed(actor text, team text, machine text, capability text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT capability=ANY(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access'])
  AND team_machine_bound_for(actor, team, machine)
  AND NOT isempty(workspace_policy_ports(actor, team, machine, capability)));
END
$$;

CREATE FUNCTION paperboat.team_machine_port_allowed(actor text, team text, machine text, port integer) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT port BETWEEN 1 AND 65535 AND team_machine_bound_for(actor, team, machine)
  AND workspace_policy_ports(actor, team, machine, 'private_access') @> port;
$$;

CREATE FUNCTION paperboat.team_machine_reached(actor text, team text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT team_machine_bound_for(actor, team, machine) AND (
  EXISTS(SELECT 1 FROM unnest(ARRAY['private_access','inspect','replay','recording_view']) cap
   WHERE NOT isempty(workspace_policy_ports(actor, team, machine, cap)))
  OR EXISTS(SELECT 1 FROM machine_exit_offers o WHERE o.machine_id = machine AND o.team_id = team AND team_exit_node_allowed(actor, team, o.machine_id))
  OR EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND (n.scope = 'machine' OR n.kind <> 'port') AND service_reach_allowed(actor, team, n.id, NULL))));
END
$$;

CREATE FUNCTION paperboat.team_member_gone() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE left_teams text[];
BEGIN
 IF TG_OP = 'DELETE' THEN
  SELECT array_agg(DISTINCT team_id) INTO left_teams FROM old_rows WHERE active;
 ELSE
  SELECT array_agg(DISTINCT o.team_id) INTO left_teams FROM old_rows o JOIN new_rows n USING (team_id, account_id) WHERE o.active AND NOT n.active;
 END IF;
 IF left_teams IS NULL THEN RETURN NULL; END IF;
 PERFORM paperboat.tunnel_access_changed(ARRAY(
  SELECT t.id FROM paperboat.tunnels t WHERE t.owner_team_id = ANY (left_teams) AND t.deleted_at IS NULL AND t.access_mode <> 'public'
  UNION SELECT v.resource_id FROM paperboat.browser_viewer_policies v WHERE v.resource_kind = 'tunnel' AND v.team_id = ANY (left_teams)
  -- Shared with the team: somebody who left may have made an access key of it.
  UNION SELECT b.resource_id FROM paperboat.team_resource_bindings b WHERE b.resource_kind = 'tunnel' AND b.active AND b.team_id = ANY (left_teams)));
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.team_member_ids_with_permission(wanted_team text, permission text) RETURNS SETOF text
    LANGUAGE sql STABLE
    AS $$
SELECT t.owner_account
FROM paperboat.teams t
JOIN paperboat.users u ON u.id=t.owner_account AND u.status='active'
WHERE t.team_id=wanted_team AND t.deleted_at IS NULL
  AND paperboat.team_role_allows('owner', permission)
UNION
SELECT m.account_id
FROM paperboat.teams t
JOIN paperboat.team_members m ON m.team_id=t.team_id AND m.active AND m.account_id<>t.owner_account
JOIN paperboat.users u ON u.id=m.account_id AND u.status='active'
WHERE t.team_id=wanted_team AND t.deleted_at IS NULL
  AND paperboat.team_role_allows(m.role, permission)
ORDER BY 1
$$;

CREATE FUNCTION paperboat.team_member_sso_ok(team text, account text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
DECLARE asked text := coalesce(current_setting('paperboat.credential', true), ''); used text;
BEGIN
 IF split_part(asked, ' ', 1) IS DISTINCT FROM account THEN
  RETURN (SELECT coalesce((SELECT NOT t.sso_required OR t.owner_account=account OR m.sso_exempt
    OR m.sso_verified_at > now() - make_interval(secs => t.sso_session_seconds)
   FROM teams t JOIN team_members m ON m.team_id=t.team_id AND m.account_id=account AND m.active
   WHERE t.team_id=team), false));
 END IF;
 used := split_part(asked, ' ', 2);
 RETURN (SELECT coalesce((SELECT NOT EXISTS(SELECT 1 FROM team_agents a WHERE a.team_id=team AND a.consent_id=used AND a.removed_at IS NOT NULL)
   AND (NOT t.sso_required OR t.owner_account=account OR m.sso_exempt
    OR EXISTS(SELECT 1 FROM api_tokens k WHERE k.id=used AND k.team_id=team AND k.account_id=account AND k.sso_approved_at IS NOT NULL)
    OR EXISTS(SELECT 1 FROM team_agents a WHERE a.team_id=team AND a.consent_id=used AND a.account_id=account AND a.approved_at IS NOT NULL))
  FROM teams t JOIN team_members m ON m.team_id=t.team_id AND m.account_id=account AND m.active
  WHERE t.team_id=team), false));
END
$$;

CREATE FUNCTION paperboat.team_role_allows(role text, permission text) RETURNS boolean
    LANGUAGE sql IMMUTABLE
    AS $$
SELECT CASE permission
    WHEN 'team.read' THEN role IN ('owner', 'admin', 'billing', 'auditor', 'member')
    WHEN 'members.manage' THEN role IN ('owner', 'admin')
    WHEN 'settings.manage' THEN role IN ('owner', 'admin')
    WHEN 'security.manage' THEN role IN ('owner', 'admin')
    WHEN 'audit.read' THEN role IN ('owner', 'admin', 'auditor')
    WHEN 'audit.stream' THEN role IN ('owner', 'admin')
    WHEN 'billing.manage' THEN role IN ('owner', 'billing')
    WHEN 'team.own' THEN role = 'owner'
    ELSE false
END
$$;

CREATE FUNCTION paperboat.team_signed_in(team text, account text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS(SELECT 1 FROM teams t JOIN team_members m ON m.team_id=t.team_id AND m.account_id=account AND m.active
  WHERE t.team_id=team AND t.sso_required AND m.sso_verified_at > now() - make_interval(secs => t.sso_session_seconds))
$$;

CREATE FUNCTION paperboat.workspace_policy_audience(team text, machine text) RETURNS SETOF text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH p AS (SELECT id, allow_private_access FROM workspace_policies WHERE team_id = team),
 caps(action) AS (SELECT unnest(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access','exit_node','inspect','replay','recording_view','machine_manage'])),
 targeted AS (
  SELECT r.*, false AS service FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id JOIN caps USING (action)
  WHERE r.target_kind = 'machine' AND r.target_id = machine
  UNION ALL
  SELECT r.*, false FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id JOIN caps USING (action)
  WHERE r.target_kind = 'all_machines'
  UNION ALL
  SELECT r.*, false FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id JOIN caps USING (action)
  WHERE r.target_kind = 'tag'
   AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine)
  UNION ALL
  SELECT r.*, true FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = 'private_access' AND NOT r.deny AND (r.target_kind = 'machine_services' AND r.target_id = machine
   OR r.target_kind IN ('service', 'all_services') AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND n.owner_team_id = team AND (n.scope = 'machine' OR n.kind <> 'port')
    AND (r.target_kind = 'all_services' OR n.id = r.target_id)))
 ), members AS (
  SELECT member.account_id, CASE WHEN t.owner_account = member.account_id THEN 'owner' ELSE member.role END AS role
  FROM teams t JOIN team_members member USING (team_id)
  WHERE t.team_id = team AND member.active
 ), matching AS (
  SELECT a.account_id, r.action, r.service, r.deny, r.ports FROM targeted r JOIN members a ON
      r.subject_kind = 'all'
   OR (r.subject_kind = 'account' AND r.subject_id = a.account_id)
   OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
   OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = a.account_id))
 ), granted AS (
  SELECT account_id, action,
   coalesce(range_agg(ports) FILTER (WHERE NOT deny), '{}'::int4multirange)
    - coalesce(range_agg(ports) FILTER (WHERE deny), '{}'::int4multirange) AS ports
  FROM matching GROUP BY account_id, action, service
 )
 SELECT DISTINCT account_id FROM granted
 WHERE NOT isempty(ports) AND (action <> 'private_access' OR coalesce((SELECT allow_private_access FROM p), false));
$$;

CREATE FUNCTION paperboat.workspace_policy_denies(actor text, team text, machine text, capability text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN EXISTS(SELECT 1 FROM workspace_policies w
  JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = capability AND r.deny
  WHERE w.team_id = team
   AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id = team AND b.resource_kind = 'machine' AND b.resource_id = machine AND b.active)
   AND (r.target_kind = 'all_machines'
     OR (r.target_kind = 'machine' AND r.target_id = machine)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = w.id AND tg.tag = r.target_id AND tg.machine_id = machine)))
   AND (r.subject_kind = 'all' OR EXISTS(SELECT 1 FROM teams t JOIN team_members m ON m.team_id = t.team_id AND m.account_id = actor AND m.active
    WHERE t.team_id = team AND (
     (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = CASE WHEN t.owner_account = actor THEN 'owner' ELSE m.role END OR (r.subject_id = 'admin' AND t.owner_account = actor)))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = w.id AND g.group_name = r.subject_id AND g.account_id = actor))))));
END
$$;

CREATE FUNCTION paperboat.workspace_policy_ports(actor text, team text, machine text, capability text) RETURNS int4multirange
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN capability = 'private_access' AND NOT coalesce((SELECT allow_private_access FROM workspace_policies WHERE team_id = team), false)
  THEN '{}'::int4multirange ELSE workspace_policy_rule_ports(actor, team, machine, capability) END);
END
$$;

CREATE FUNCTION paperboat.workspace_policy_resource_allowed(actor text, team text, kind text, resource text, wanted text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH p AS (SELECT id FROM workspace_policies WHERE team_id = team),
 actor_role AS (
  SELECT CASE WHEN t.owner_account = actor THEN 'owner' ELSE member.role END AS role
  FROM teams t JOIN team_members member USING (team_id)
  WHERE t.team_id = team AND member.account_id = actor AND member.active
 ), res AS (
  SELECT account_id AS owner, owner_machine_id AS machine FROM preview_leases WHERE kind = 'preview' AND id = resource
  UNION ALL
  SELECT tunnel_maker(id), created_by_host_id FROM tunnels WHERE kind = 'tunnel' AND id = resource
 ), mach AS (
  SELECT m.id, CASE WHEN m.owner_team_id IS NULL THEN m.user_id END AS personal
  FROM user_machines m JOIN res ON m.id = res.machine
  JOIN team_resource_bindings b ON b.team_id = team AND b.resource_kind = 'machine' AND b.resource_id = m.id AND b.active
  WHERE m.deleted_at IS NULL
 ), matching AS (
  SELECT r.deny FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id CROSS JOIN actor_role a
  WHERE r.action = wanted
   AND (r.subject_kind = 'all'
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = p.id AND g.group_name = r.subject_id AND g.account_id = actor)))
   AND ((r.target_kind = kind AND r.target_id = resource)
     OR (kind = 'tunnel' AND r.target_kind = 'preview' AND r.target_id = (SELECT h.preview_id FROM preview_handovers h WHERE h.tunnel_id = resource))
     OR EXISTS(SELECT 1 FROM mach WHERE r.target_kind = 'all_machines'
       OR (r.target_kind = 'machine' AND r.target_id = mach.id)
       OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = mach.id))))
 )
 SELECT wanted IN ('inspect', 'replay') AND kind IN ('preview', 'tunnel') AND EXISTS(SELECT 1 FROM actor_role)
  AND (EXISTS(SELECT 1 FROM res WHERE owner = actor) OR EXISTS(SELECT 1 FROM mach WHERE personal = actor)
    OR (EXISTS(SELECT 1 FROM matching WHERE NOT deny) AND NOT EXISTS(SELECT 1 FROM matching WHERE deny)));
$$;

CREATE FUNCTION paperboat.workspace_policy_rule_ports(actor text, team text, machine text, capability text) RETURNS int4multirange
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN machine_policy_denies(actor, machine, capability) THEN '{}'::int4multirange ELSE (
 WITH p AS (SELECT id FROM workspace_policies WHERE team_id = team),
 actor_role AS (
  SELECT CASE WHEN t.owner_account = actor THEN 'owner' ELSE member.role END AS role
  FROM teams t JOIN team_members member USING (team_id)
  WHERE t.team_id = team AND member.account_id = actor AND member.active
 ), targeted AS (
  SELECT r.* FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = capability AND r.target_kind = 'machine' AND r.target_id = machine
  UNION ALL
  SELECT r.* FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = capability AND r.target_kind = 'all_machines'
  UNION ALL
  SELECT r.* FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = capability AND r.target_kind = 'tag'
   AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine)
 ), matching AS (
  SELECT r.deny, r.ports FROM targeted r CROSS JOIN actor_role a
  WHERE r.subject_kind = 'all'
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = actor))
 )
 SELECT coalesce((SELECT range_agg(ports) FROM matching WHERE NOT deny), '{}'::int4multirange)
      - coalesce((SELECT range_agg(ports) FROM matching WHERE deny), '{}'::int4multirange)
 ) END);
END
$$;

CREATE FUNCTION paperboat.workspace_publisher_host_capability_allowed(actor text, team text, machine text, capability text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 IF team IS NOT NULL AND actor = machine THEN
  RETURN capability = 'tunnel_manage' AND team_host_acts(team, machine, false);
 END IF;
 RETURN (SELECT capability=ANY(ARRAY['preview_manage','tunnel_manage'])
 AND EXISTS(SELECT 1 FROM users WHERE id=actor AND status='active') AND NOT machine_policy_denies(actor, machine, capability) AND CASE WHEN team IS NULL THEN EXISTS(
  SELECT 1 FROM user_machines m WHERE m.id=machine AND m.user_id=actor AND m.owner_team_id IS NULL
   AND m.deleted_at IS NULL AND m.revoked_at IS NULL
 ) ELSE EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) JOIN user_machines m ON m.id=machine
 WHERE t.team_id=team AND t.deleted_at IS NULL AND NOT t.suspended AND member.account_id=actor AND member.active
 AND team_member_sso_ok(t.team_id,actor)
 AND ((m.user_id=actor AND m.owner_team_id IS NULL AND m.deleted_at IS NULL AND m.revoked_at IS NULL)
 OR team_machine_capability_allowed(actor,team,machine,capability))) END);
END
$$;

CREATE FUNCTION paperboat.workspace_rule_denies(actor text, team text, machine text, capability text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $_$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(
  SELECT 1 FROM workspace_policies w
  JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = $4 AND r.deny
  JOIN teams t ON t.team_id = w.team_id
  LEFT JOIN team_members p ON p.team_id = t.team_id AND p.account_id = $1 AND p.active
  CROSS JOIN LATERAL (SELECT CASE WHEN t.owner_account = $1 THEN 'owner' ELSE p.role END AS role) a
  WHERE w.team_id = $2
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = $1)
     OR (r.subject_kind = 'role' AND a.role IS NOT NULL AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = w.id AND g.group_name = r.subject_id AND g.account_id = $1)))
   AND (r.target_kind = 'all_machines' OR (r.target_kind = 'machine' AND r.target_id = $3)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = w.id AND tg.tag = r.target_id AND tg.machine_id = $3)))));
END
$_$;

CREATE FUNCTION paperboat.workspace_sees_item(actor text, team text, kind text, id text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE workspace_sees_item.kind
  WHEN 'machine' THEN EXISTS(SELECT 1 FROM user_machines m WHERE m.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN m.user_id = actor AND m.owner_team_id IS NULL
    ELSE m.owner_team_id = team OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id = team AND b.resource_kind = 'machine' AND b.resource_id = m.id AND b.active) END)
   OR team IS NULL AND EXISTS(SELECT 1 FROM phones p WHERE p.id = workspace_sees_item.id AND p.user_id = actor)
  WHEN 'terminal' THEN EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN s.owner_account = actor AND s.owner_team_id IS NULL
    ELSE s.owner_team_id = team OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id = team AND b.resource_kind = 'terminal_session' AND b.resource_id = s.id AND b.active)
     OR EXISTS(SELECT 1 FROM terminal_browser_access_policies p WHERE p.terminal_session_id = s.id AND p.audience = 'team' AND p.team_id = team) END)
  WHEN 'preview' THEN EXISTS(SELECT 1 FROM preview_leases p WHERE p.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN p.account_id = actor AND p.owner_team_id IS NULL
    ELSE p.owner_team_id = team OR p.owner_team_id IS NULL AND preview_bound_to_team(team, p.id, p.account_id) END)
  WHEN 'tunnel' THEN EXISTS(SELECT 1 FROM tunnels t WHERE t.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN t.account_id = actor AND t.owner_team_id IS NULL
    ELSE t.owner_team_id = team OR t.owner_team_id IS NULL AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id = team AND b.resource_kind = 'tunnel' AND b.resource_id = t.id AND b.owner_account = t.account_id AND b.active) END)
  WHEN 'service' THEN EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN n.owner_account_id = actor ELSE n.owner_team_id = team END)
  WHEN 'recording' THEN EXISTS(SELECT 1 FROM session_recordings r WHERE r.id = workspace_sees_item.id AND r.team_id = coalesce(team, 'personal:' || actor))
  WHEN 'inbox_request' THEN EXISTS(SELECT 1 FROM team_inbox_requests r WHERE r.request_id = workspace_sees_item.id AND r.team_id = team)
  ELSE true END;
$$;

-- Views

CREATE VIEW paperboat.account_topic_generations AS
 SELECT account_id, topic, sum(generation)::bigint AS generation FROM (
  SELECT account_id, topic, generation FROM paperboat.account_topic_base
  UNION ALL
  SELECT account_id, topic, amount FROM paperboat.account_topic_bumps
  UNION ALL
  SELECT m.account_id, t.topic, t.generation FROM paperboat.team_members m JOIN paperboat.team_topic_base t ON t.team_id = m.team_id WHERE m.active
  UNION ALL
  SELECT m.account_id, t.topic, 1::bigint FROM paperboat.team_members m JOIN paperboat.team_topic_bumps t ON t.team_id = m.team_id WHERE m.active
  UNION ALL
  SELECT u.id, t.topic, t.generation FROM paperboat.users u CROSS JOIN paperboat.team_topic_base t WHERE t.team_id = ''
  UNION ALL
  SELECT u.id, t.topic, 1::bigint FROM paperboat.users u CROSS JOIN paperboat.team_topic_bumps t WHERE t.team_id = '') parts
 GROUP BY account_id, topic;

-- Triggers

CREATE TRIGGER record_saml_domains AFTER INSERT OR UPDATE OF domains, connections ON paperboat.team_identity_state FOR EACH ROW WHEN ((new.connections @> '[{"state": "active"}]'::jsonb)) EXECUTE FUNCTION paperboat.record_saml_domains();
CREATE TRIGGER team_machine_access_grant AFTER DELETE OR UPDATE ON paperboat.team_machine_grants FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_invalid_team_machine_access();
CREATE TRIGGER team_machine_grants_publish AFTER INSERT OR UPDATE ON paperboat.team_machine_grants FOR EACH ROW EXECUTE FUNCTION paperboat.publish_machine_access_grant();
CREATE TRIGGER peer_policy_delete AFTER DELETE ON paperboat.team_members REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_teams();
CREATE TRIGGER peer_policy_insert AFTER INSERT ON paperboat.team_members REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_teams();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.team_members REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_team_members();
CREATE TRIGGER team_machine_access_membership AFTER DELETE OR UPDATE ON paperboat.team_members FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_invalid_team_machine_access();
CREATE TRIGGER team_member_deleted_tells_edges AFTER DELETE ON paperboat.team_members REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.team_member_gone();
CREATE TRIGGER team_member_gone_tells_edges AFTER UPDATE ON paperboat.team_members REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.team_member_gone();
CREATE TRIGGER team_members_notify_carriers AFTER UPDATE OF active ON paperboat.team_members FOR EACH ROW WHEN ((old.active IS DISTINCT FROM new.active)) EXECUTE FUNCTION paperboat.notify_all_carriers();
CREATE TRIGGER team_members_notify_carriers_delete AFTER DELETE ON paperboat.team_members FOR EACH STATEMENT EXECUTE FUNCTION paperboat.notify_all_carriers();
CREATE TRIGGER team_members_publish_delete AFTER DELETE ON paperboat.team_members REFERENCING OLD TABLE AS old_members FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_memberships();
CREATE TRIGGER team_members_publish_insert AFTER INSERT ON paperboat.team_members REFERENCING NEW TABLE AS new_members FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_memberships();
CREATE TRIGGER team_members_publish_peer_network_delete AFTER DELETE ON paperboat.team_members REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_members_peer_network();
CREATE TRIGGER team_members_publish_peer_network_insert AFTER INSERT ON paperboat.team_members REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_members_peer_network();
CREATE TRIGGER team_members_publish_peer_network_update AFTER UPDATE ON paperboat.team_members REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_members_peer_network_update();
CREATE TRIGGER team_members_publish_recording_policy_delete AFTER DELETE ON paperboat.team_members REFERENCING OLD TABLE AS old_members FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_members_recording_policy();
CREATE TRIGGER team_members_publish_recording_policy_insert AFTER INSERT ON paperboat.team_members REFERENCING NEW TABLE AS new_members FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_members_recording_policy();
CREATE TRIGGER team_members_publish_recording_policy_update AFTER UPDATE ON paperboat.team_members REFERENCING OLD TABLE AS old_members NEW TABLE AS new_members FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_members_recording_policy();
CREATE TRIGGER team_members_publish_update AFTER UPDATE ON paperboat.team_members REFERENCING OLD TABLE AS old_members NEW TABLE AS new_members FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_memberships();
CREATE TRIGGER terminal_access_membership AFTER DELETE OR UPDATE ON paperboat.team_members FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_invalid_terminal_session_access();
CREATE TRIGGER added_by_targets AFTER INSERT OR UPDATE OF active ON paperboat.team_resource_bindings FOR EACH ROW WHEN ((new.resource_kind = 'machine'::text)) EXECUTE FUNCTION paperboat.keep_added_by_targets();
CREATE TRIGGER added_by_targets_of_deleted AFTER DELETE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS deleted FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_added_by_targets_of_deleted_bindings();
CREATE TRIGGER end_team_config_sync AFTER UPDATE OF active ON paperboat.team_resource_bindings FOR EACH ROW WHEN (((new.resource_kind = 'machine'::text) AND (NOT new.active))) EXECUTE FUNCTION paperboat.end_team_config_sync();
CREATE TRIGGER peer_policy_delete AFTER DELETE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_teams();
CREATE TRIGGER peer_policy_insert AFTER INSERT ON paperboat.team_resource_bindings REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_teams();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_teams();
CREATE TRIGGER team_binding_delete_ends_exit_offer AFTER DELETE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS deleted FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_exit_offers_of_deleted_bindings();
CREATE TRIGGER team_binding_delete_ends_preview_handover AFTER DELETE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_changed_preview_handovers();
CREATE TRIGGER team_binding_end_ends_exit_offer AFTER UPDATE OF active ON paperboat.team_resource_bindings FOR EACH ROW WHEN (((old.resource_kind = 'machine'::text) AND old.active AND (NOT new.active))) EXECUTE FUNCTION paperboat.end_exit_offers();
CREATE TRIGGER team_binding_update_ends_preview_handover AFTER UPDATE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_changed_preview_handovers();
CREATE TRIGGER team_machine_access_binding_delete AFTER DELETE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS old_bindings FOR EACH STATEMENT EXECUTE FUNCTION paperboat.revoke_invalid_team_machine_access_bindings();
CREATE TRIGGER team_machine_access_binding_update AFTER UPDATE ON paperboat.team_resource_bindings REFERENCING NEW TABLE AS new_bindings FOR EACH STATEMENT EXECUTE FUNCTION paperboat.revoke_invalid_team_machine_access_bindings();
CREATE TRIGGER team_resource_bindings_end_services AFTER UPDATE OF active ON paperboat.team_resource_bindings FOR EACH ROW WHEN ((old.active AND (NOT new.active) AND (new.resource_kind = 'machine'::text))) EXECUTE FUNCTION paperboat.end_services_of_unshared_machine();
CREATE TRIGGER team_resource_bindings_notify_carriers AFTER UPDATE ON paperboat.team_resource_bindings FOR EACH ROW WHEN (((old.resource_kind = 'machine'::text) AND (old.active IS DISTINCT FROM new.active))) EXECUTE FUNCTION paperboat.notify_all_carriers();
CREATE TRIGGER team_resource_bindings_notify_carriers_delete AFTER DELETE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS deleted FOR EACH STATEMENT EXECUTE FUNCTION paperboat.notify_deleted_binding_carriers();
CREATE TRIGGER team_resource_bindings_publish_host_peer_network_delete AFTER DELETE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS old_bindings FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_binding_hosts_peer_network();
CREATE TRIGGER team_resource_bindings_publish_host_peer_network_insert AFTER INSERT ON paperboat.team_resource_bindings REFERENCING NEW TABLE AS new_bindings FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_binding_hosts_peer_network();
CREATE TRIGGER team_resource_bindings_publish_host_peer_network_update AFTER UPDATE OF active, generation ON paperboat.team_resource_bindings FOR EACH ROW WHEN (((old.active, old.generation) IS DISTINCT FROM (new.active, new.generation))) EXECUTE FUNCTION paperboat.publish_binding_host_peer_network();
CREATE TRIGGER team_resource_bindings_publish_members_delete AFTER DELETE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS old_bindings FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_binding_members();
CREATE TRIGGER team_resource_bindings_publish_members_insert AFTER INSERT ON paperboat.team_resource_bindings REFERENCING NEW TABLE AS new_bindings FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_binding_members();
CREATE TRIGGER team_resource_bindings_publish_members_update AFTER UPDATE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS old_bindings NEW TABLE AS new_bindings FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_binding_members();
CREATE TRIGGER team_resource_bindings_publish_recording_policy AFTER INSERT OR UPDATE OF active ON paperboat.team_resource_bindings FOR EACH ROW WHEN ((new.resource_kind = 'machine'::text)) EXECUTE FUNCTION paperboat.publish_machine_binding_recording_policy();
CREATE TRIGGER terminal_access_binding_delete AFTER DELETE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS old_bindings FOR EACH STATEMENT EXECUTE FUNCTION paperboat.revoke_invalid_terminal_session_access_bindings();
CREATE TRIGGER terminal_access_binding_update AFTER UPDATE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS old_bindings NEW TABLE AS new_bindings FOR EACH STATEMENT EXECUTE FUNCTION paperboat.revoke_invalid_terminal_session_access_bindings();
CREATE TRIGGER peer_policy_delete AFTER DELETE ON paperboat.team_resource_grants REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_teams();
CREATE TRIGGER peer_policy_insert AFTER INSERT ON paperboat.team_resource_grants REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_teams();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.team_resource_grants REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_teams();
CREATE TRIGGER team_grant_delete_ends_preview_handover AFTER DELETE ON paperboat.team_resource_grants REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_changed_preview_handovers();
CREATE TRIGGER team_grant_update_ends_preview_handover AFTER UPDATE ON paperboat.team_resource_grants REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_changed_preview_handovers();
CREATE TRIGGER team_resource_grants_publish_host_peer_network_insert AFTER INSERT OR DELETE ON paperboat.team_resource_grants FOR EACH ROW EXECUTE FUNCTION paperboat.publish_grant_host_peer_network();
CREATE TRIGGER team_resource_grants_publish_host_peer_network_update AFTER UPDATE OF active, permission, generation ON paperboat.team_resource_grants FOR EACH ROW WHEN (((old.active IS DISTINCT FROM new.active) OR (old.permission IS DISTINCT FROM new.permission) OR (old.generation IS DISTINCT FROM new.generation))) EXECUTE FUNCTION paperboat.publish_grant_host_peer_network();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE OR UPDATE OF suspended, deleted_at, owner_account, allow_private_access, generation ON paperboat.teams FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_team_row();
CREATE TRIGGER team_machine_access_team AFTER DELETE OR UPDATE ON paperboat.teams FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_invalid_team_machine_access();
CREATE TRIGGER teams_notify_carriers AFTER UPDATE OF deleted_at, suspended ON paperboat.teams FOR EACH ROW WHEN (((old.deleted_at, old.suspended) IS DISTINCT FROM (new.deleted_at, new.suspended))) EXECUTE FUNCTION paperboat.notify_all_carriers();
CREATE TRIGGER teams_operator_suspension_actor BEFORE INSERT OR UPDATE OF suspended_by ON paperboat.teams FOR EACH ROW EXECUTE FUNCTION paperboat.check_named_operator_actor('suspended_by');
CREATE TRIGGER teams_publish_owner_and_sso AFTER UPDATE OF owner_account, sso_required, sso_session_seconds ON paperboat.teams FOR EACH ROW WHEN (((old.owner_account, old.sso_required, old.sso_session_seconds) IS DISTINCT FROM (new.owner_account, new.sso_required, new.sso_session_seconds))) EXECUTE FUNCTION paperboat.publish_team_private_access_setting();
CREATE TRIGGER teams_publish_private_access_setting AFTER UPDATE OF allow_private_access ON paperboat.teams FOR EACH ROW WHEN ((old.allow_private_access IS DISTINCT FROM new.allow_private_access)) EXECUTE FUNCTION paperboat.publish_team_private_access_setting();
CREATE TRIGGER teams_publish_suspension_members AFTER UPDATE ON paperboat.teams REFERENCING OLD TABLE AS old_teams NEW TABLE AS new_teams FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_suspension_members();
CREATE TRIGGER teams_publish_suspension_peer_network AFTER UPDATE OF suspended, deleted_at ON paperboat.teams FOR EACH ROW WHEN (((old.suspended, old.deleted_at) IS DISTINCT FROM (new.suspended, new.deleted_at))) EXECUTE FUNCTION paperboat.publish_team_suspension_peer_network();
CREATE TRIGGER teams_storage_cleanup AFTER UPDATE OF deleted_at ON paperboat.teams FOR EACH ROW WHEN (((old.deleted_at IS NULL) AND (new.deleted_at IS NOT NULL))) EXECUTE FUNCTION paperboat.cleanup_team_folder();
CREATE TRIGGER terminal_access_team AFTER DELETE OR UPDATE ON paperboat.teams FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_invalid_terminal_session_access();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE OR UPDATE ON paperboat.workspace_policies FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_workspace_row();
CREATE TRIGGER workspace_policies_first_publish_recording_policy AFTER INSERT ON paperboat.workspace_policies FOR EACH ROW EXECUTE FUNCTION paperboat.publish_workspace_policy_recording_policy();
CREATE TRIGGER workspace_policies_personal_peer_network AFTER INSERT OR UPDATE OF version ON paperboat.workspace_policies FOR EACH ROW WHEN ((new.team_id IS NULL)) EXECUTE FUNCTION paperboat.publish_personal_policy_peer_network();
CREATE TRIGGER workspace_policies_publish AFTER INSERT OR UPDATE OF version ON paperboat.workspace_policies FOR EACH ROW EXECUTE FUNCTION paperboat.publish_workspace_policy();
CREATE TRIGGER workspace_policies_publish_peer_network AFTER UPDATE OF version ON paperboat.workspace_policies FOR EACH ROW WHEN ((old.version IS DISTINCT FROM new.version)) EXECUTE FUNCTION paperboat.publish_team_policy_peer_network();
CREATE TRIGGER workspace_policies_publish_recording_policy AFTER UPDATE OF version ON paperboat.workspace_policies FOR EACH ROW WHEN ((old.version IS DISTINCT FROM new.version)) EXECUTE FUNCTION paperboat.publish_workspace_policy_recording_policy();
CREATE TRIGGER workspace_policies_revoke_access AFTER UPDATE OF version ON paperboat.workspace_policies FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_invalid_team_machine_access();
CREATE TRIGGER peer_policy_delete AFTER DELETE ON paperboat.workspace_policy_groups REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_workspace();
CREATE TRIGGER peer_policy_insert AFTER INSERT ON paperboat.workspace_policy_groups REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_workspace();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.workspace_policy_groups REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_workspace();
CREATE TRIGGER peer_policy_delete AFTER DELETE ON paperboat.workspace_policy_rules REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_workspace();
CREATE TRIGGER peer_policy_insert AFTER INSERT ON paperboat.workspace_policy_rules REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_workspace();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.workspace_policy_rules REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_workspace();
CREATE TRIGGER peer_policy_delete AFTER DELETE ON paperboat.workspace_policy_tags REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_workspace();
CREATE TRIGGER peer_policy_insert AFTER INSERT ON paperboat.workspace_policy_tags REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_workspace();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.workspace_policy_tags REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_workspace();

-- +goose StatementEnd
