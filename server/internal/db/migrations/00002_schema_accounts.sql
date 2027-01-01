-- Accounts, sign-in and sessions.

-- +goose Up
-- +goose StatementBegin

SET LOCAL check_function_bodies = false; -- a function may name tables and functions that come later

-- Tables

CREATE TABLE paperboat.access_keys (
    id text NOT NULL,
    token_hash bytea NOT NULL,
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    name text NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    last_used_at timestamp with time zone,
    CONSTRAINT access_keys_name_check CHECK ((char_length(name) BETWEEN 1 AND 64)),
    CONSTRAINT access_keys_resource_kind_check CHECK ((resource_kind = ANY (ARRAY['tunnel'::text, 'preview'::text]))),
    CONSTRAINT access_keys_token_hash_check CHECK ((octet_length(token_hash) = 32)),
    CONSTRAINT access_keys_pkey PRIMARY KEY (id),
    CONSTRAINT access_keys_token_hash_key UNIQUE (token_hash),
    CONSTRAINT access_keys_resource_kind_resource_id_name_key UNIQUE (resource_kind, resource_id, name)
);
CREATE INDEX access_keys_created_by ON paperboat.access_keys USING btree (created_by);

CREATE TABLE paperboat.account_deletion_jobs (
    id text NOT NULL,
    user_id text NOT NULL,
    kind text NOT NULL,
    target text NOT NULL,
    recipient text DEFAULT ''::text NOT NULL,
    state text DEFAULT 'queued'::text NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    last_error text DEFAULT ''::text NOT NULL,
    next_attempt_at timestamp with time zone DEFAULT now() NOT NULL,
    lease_until timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    completed_at timestamp with time zone,
    CONSTRAINT account_deletion_jobs_attempts_check CHECK ((attempts >= 0)),
    CONSTRAINT account_deletion_jobs_kind_check CHECK ((kind = ANY (ARRAY['workos_user'::text, 'stripe_subscription'::text, 'stripe_cancel_at_period_end'::text, 'confirmation_mail'::text, 'audit_chunks'::text]))),
    CONSTRAINT account_deletion_jobs_state_check CHECK ((state = ANY (ARRAY['queued'::text, 'done'::text, 'failed'::text]))),
    CONSTRAINT account_deletion_jobs_pkey PRIMARY KEY (id),
    CONSTRAINT account_deletion_jobs_user_id_kind_target_key UNIQUE (user_id, kind, target)
);
CREATE INDEX account_deletion_jobs_due ON paperboat.account_deletion_jobs USING btree (next_attempt_at, id) WHERE (state = 'queued'::text);
CREATE INDEX account_deletion_jobs_finished ON paperboat.account_deletion_jobs USING btree (COALESCE(completed_at, created_at)) WHERE (state <> 'queued'::text);

CREATE TABLE paperboat.account_e2ee_keys (
    key_id text NOT NULL,
    user_id text NOT NULL,
    public_key bytea NOT NULL,
    fingerprint bytea NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    cli_client_session_id text,
    user_machine_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone,
    revocation_reason text,
    CONSTRAINT account_e2ee_keys_check CHECK (((revoked_at IS NULL) = (revocation_reason IS NULL))),
    CONSTRAINT account_e2ee_keys_check1 CHECK (((revoked_at IS NULL) OR (revoked_at >= created_at))),
    CONSTRAINT account_e2ee_keys_fingerprint_check CHECK ((octet_length(fingerprint) = 32)),
    CONSTRAINT account_e2ee_keys_generation_check CHECK ((generation > 0)),
    CONSTRAINT account_e2ee_keys_key_id_check CHECK ((key_id ~ '^aek_[A-Za-z0-9_-]{16,128}$'::text)),
    CONSTRAINT account_e2ee_keys_public_key_check CHECK ((octet_length(public_key) = 32)),
    CONSTRAINT account_e2ee_keys_revocation_reason_check CHECK (((revocation_reason IS NULL) OR (revocation_reason = ANY (ARRAY['machine_removed'::text, 'key_compromise'::text, 'account_revoked'::text])))),
    CONSTRAINT account_e2ee_keys_fingerprint_key UNIQUE (fingerprint)
);
ALTER TABLE paperboat.account_e2ee_keys
    ADD CONSTRAINT account_e2ee_keys_pkey PRIMARY KEY (key_id);
ALTER TABLE paperboat.account_e2ee_keys
    ADD CONSTRAINT account_e2ee_keys_public_key_key UNIQUE (public_key);
ALTER TABLE paperboat.account_e2ee_keys
    ADD CONSTRAINT account_e2ee_keys_user_id_fingerprint_key UNIQUE (user_id, fingerprint);
ALTER TABLE paperboat.account_e2ee_keys
    ADD CONSTRAINT account_e2ee_keys_user_id_key_id_key UNIQUE (user_id, key_id);
CREATE UNIQUE INDEX account_e2ee_keys_cli_session_unique ON paperboat.account_e2ee_keys USING btree (cli_client_session_id) WHERE (cli_client_session_id IS NOT NULL);
CREATE INDEX account_e2ee_keys_machine_idx ON paperboat.account_e2ee_keys USING btree (user_machine_id) WHERE (user_machine_id IS NOT NULL);
CREATE INDEX account_e2ee_keys_user_active_idx ON paperboat.account_e2ee_keys USING btree (user_id, created_at, key_id) WHERE (revoked_at IS NULL);

CREATE TABLE paperboat.account_e2ee_roots (
    user_id text NOT NULL,
    public_key bytea NOT NULL,
    fingerprint bytea NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone,
    CONSTRAINT account_e2ee_roots_check CHECK (((revoked_at IS NULL) OR (revoked_at >= created_at))),
    CONSTRAINT account_e2ee_roots_fingerprint_check CHECK ((octet_length(fingerprint) = 32)),
    CONSTRAINT account_e2ee_roots_generation_check CHECK ((generation > 0)),
    CONSTRAINT account_e2ee_roots_public_key_check CHECK ((octet_length(public_key) = 32)),
    CONSTRAINT account_e2ee_roots_fingerprint_key UNIQUE (fingerprint)
);
ALTER TABLE paperboat.account_e2ee_roots
    ADD CONSTRAINT account_e2ee_roots_pkey PRIMARY KEY (user_id);
ALTER TABLE paperboat.account_e2ee_roots
    ADD CONSTRAINT account_e2ee_roots_public_key_key UNIQUE (public_key);

CREATE TABLE paperboat.account_topic_base (
    account_id text NOT NULL,
    topic text NOT NULL,
    generation bigint NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT account_topic_generations_generation_check CHECK ((generation > 0)),
    CONSTRAINT account_topic_generations_topic_check CHECK ((topic = ANY (ARRAY['machine_access'::text, 'peer_network'::text, 'previews'::text, 'tunnels'::text, 'config'::text, 'inventory'::text, 'machine_services'::text, 'private_routes'::text, 'preview_routes'::text, 'tunnel_routes'::text, 'machine_updates'::text, 'presence'::text]))),
    CONSTRAINT account_topic_generations_pkey PRIMARY KEY (account_id, topic)
);

CREATE TABLE paperboat.account_topic_bumps (
    id bigint GENERATED ALWAYS AS IDENTITY,
    account_id text NOT NULL,
    topic text NOT NULL,
    amount bigint DEFAULT 1 NOT NULL,
    CONSTRAINT account_topic_bumps_topic_check CHECK ((topic = ANY (ARRAY['machine_access'::text, 'peer_network'::text, 'previews'::text, 'tunnels'::text, 'config'::text, 'inventory'::text, 'machine_services'::text, 'private_routes'::text, 'preview_routes'::text, 'tunnel_routes'::text, 'machine_updates'::text, 'presence'::text]))),
    CONSTRAINT account_topic_bumps_pkey PRIMARY KEY (id)
);
CREATE INDEX account_topic_bumps_account_topic ON paperboat.account_topic_bumps USING btree (account_id, topic);

CREATE TABLE paperboat.agent_clients (
    client_id text NOT NULL,
    name text NOT NULL,
    redirect_uris text[] NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    connected_at timestamp with time zone,
    CONSTRAINT agent_clients_name_check CHECK ((char_length(name) BETWEEN 1 AND 128)),
    CONSTRAINT agent_clients_redirect_uris_check CHECK ((cardinality(redirect_uris) BETWEEN 1 AND 10)),
    CONSTRAINT agent_clients_pkey PRIMARY KEY (client_id)
);
CREATE INDEX agent_clients_unused ON paperboat.agent_clients USING btree (created_at) WHERE (connected_at IS NULL);

CREATE TABLE paperboat.agent_consents (
    id text NOT NULL,
    client_id text NOT NULL,
    redirect_uri text NOT NULL,
    state text NOT NULL,
    code_challenge text NOT NULL,
    user_id text,
    code_hash bytea,
    used_at timestamp with time zone,
    expires_at timestamp with time zone NOT NULL,
    write_toolsets text[] DEFAULT '{}'::text[] NOT NULL,
    CONSTRAINT agent_consents_check CHECK (((user_id IS NULL) = (code_hash IS NULL))),
    CONSTRAINT agent_consents_code_hash_check CHECK ((octet_length(code_hash) = 32)),
    CONSTRAINT agent_consents_pkey PRIMARY KEY (id),
    CONSTRAINT agent_consents_code_hash_key UNIQUE (code_hash)
);
CREATE INDEX agent_consents_client ON paperboat.agent_consents USING btree (client_id);
CREATE INDEX agent_consents_user ON paperboat.agent_consents USING btree (user_id);
CREATE INDEX agent_consents_expires ON paperboat.agent_consents USING btree (expires_at);

CREATE TABLE paperboat.agent_tokens (
    token_hash bytea NOT NULL,
    kind text NOT NULL,
    consent_id text NOT NULL,
    user_id text NOT NULL,
    client_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    used_at timestamp with time zone,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT agent_tokens_kind_check CHECK ((kind = ANY (ARRAY['access'::text, 'refresh'::text]))),
    CONSTRAINT agent_tokens_token_hash_check CHECK ((octet_length(token_hash) = 32)),
    CONSTRAINT agent_tokens_pkey PRIMARY KEY (token_hash)
);
CREATE INDEX agent_tokens_consent ON paperboat.agent_tokens USING btree (consent_id);
CREATE INDEX agent_tokens_user ON paperboat.agent_tokens USING btree (user_id, client_id);
CREATE INDEX agent_tokens_client ON paperboat.agent_tokens USING btree (client_id);
CREATE INDEX agent_tokens_expires ON paperboat.agent_tokens USING btree (expires_at);

CREATE TABLE paperboat.api_token_create_requests (
    account_id text NOT NULL,
    idempotency_key text NOT NULL,
    request_hash bytea NOT NULL,
    token_id text NOT NULL,
    secret_ciphertext bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT api_token_create_requests_idempotency_key_check CHECK ((idempotency_key ~ '^[A-Za-z0-9_-]{8,128}$'::text)),
    CONSTRAINT api_token_create_requests_pkey PRIMARY KEY (account_id, idempotency_key)
);
CREATE INDEX api_token_create_requests_created ON paperboat.api_token_create_requests USING btree (created_at);

CREATE TABLE paperboat.api_token_refusals (
    token_id text NOT NULL,
    reason text NOT NULL,
    said_at timestamp with time zone NOT NULL,
    waiting bigint DEFAULT 0 NOT NULL,
    CONSTRAINT api_token_refusals_reason_check CHECK ((char_length(reason) BETWEEN 1 AND 64)),
    CONSTRAINT api_token_refusals_pkey PRIMARY KEY (token_id, reason)
);

CREATE TABLE paperboat.api_token_scope_rules (
    token_id text NOT NULL,
    entry integer NOT NULL,
    target_kind text NOT NULL,
    target_id text NOT NULL,
    action text NOT NULL,
    ports int4range NOT NULL,
    service_range text,
    CONSTRAINT api_token_scope_rules_entry_check CHECK ((entry >= 0)),
    CONSTRAINT api_token_scope_rules_target_kind_check CHECK ((target_kind = ANY (ARRAY['all_machines'::text, 'machine'::text, 'tag'::text, 'preview'::text, 'tunnel'::text, 'env'::text, 'service'::text, 'machine_services'::text, 'all_services'::text])))
);
CREATE INDEX api_token_scope_rules_lookup ON paperboat.api_token_scope_rules USING btree (token_id, action);

CREATE TABLE paperboat.api_tokens (
    id text NOT NULL,
    account_id text NOT NULL,
    team_id text,
    name text NOT NULL,
    secret_hash bytea NOT NULL,
    scope jsonb,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    last_used_at timestamp with time zone,
    revoked_at timestamp with time zone,
    revoked_by text,
    permissions jsonb DEFAULT '{}'::jsonb NOT NULL,
    sso_approved_at timestamp with time zone,
    CONSTRAINT api_tokens_expiry CHECK ((expires_at > created_at)),
    CONSTRAINT api_tokens_revocation CHECK (((revoked_at IS NULL) = (revoked_by IS NULL))),
    CONSTRAINT api_tokens_scope_array CHECK (((scope IS NULL) OR (jsonb_typeof(scope) = 'array'::text))),
    CONSTRAINT api_tokens_secret_hash_length CHECK ((octet_length(secret_hash) = 32)),
    CONSTRAINT api_tokens_pkey PRIMARY KEY (id),
    CONSTRAINT api_tokens_secret_hash_key UNIQUE (secret_hash)
);
CREATE UNIQUE INDEX api_tokens_live_name ON paperboat.api_tokens USING btree (account_id, COALESCE(team_id, ''::text), name) WHERE (revoked_at IS NULL);
CREATE INDEX api_tokens_workspace ON paperboat.api_tokens USING btree (COALESCE(team_id, ''::text), created_at DESC);

CREATE TABLE paperboat.auth_rate_limits (
    bucket_key text NOT NULL,
    window_start timestamp with time zone NOT NULL,
    request_count integer NOT NULL,
    CONSTRAINT auth_rate_limits_pkey PRIMARY KEY (bucket_key, window_start)
);
CREATE INDEX idx_auth_rate_limits_window ON paperboat.auth_rate_limits USING btree (window_start);

CREATE TABLE paperboat.bans (
    id text NOT NULL,
    subject_kind text NOT NULL,
    subject_id text NOT NULL,
    reason text NOT NULL,
    banned_by text NOT NULL,
    banned_at timestamp with time zone DEFAULT now() NOT NULL,
    canonical_email text,
    workos_subject text,
    subscriptions text DEFAULT 'keep'::text NOT NULL,
    cause_ban_id text,
    lifted_at timestamp with time zone,
    lifted_by text,
    CONSTRAINT bans_check CHECK (((lifted_at IS NULL) = (lifted_by IS NULL))),
    CONSTRAINT bans_reason_check CHECK ((length(reason) BETWEEN 1 AND 128)),
    CONSTRAINT bans_subject_kind_check CHECK ((subject_kind = ANY (ARRAY['user'::text, 'team'::text]))),
    CONSTRAINT bans_subscriptions_check CHECK ((subscriptions = ANY (ARRAY['keep'::text, 'period_end'::text, 'immediate'::text]))),
    CONSTRAINT bans_pkey PRIMARY KEY (id)
);
CREATE UNIQUE INDEX bans_subject_active ON paperboat.bans USING btree (subject_kind, subject_id) WHERE (lifted_at IS NULL);
CREATE INDEX bans_email_active ON paperboat.bans USING btree (canonical_email) WHERE ((lifted_at IS NULL) AND (canonical_email IS NOT NULL));
CREATE INDEX bans_subject_active_workos ON paperboat.bans USING btree (workos_subject) WHERE ((lifted_at IS NULL) AND (workos_subject IS NOT NULL));
CREATE INDEX bans_cause ON paperboat.bans USING btree (cause_ban_id) WHERE (cause_ban_id IS NOT NULL);

CREATE TABLE paperboat.breakglass_runs (
    id text NOT NULL,
    state text NOT NULL,
    operator_id text NOT NULL,
    reason text NOT NULL,
    keep_session_hash bytea,
    floor_version text DEFAULT ''::text NOT NULL,
    preview jsonb NOT NULL,
    stages jsonb NOT NULL,
    last_error text DEFAULT ''::text NOT NULL,
    started_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    CONSTRAINT breakglass_runs_keep_session_hash_check CHECK ((octet_length(keep_session_hash) = 32)),
    CONSTRAINT breakglass_runs_reason_check CHECK ((length(reason) BETWEEN 8 AND 500)),
    CONSTRAINT breakglass_runs_state_check CHECK ((state = ANY (ARRAY['running'::text, 'done'::text, 'cancelled'::text]))),
    CONSTRAINT breakglass_runs_pkey PRIMARY KEY (id)
);
CREATE UNIQUE INDEX breakglass_runs_one_running ON paperboat.breakglass_runs USING btree ((true)) WHERE (state = 'running'::text);

CREATE TABLE paperboat.cli_access_tokens (
    token_hash text NOT NULL,
    cli_client_session_id text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    CONSTRAINT cli_access_tokens_pkey PRIMARY KEY (token_hash)
);
CREATE INDEX idx_cli_access_tokens_session ON paperboat.cli_access_tokens USING btree (cli_client_session_id);
CREATE INDEX cli_access_tokens_expires ON paperboat.cli_access_tokens USING btree (expires_at);

CREATE TABLE paperboat.cli_client_sessions (
    id text NOT NULL,
    user_id text NOT NULL,
    client_id text NOT NULL,
    client_label text NOT NULL,
    device_type text NOT NULL,
    os text NOT NULL,
    scopes text[] NOT NULL,
    state text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    approved_at timestamp with time zone NOT NULL,
    last_used_at timestamp with time zone,
    revoked_at timestamp with time zone,
    revocation_reason text,
    version bigint DEFAULT 1 NOT NULL,
    fresh_e2ee_bootstrap boolean DEFAULT false NOT NULL,
    user_machine_id text,
    api_token_id text,
    recipe_id text,
    installation_hash text,
    app_model text,
    app_os_version text,
    app_version text,
    CONSTRAINT cli_client_sessions_state_check CHECK ((state = ANY (ARRAY['active'::text, 'revoked'::text]))),
    CONSTRAINT cli_client_sessions_pkey PRIMARY KEY (id)
)
WITH (autovacuum_analyze_threshold='5000', autovacuum_analyze_scale_factor='1', autovacuum_vacuum_threshold='2000');
CREATE INDEX cli_client_sessions_user_machine ON paperboat.cli_client_sessions USING btree (user_machine_id, created_at DESC) WHERE (user_machine_id IS NOT NULL);
CREATE INDEX idx_cli_client_sessions_user_created ON paperboat.cli_client_sessions USING btree (user_id, created_at DESC);
CREATE INDEX cli_client_sessions_api_token ON paperboat.cli_client_sessions USING btree (api_token_id) WHERE (api_token_id IS NOT NULL);
CREATE INDEX cli_client_sessions_revoked ON paperboat.cli_client_sessions USING btree (revoked_at) WHERE (revoked_at IS NOT NULL);
CREATE INDEX cli_client_sessions_recipe ON paperboat.cli_client_sessions USING btree (recipe_id) WHERE (recipe_id IS NOT NULL);

CREATE TABLE paperboat.cli_refresh_tokens (
    token_hash text NOT NULL,
    cli_client_session_id text NOT NULL,
    state text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone NOT NULL,
    rotated_at timestamp with time zone,
    revoked_at timestamp with time zone,
    CONSTRAINT cli_refresh_tokens_state_check CHECK ((state = ANY (ARRAY['active'::text, 'rotated'::text, 'revoked'::text]))),
    CONSTRAINT cli_refresh_tokens_pkey PRIMARY KEY (token_hash)
);
CREATE UNIQUE INDEX idx_cli_refresh_tokens_one_active ON paperboat.cli_refresh_tokens USING btree (cli_client_session_id) WHERE (state = 'active'::text);
CREATE INDEX cli_refresh_tokens_session ON paperboat.cli_refresh_tokens USING btree (cli_client_session_id);
CREATE INDEX cli_refresh_tokens_expires ON paperboat.cli_refresh_tokens USING btree (expires_at);

CREATE TABLE paperboat.client_refresh_redemptions (
    token_hash text NOT NULL,
    attempt_hash text NOT NULL,
    cli_client_session_id text NOT NULL,
    response_ciphertext bytea NOT NULL,
    access_expires_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT client_refresh_redemptions_pkey PRIMARY KEY (token_hash)
);
CREATE INDEX client_refresh_redemptions_expiry ON paperboat.client_refresh_redemptions USING btree (expires_at);

CREATE TABLE paperboat.device_grants (
    id text NOT NULL,
    client_id text NOT NULL,
    client_label text NOT NULL,
    device_type text NOT NULL,
    os text NOT NULL,
    scopes text[] NOT NULL,
    device_code_hash text NOT NULL,
    user_code_hash text NOT NULL,
    state text NOT NULL,
    user_id text,
    issued_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    poll_interval_seconds integer NOT NULL,
    next_poll_at timestamp with time zone NOT NULL,
    approved_at timestamp with time zone,
    denied_at timestamp with time zone,
    consumed_at timestamp with time zone,
    created_network_hash text NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    cli_client_session_id text,
    enroll boolean DEFAULT false NOT NULL,
    enrolled_machine_id text,
    requested_workspace text,
    workspace_team_id text,
    installation_hash text,
    CONSTRAINT device_grants_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'approved'::text, 'denied'::text, 'consumed'::text, 'expired'::text]))),
    CONSTRAINT device_grants_device_code_hash_key UNIQUE (device_code_hash)
);
ALTER TABLE paperboat.device_grants
    ADD CONSTRAINT device_grants_pkey PRIMARY KEY (id);
ALTER TABLE paperboat.device_grants
    ADD CONSTRAINT device_grants_user_code_hash_key UNIQUE (user_code_hash);
CREATE INDEX idx_device_grants_expiry ON paperboat.device_grants USING btree (expires_at);
CREATE INDEX device_grants_cli_session ON paperboat.device_grants USING btree (cli_client_session_id) WHERE (cli_client_session_id IS NOT NULL);

CREATE TABLE paperboat.device_token_redemptions (
    grant_id text NOT NULL,
    cli_client_session_id text NOT NULL,
    response_ciphertext bytea NOT NULL,
    access_expires_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT device_token_redemptions_pkey PRIMARY KEY (grant_id)
);
CREATE INDEX device_token_redemptions_expiry ON paperboat.device_token_redemptions USING btree (expires_at);
CREATE INDEX device_token_redemptions_cli_session ON paperboat.device_token_redemptions USING btree (cli_client_session_id);

CREATE TABLE paperboat.github_accounts (
    account_id bigint NOT NULL,
    user_id text NOT NULL,
    login text NOT NULL,
    token_ciphertext bytea NOT NULL,
    refresh_token_ciphertext bytea,
    scopes text[] DEFAULT '{}'::text[] NOT NULL,
    expires_at timestamp with time zone,
    refresh_expires_at timestamp with time zone,
    last_validated_at timestamp with time zone DEFAULT now() NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT github_accounts_account_id_check CHECK ((account_id > 0)),
    CONSTRAINT github_accounts_login_check CHECK ((login <> ''::text)),
    CONSTRAINT github_accounts_pkey PRIMARY KEY (account_id)
);
CREATE INDEX github_accounts_user ON paperboat.github_accounts USING btree (user_id, created_at);

CREATE TABLE paperboat.github_app (
    only_one boolean DEFAULT true NOT NULL,
    app_id bigint NOT NULL,
    slug text NOT NULL,
    name text NOT NULL,
    client_id text NOT NULL,
    client_secret_ciphertext bytea NOT NULL,
    private_key_ciphertext bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT github_app_app_id_check CHECK ((app_id > 0)),
    CONSTRAINT github_app_client_id_check CHECK ((char_length(client_id) BETWEEN 1 AND 256)),
    CONSTRAINT github_app_name_check CHECK ((char_length(name) BETWEEN 1 AND 256)),
    CONSTRAINT github_app_only_one_check CHECK (only_one),
    CONSTRAINT github_app_slug_check CHECK ((char_length(slug) BETWEEN 1 AND 99)),
    CONSTRAINT github_app_pkey PRIMARY KEY (only_one)
);

CREATE TABLE paperboat.github_app_setups (
    state_hash bytea NOT NULL,
    session_hash bytea NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT github_app_setups_session_hash_check CHECK ((octet_length(session_hash) = 32)),
    CONSTRAINT github_app_setups_state_hash_check CHECK ((octet_length(state_hash) = 32)),
    CONSTRAINT github_app_setups_pkey PRIMARY KEY (state_hash)
);

CREATE TABLE paperboat.github_native_links (
    id text NOT NULL,
    user_id text NOT NULL,
    client_session_id text NOT NULL,
    launch_hash text NOT NULL,
    browser_hash text DEFAULT ''::text NOT NULL,
    state_hash text DEFAULT ''::text NOT NULL,
    state text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT github_native_links_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'authorizing'::text, 'exchanging'::text, 'completed'::text, 'failed'::text, 'canceled'::text]))),
    CONSTRAINT github_native_links_pkey PRIMARY KEY (id),
    CONSTRAINT github_native_links_client_session_id_key UNIQUE (client_session_id)
);
CREATE INDEX github_native_links_expiry ON paperboat.github_native_links USING btree (expires_at);

CREATE TABLE paperboat.github_repo_provisioning_attempts (
    user_id text NOT NULL,
    idempotency_key text NOT NULL,
    state text NOT NULL,
    repo_owner text DEFAULT ''::text NOT NULL,
    repo_name text DEFAULT ''::text NOT NULL,
    last_error text DEFAULT ''::text NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    next_retry_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT github_repo_provisioning_attempts_pkey PRIMARY KEY (user_id, idempotency_key)
);

CREATE TABLE paperboat.mcp_approvals (
    id text NOT NULL,
    consent_id text NOT NULL,
    user_id text NOT NULL,
    tool text NOT NULL,
    arguments jsonb NOT NULL,
    arguments_hash text NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    decided_at timestamp with time zone,
    used_at timestamp with time zone,
    question text DEFAULT ''::text NOT NULL,
    CONSTRAINT mcp_approvals_arguments_check CHECK ((octet_length((arguments)::text) <= 65536)),
    CONSTRAINT mcp_approvals_arguments_hash_check CHECK ((length(arguments_hash) = 64)),
    CONSTRAINT mcp_approvals_id_check CHECK ((length(id) BETWEEN 1 AND 200)),
    CONSTRAINT mcp_approvals_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'approved'::text, 'denied'::text, 'used'::text, 'expired'::text]))),
    CONSTRAINT mcp_approvals_tool_check CHECK ((length(tool) BETWEEN 1 AND 64)),
    CONSTRAINT mcp_approvals_pkey PRIMARY KEY (id)
);
CREATE INDEX mcp_approvals_user ON paperboat.mcp_approvals USING btree (user_id, created_at);
CREATE INDEX mcp_approvals_call ON paperboat.mcp_approvals USING btree (consent_id, tool, arguments_hash);

CREATE TABLE paperboat.mcp_authorizations (
    consent_id text NOT NULL,
    user_id text NOT NULL,
    subject text NOT NULL,
    client_id text NOT NULL,
    client_name text,
    write_toolsets text[] DEFAULT '{}'::text[] NOT NULL,
    write_updated_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_used_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone,
    workos_revoked_at timestamp with time zone,
    approved_at timestamp with time zone,
    CONSTRAINT mcp_authorizations_check CHECK (((workos_revoked_at IS NULL) OR (revoked_at IS NOT NULL))),
    CONSTRAINT mcp_authorizations_client_id_check CHECK ((length(client_id) BETWEEN 1 AND 2048)),
    CONSTRAINT mcp_authorizations_client_name_check CHECK ((length(client_name) BETWEEN 1 AND 128)),
    CONSTRAINT mcp_authorizations_consent_id_check CHECK ((length(consent_id) BETWEEN 1 AND 200)),
    CONSTRAINT mcp_authorizations_subject_check CHECK ((length(subject) BETWEEN 1 AND 200)),
    CONSTRAINT mcp_authorizations_write_toolsets_check CHECK ((cardinality(write_toolsets) <= 32)),
    CONSTRAINT mcp_authorizations_pkey PRIMARY KEY (consent_id)
);
CREATE INDEX mcp_authorizations_user ON paperboat.mcp_authorizations USING btree (user_id, created_at);
CREATE INDEX mcp_authorizations_client ON paperboat.mcp_authorizations USING btree (subject, client_id);

CREATE TABLE paperboat.mint_withdrawn_keys (
    key_id text NOT NULL,
    actor_user_id text NOT NULL,
    reason text NOT NULL,
    withdrawn_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT mint_withdrawn_keys_actor_user_id_check CHECK ((actor_user_id <> ''::text)),
    CONSTRAINT mint_withdrawn_keys_key_id_check CHECK (((key_id <> ''::text) AND (length(key_id) <= 128))),
    CONSTRAINT mint_withdrawn_keys_reason_check CHECK (((reason <> ''::text) AND (length(reason) <= 500))),
    CONSTRAINT mint_withdrawn_keys_pkey PRIMARY KEY (key_id)
);

CREATE TABLE paperboat.passkey_challenges (
    challenge text NOT NULL,
    app text NOT NULL,
    owner_id text NOT NULL,
    session jsonb NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT passkey_challenges_app_check CHECK ((app = ANY (ARRAY['console'::text, 'admin'::text]))),
    CONSTRAINT passkey_challenges_pkey PRIMARY KEY (challenge)
);
CREATE INDEX passkey_challenges_expires ON paperboat.passkey_challenges USING btree (expires_at);

CREATE TABLE paperboat.pending_sign_ins (
    token_hash bytea NOT NULL,
    csrf_hash bytea NOT NULL,
    user_id text NOT NULL,
    step text NOT NULL,
    method text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT pending_sign_ins_csrf_hash_check CHECK ((octet_length(csrf_hash) = 32)),
    CONSTRAINT pending_sign_ins_step_check CHECK ((step = ANY (ARRAY['second_factor'::text, 'second_factor_setup'::text]))),
    CONSTRAINT pending_sign_ins_token_hash_check CHECK ((octet_length(token_hash) = 32)),
    CONSTRAINT pending_sign_ins_pkey PRIMARY KEY (token_hash)
);
CREATE INDEX pending_sign_ins_user ON paperboat.pending_sign_ins USING btree (user_id);
CREATE INDEX pending_sign_ins_expires ON paperboat.pending_sign_ins USING btree (expires_at);

CREATE TABLE paperboat.phones (
    id text NOT NULL,
    user_id text NOT NULL,
    installation_hash text NOT NULL,
    session_id text,
    name text NOT NULL,
    os text NOT NULL,
    model text,
    os_version text,
    app_version text,
    created_at timestamp with time zone NOT NULL,
    push_address text,
    device_type_override text,
    presence_server text,
    seen_at timestamp with time zone,
    terminal_notices boolean DEFAULT true NOT NULL,
    CONSTRAINT phones_id_check CHECK ((id ~~ 'machine\_%'::text)),
    CONSTRAINT phones_pkey PRIMARY KEY (id),
    CONSTRAINT phones_session_id_key UNIQUE (session_id),
    CONSTRAINT phones_user_id_installation_hash_key UNIQUE (user_id, installation_hash)
);
CREATE INDEX phones_online ON paperboat.phones USING btree (id) WHERE ((presence_server IS NOT NULL) OR (seen_at IS NOT NULL));

CREATE TABLE paperboat.saml_domains (
    domain text NOT NULL,
    CONSTRAINT saml_domains_pkey PRIMARY KEY (domain)
);

CREATE TABLE paperboat.sessions (
    id text NOT NULL,
    user_id text NOT NULL,
    session_hash text NOT NULL,
    csrf_hash text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    rotated_at timestamp with time zone,
    revoked_at timestamp with time zone,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    operator_authenticated_at timestamp with time zone,
    workos_session_id text,
    workos_refresh_token_ciphertext bytea,
    workos_access_expires_at timestamp with time zone,
    workos_subject text,
    refresh_lease_until timestamp with time zone,
    refresh_lease_holder text,
    client text DEFAULT ''::text NOT NULL,
    address text DEFAULT ''::text NOT NULL,
    last_seen_at timestamp with time zone,
    method text,
    company_team_id text,
    by_company boolean DEFAULT false NOT NULL,
    CONSTRAINT sessions_workos_session_id_format CHECK (((workos_session_id IS NULL) OR (workos_session_id ~ '^session_[A-Za-z0-9]{1,128}$'::text))),
    CONSTRAINT sessions_pkey PRIMARY KEY (id),
    CONSTRAINT sessions_session_hash_key UNIQUE (session_hash)
);
CREATE INDEX idx_sessions_user_id ON paperboat.sessions USING btree (user_id);
CREATE INDEX sessions_expires ON paperboat.sessions USING btree (expires_at);
CREATE INDEX sessions_method ON paperboat.sessions USING btree (method text_pattern_ops) WHERE (revoked_at IS NULL);

CREATE TABLE paperboat.sign_in_links (
    token_hash bytea NOT NULL,
    kind text NOT NULL,
    email text NOT NULL,
    user_id text,
    invitation_id text,
    mailed boolean NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    failed_attempts integer DEFAULT 0 NOT NULL,
    name text DEFAULT ''::text NOT NULL,
    password_hash text,
    browser_hash bytea,
    resets_factor boolean DEFAULT false NOT NULL,
    CONSTRAINT sign_in_links_kind_check CHECK ((kind = ANY (ARRAY['first_admin'::text, 'admin'::text, 'reset'::text, 'invitation'::text, 'confirm_email'::text]))),
    CONSTRAINT sign_in_links_token_hash_check CHECK ((octet_length(token_hash) = 32)),
    CONSTRAINT sign_in_links_pkey PRIMARY KEY (token_hash)
);
CREATE INDEX sign_in_links_email ON paperboat.sign_in_links USING btree (email, kind);
CREATE INDEX sign_in_links_user ON paperboat.sign_in_links USING btree (user_id);
CREATE INDEX sign_in_links_invitation ON paperboat.sign_in_links USING btree (invitation_id);
CREATE INDEX sign_in_links_expires ON paperboat.sign_in_links USING btree (expires_at);

CREATE TABLE paperboat.sign_in_passkeys (
    credential_id text NOT NULL,
    user_id text,
    operator_id text,
    name text NOT NULL,
    credential jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_used_at timestamp with time zone,
    CONSTRAINT sign_in_passkeys_check CHECK ((num_nonnulls(user_id, operator_id) = 1)),
    CONSTRAINT sign_in_passkeys_credential_id_check CHECK (((credential_id ~ '^[A-Za-z0-9_-]+$'::text) AND (char_length(credential_id) <= 1364))),
    CONSTRAINT sign_in_passkeys_name_check CHECK ((char_length(name) BETWEEN 1 AND 64)),
    CONSTRAINT sign_in_passkeys_pkey PRIMARY KEY (credential_id)
);
CREATE INDEX sign_in_passkeys_user ON paperboat.sign_in_passkeys USING btree (user_id);
CREATE INDEX sign_in_passkeys_operator ON paperboat.sign_in_passkeys USING btree (operator_id);

CREATE TABLE paperboat.sign_in_provider_trips (
    state_hash bytea NOT NULL,
    browser_hash bytea NOT NULL,
    provider_id text,
    purpose text NOT NULL,
    user_id text,
    nonce text NOT NULL,
    code_verifier text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    team_id text,
    CONSTRAINT sign_in_provider_trips_browser_hash_check CHECK ((octet_length(browser_hash) = 32)),
    CONSTRAINT sign_in_provider_trips_purpose_check CHECK (
CASE
    WHEN (team_id IS NULL) THEN ((provider_id IS NOT NULL) AND (purpose = ANY (ARRAY['sign_in'::text, 'connect'::text, 'admin_panel'::text])))
    ELSE ((provider_id IS NULL) AND (purpose = ANY (ARRAY['company'::text, 'company_test'::text])))
END),
    CONSTRAINT sign_in_provider_trips_state_hash_check CHECK ((octet_length(state_hash) = 32)),
    CONSTRAINT sign_in_provider_trips_pkey PRIMARY KEY (state_hash)
);
CREATE INDEX sign_in_provider_trips_provider ON paperboat.sign_in_provider_trips USING btree (provider_id);
CREATE INDEX sign_in_provider_trips_user ON paperboat.sign_in_provider_trips USING btree (user_id);
CREATE INDEX sign_in_provider_trips_expires ON paperboat.sign_in_provider_trips USING btree (expires_at);

CREATE TABLE paperboat.sign_in_providers (
    id text NOT NULL,
    name text NOT NULL,
    issuer text NOT NULL,
    client_id text NOT NULL,
    client_secret_cipher bytea,
    enabled boolean NOT NULL,
    registrations boolean NOT NULL,
    trusts_email boolean NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT sign_in_providers_client_id_check CHECK ((char_length(client_id) BETWEEN 1 AND 256)),
    CONSTRAINT sign_in_providers_id_check CHECK ((id ~ '^[a-z0-9]{8,64}$'::text)),
    CONSTRAINT sign_in_providers_issuer_check CHECK ((char_length(issuer) BETWEEN 1 AND 512)),
    CONSTRAINT sign_in_providers_name_check CHECK ((char_length(name) BETWEEN 1 AND 80)),
    CONSTRAINT sign_in_providers_pkey PRIMARY KEY (id)
);

CREATE TABLE paperboat.user_credentials (
    user_id text NOT NULL,
    password_hash text,
    failed_attempts integer DEFAULT 0 NOT NULL,
    locked_until timestamp with time zone,
    joins_team boolean DEFAULT false NOT NULL,
    passkey_offer_answered boolean DEFAULT false NOT NULL,
    CONSTRAINT user_credentials_pkey PRIMARY KEY (user_id)
);

CREATE TABLE paperboat.user_favorites (
    user_id text NOT NULL,
    kind text NOT NULL,
    resource_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_favorites_kind_check CHECK ((kind = ANY (ARRAY['machine'::text, 'session'::text]))),
    CONSTRAINT user_favorites_pkey PRIMARY KEY (user_id, kind, resource_id)
);
CREATE INDEX user_favorites_user_created_idx ON paperboat.user_favorites USING btree (user_id, created_at, kind, resource_id);

CREATE TABLE paperboat.user_identities (
    user_id text NOT NULL,
    provider text NOT NULL,
    provider_subject text NOT NULL,
    email text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_identities_pkey PRIMARY KEY (provider, provider_subject)
);

CREATE TABLE paperboat.user_recovery_codes (
    user_id text NOT NULL,
    code_hash bytea NOT NULL,
    used_at timestamp with time zone,
    CONSTRAINT user_recovery_codes_code_hash_check CHECK ((octet_length(code_hash) = 32)),
    CONSTRAINT user_recovery_codes_pkey PRIMARY KEY (user_id, code_hash)
);

CREATE TABLE paperboat.user_totp (
    user_id text NOT NULL,
    secret_cipher bytea NOT NULL,
    confirmed_at timestamp with time zone,
    last_used_step bigint DEFAULT 0 NOT NULL,
    next_secret_cipher bytea,
    next_expires_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_totp_pkey PRIMARY KEY (user_id)
);

CREATE TABLE paperboat.user_transfer_destination_defaults (
    user_id text NOT NULL,
    machine_id text NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    workspace_team_id text DEFAULT ''::text NOT NULL,
    CONSTRAINT user_transfer_destination_defaults_version_check CHECK ((version > 0)),
    CONSTRAINT user_transfer_destination_defaults_pkey PRIMARY KEY (user_id, workspace_team_id)
);

CREATE TABLE paperboat.users (
    id text NOT NULL,
    workos_subject text NOT NULL,
    primary_email text NOT NULL,
    display_name text DEFAULT ''::text NOT NULL,
    status text NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    role text DEFAULT 'user'::text NOT NULL,
    email_verified boolean DEFAULT false NOT NULL,
    canonical_email text,
    file_transfer_mode text DEFAULT 'automatic'::text NOT NULL,
    env_names_listable boolean DEFAULT true NOT NULL,
    terminal_theme text DEFAULT 'automatic'::text NOT NULL,
    preferences_generation bigint DEFAULT 0 NOT NULL,
    made_by_company text,
    saml_reaches boolean DEFAULT false NOT NULL,
    hide_email boolean DEFAULT false NOT NULL,
    CONSTRAINT users_file_transfer_mode_check CHECK ((file_transfer_mode = ANY (ARRAY['automatic'::text, 'unlimited'::text]))),
    CONSTRAINT users_role_valid CHECK ((role = ANY (ARRAY['user'::text, 'support'::text, 'admin'::text, 'system_worker'::text, 'billing'::text, 'operations'::text]))),
    CONSTRAINT users_pkey PRIMARY KEY (id),
    CONSTRAINT users_workos_subject_key UNIQUE (workos_subject)
);
CREATE UNIQUE INDEX users_canonical_email_unique ON paperboat.users USING btree (canonical_email) WHERE (canonical_email IS NOT NULL);
CREATE INDEX users_current_email_lookup ON paperboat.users USING btree (paperboat.canonical_email_address(primary_email));
CREATE INDEX users_newest ON paperboat.users USING btree (created_at DESC, id DESC);
CREATE INDEX users_waiting ON paperboat.users USING btree (created_at, id) WHERE (status = 'waiting'::text);

CREATE TABLE paperboat.workos_event_cursor (
    singleton boolean NOT NULL,
    after_event text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT workos_event_cursor_singleton_check CHECK (singleton),
    CONSTRAINT workos_event_cursor_pkey PRIMARY KEY (singleton)
);

-- Functions

CREATE FUNCTION paperboat.advance_peer_network_for_account() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  UPDATE peer_network_identities
  SET relay_revocation_generation = config_generation + 1, config_generation = config_generation + 1, updated_at = now()
  WHERE user_id = NEW.id;
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.advance_peer_network_for_account_key() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  UPDATE peer_network_identities n
  SET relay_revocation_generation = CASE WHEN n.endpoint_id = NEW.cli_client_session_id OR n.endpoint_id = NEW.user_machine_id
        THEN n.config_generation + 1 ELSE n.relay_revocation_generation END,
      config_generation = n.config_generation + 1, updated_at = now()
  WHERE n.user_id = NEW.user_id;
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.advance_peer_network_for_account_root() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  UPDATE peer_network_identities
  SET relay_revocation_generation = config_generation + 1, config_generation = config_generation + 1, updated_at = now()
  WHERE user_id = NEW.user_id;
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.api_token_scope_allows(token text, machine text, capability text, port integer) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM api_tokens t
  WHERE t.id = token AND t.revoked_at IS NULL AND t.expires_at > now()
   AND (t.scope IS NULL OR EXISTS (
    SELECT 1 FROM api_token_scope_rules r
    LEFT JOIN workspace_policies p ON (t.team_id IS NOT NULL AND p.team_id = t.team_id) OR (t.team_id IS NULL AND p.owner_account = t.account_id)
    WHERE r.token_id = t.id AND r.action = capability AND (api_token_scope_allows.port IS NULL OR r.ports @> api_token_scope_allows.port)
     AND (r.target_kind = 'all_machines'
       OR (r.target_kind = 'machine' AND r.target_id = machine)
       OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine))))))
  OR (capability = 'private_access' AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND n.scope = 'machine' AND n.kind = 'port'
   AND n.port = api_token_scope_allows.port AND api_token_scope_allows_service(token, n.id, n.port)));
$$;

CREATE FUNCTION paperboat.api_token_scope_sees(token text, machine text, actions text[]) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM api_tokens t
  WHERE t.id = token AND t.revoked_at IS NULL AND t.expires_at > now()
   AND (t.scope IS NULL OR EXISTS (
    SELECT 1 FROM api_token_scope_rules r
    LEFT JOIN workspace_policies p ON (t.team_id IS NOT NULL AND p.team_id = t.team_id) OR (t.team_id IS NULL AND p.owner_account = t.account_id)
    WHERE r.token_id = t.id AND (actions IS NULL OR r.action = ANY(actions))
     AND (r.target_kind = 'all_machines'
       OR (r.target_kind IN ('machine', 'machine_services') AND r.target_id = machine)
       OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine))
       OR (r.target_kind IN ('service', 'all_services') AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND n.owner_team_id IS NOT DISTINCT FROM t.team_id AND coalesce(n.owner_account_id, t.account_id) = t.account_id AND (n.scope = 'machine' OR n.kind <> 'port')
        AND (r.target_kind = 'all_services' OR n.id = r.target_id)))))));
$$;

CREATE FUNCTION paperboat.api_token_scope_sees_item(token text, kind text, id text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE api_token_scope_sees_item.kind
  WHEN 'machine' THEN api_token_scope_sees(token, api_token_scope_sees_item.id, NULL)
  WHEN 'terminal' THEN EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id = api_token_scope_sees_item.id
   AND api_token_scope_sees(token, s.user_machine_id, ARRAY['terminal']))
  WHEN 'service' THEN EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = api_token_scope_sees_item.id
   AND (api_token_scope_allows_service(token, n.id, NULL) OR n.kind = 'port' AND n.machine_id IS NOT NULL
    AND EXISTS(SELECT 1 FROM api_tokens t WHERE t.id = token AND n.owner_team_id IS NOT DISTINCT FROM t.team_id AND coalesce(n.owner_account_id, t.account_id) = t.account_id)
    AND api_token_scope_allows(token, n.machine_id, 'private_access', n.port)))
  WHEN 'preview' THEN EXISTS(SELECT 1 FROM preview_leases p WHERE p.id = api_token_scope_sees_item.id
   AND (api_token_scope_sees(token, p.owner_machine_id, ARRAY['preview_manage', 'inspect', 'replay']) OR EXISTS(SELECT 1 FROM api_token_scope_rules r JOIN api_tokens t ON t.id = r.token_id
    WHERE r.token_id = token AND t.revoked_at IS NULL AND t.expires_at > now() AND r.target_kind = 'preview' AND r.target_id = p.id)))
  WHEN 'tunnel' THEN EXISTS(SELECT 1 FROM tunnels u WHERE u.id = api_token_scope_sees_item.id
   AND (api_token_scope_sees(token, u.created_by_host_id, ARRAY['tunnel_manage', 'inspect', 'replay']) OR EXISTS(SELECT 1 FROM api_token_scope_rules r JOIN api_tokens t ON t.id = r.token_id
    WHERE r.token_id = token AND t.revoked_at IS NULL AND t.expires_at > now() AND r.target_kind = 'tunnel' AND r.target_id = u.id)))
  WHEN 'env' THEN EXISTS(SELECT 1 FROM api_token_scope_rules r JOIN api_tokens t ON t.id = r.token_id
   WHERE r.token_id = token AND t.revoked_at IS NULL AND t.expires_at > now() AND r.target_kind = 'env')
  ELSE false END;
$$;

CREATE FUNCTION paperboat.cleanup_account_folder() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 PERFORM paperboat.queue_storage_cleanup(paperboat.workspace_folder('personal:' || OLD.id));
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.control_account_config_sync_revocation() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_temp'
    AS $$
DECLARE
  environment record;
BEGIN
  IF OLD.status = 'active' AND NEW.status <> 'active' THEN
    FOR environment IN
      SELECT id
      FROM control_environments
      WHERE owner_user_id = NEW.id
        AND NOT EXISTS (SELECT 1 FROM live_user_machines m WHERE m.environment_id = control_environments.id AND m.owner_team_id IS NOT NULL)
    LOOP
      PERFORM revoke_config_sync_for_environment(environment.id);
    END LOOP;
  END IF;
  RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.end_api_token_pairings() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 UPDATE user_machine_pairings SET installation_state='cancelled',state='expired',cancelled_at=now(),expires_at=least(expires_at,now()),updated_at=now()
  WHERE api_token_id=NEW.id AND installation_state IN ('awaiting_bootstrap','awaiting_approval','failed_retryable');
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.end_cli_sessions() RETURNS trigger
    LANGUAGE plpgsql
    SET plan_cache_mode TO 'force_custom_plan'
    AS $$
DECLARE
  ended text[] := ARRAY(SELECT id FROM new_rows WHERE state <> 'active' OR revoked_at IS NOT NULL);
  revoked text[] := ARRAY(SELECT id FROM new_rows WHERE state = 'revoked' EXCEPT SELECT id FROM old_rows WHERE state = 'revoked');
  users text[];
  ids text[];
  owners text[];
  hosts text[];
BEGIN
  -- The access sessions first and the identities after, the order of every other writer of both.
  IF cardinality(revoked) > 0 THEN
    -- Materialised: joined directly, the planner may probe the sessions per access session with id = ANY (revoked) beside the
    -- join key, and every probe sorts the array again (12 s for 20,000 sessions).
    WITH s AS MATERIALIZED (SELECT id, revocation_reason FROM paperboat.cli_client_sessions WHERE id = ANY (revoked))
    UPDATE paperboat.user_machine_access_sessions a
    SET state = 'revoked', revoked_at = coalesce(a.revoked_at, now()), updated_at = now(),
        revocation_reason = coalesce(a.revocation_reason, s.revocation_reason, 'client_revoked')
    FROM s WHERE a.cli_client_session_id = s.id AND a.state = 'active' AND a.revoked_at IS NULL;
  END IF;
  IF cardinality(ended) > 0 THEN
    WITH locked AS (
      SELECT n.user_id, n.endpoint_id FROM paperboat.peer_network_identities n
      WHERE n.role = 'cli' AND n.endpoint_id = ANY (ended) AND n.revoked_at IS NULL
      ORDER BY n.user_id, n.endpoint_id FOR NO KEY UPDATE)
    UPDATE paperboat.peer_network_identities n SET revoked_at = now()
    FROM locked l WHERE n.user_id = l.user_id AND n.endpoint_id = l.endpoint_id;
  END IF;
  SELECT array_agg(c.user_id), array_agg(c.id) INTO users, ids FROM (
    SELECT id, user_id, state, revoked_at FROM new_rows EXCEPT SELECT id, user_id, state, revoked_at FROM old_rows) c;
  IF ids IS NOT NULL THEN
    PERFORM paperboat.advance_peer_network_identities(users, ids, true);
  END IF;
  IF cardinality(revoked) = 0 THEN RETURN NULL; END IF;
  owners := ARRAY(SELECT DISTINCT user_id FROM paperboat.cli_client_sessions WHERE id = ANY (revoked));
  hosts := ARRAY(
    SELECT m.id FROM paperboat.user_machines m
     WHERE m.user_id = ANY (owners) AND m.owner_team_id IS NULL AND m.revoked_at IS NULL AND m.deleted_at IS NULL
    UNION
    SELECT a.user_machine_id FROM paperboat.user_machine_access_sessions a WHERE a.user_id = ANY (owners) AND a.cli_client_session_id = ANY (revoked)
    UNION
    SELECT h.machine_id FROM paperboat.managed_ssh_certificate_holders h WHERE h.cli_client_session_id = ANY (revoked)
    UNION
    SELECT n.machine_id FROM paperboat.recording_native_admissions n WHERE n.native_cli_session_id = ANY (revoked));
  PERFORM paperboat.publish_machine_topic(hosts, 'peer_network');
  PERFORM paperboat.publish_machine_topic(hosts, 'machine_access');
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.keep_saml_reach() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 NEW.saml_reaches := NEW.saml_reaches OR EXISTS(SELECT 1 FROM saml_domains WHERE domain=split_part(lower(OLD.primary_email),'@',2));
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_account_status_peer_network() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE team_row record;
BEGIN
  PERFORM paperboat.publish_account_topic(ARRAY[NEW.id], 'peer_network');
  FOR team_row IN SELECT DISTINCT member.team_id FROM paperboat.team_members member WHERE member.account_id = NEW.id AND member.active LOOP
    PERFORM paperboat.publish_team_hosts_peer_network(team_row.team_id);
  END LOOP;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_managed_ssh_session_reuse() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF EXISTS(SELECT 1 FROM paperboat.managed_ssh_client_keys k
             WHERE k.cli_client_session_id = NEW.id AND k.state = 'active') THEN
    PERFORM paperboat.publish_managed_ssh_account(NEW.user_id);
  END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.revoke_account_e2ee_key_dependents() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL THEN
    UPDATE peer_endpoint_certificates
    SET revoked_at = NEW.revoked_at,
        revocation_reason = CASE
          WHEN NEW.revocation_reason IN ('machine_removed', 'key_compromise') THEN NEW.revocation_reason
          ELSE 'account_revoked'
        END
    WHERE key_id = NEW.key_id AND revoked_at IS NULL;
  END IF;
  RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.revoke_account_e2ee_keys_for_cli_session() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF OLD.state <> 'revoked' AND NEW.state = 'revoked' THEN
    UPDATE account_e2ee_keys
    SET revoked_at = coalesce(revoked_at, NEW.revoked_at, now()),
        revocation_reason = coalesce(revocation_reason, 'machine_removed'),
        updated_at = coalesce(NEW.revoked_at, now())
    WHERE cli_client_session_id = NEW.id AND revoked_at IS NULL;
  END IF;
  RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.revoke_account_e2ee_keys_for_root() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL THEN
    UPDATE account_e2ee_keys
    SET revoked_at = NEW.revoked_at,
        revocation_reason = 'account_revoked',
        updated_at = NEW.updated_at
    WHERE user_id = NEW.user_id AND revoked_at IS NULL;
  END IF;
  RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.revoke_managed_ssh_client_key_on_session_revocation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
	managed_reason text := CASE
		WHEN NEW.revocation_reason LIKE 'account_%' THEN 'account_revoked'
		WHEN NEW.revocation_reason = 'client_logout' THEN 'client_logout'
		ELSE 'client_revoked'
	END;
BEGIN
	UPDATE managed_ssh_client_keys
	SET state = 'revoked',
		revoked_at = coalesce(NEW.revoked_at, now()),
		revocation_reason = managed_reason,
		reconciliation_version = reconciliation_version + 1
	WHERE cli_client_session_id = NEW.id
		AND state = 'active';
	RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.revoke_user_cli_client_sessions_on_status_change() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
  revoked_time timestamptz := now();
  reason text := 'account_' || NEW.status;
BEGIN
  IF OLD.status = 'active' AND NEW.status <> 'active' THEN
    UPDATE paperboat.cli_client_sessions
    SET state = 'revoked',
        revoked_at = coalesce(revoked_at, revoked_time),
        revocation_reason = coalesce(revocation_reason, reason),
        version = version + 1
    WHERE user_id = NEW.id AND state = 'active';

    UPDATE paperboat.cli_access_tokens
    SET revoked_at = coalesce(revoked_at, revoked_time)
    WHERE cli_client_session_id IN (SELECT id FROM paperboat.cli_client_sessions WHERE user_id = NEW.id);

    UPDATE paperboat.cli_refresh_tokens
    SET state = 'revoked', revoked_at = coalesce(revoked_at, revoked_time)
    WHERE cli_client_session_id IN (SELECT id FROM paperboat.cli_client_sessions WHERE user_id = NEW.id)
      AND state <> 'revoked';
  END IF;
  RETURN NEW;
END;
$$;

-- Triggers

CREATE TRIGGER access_key_tells_edges AFTER DELETE ON paperboat.access_keys REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.tunnel_viewers_changed();
CREATE TRIGGER account_e2ee_keys_revoke_dependents AFTER UPDATE OF revoked_at ON paperboat.account_e2ee_keys FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_account_e2ee_key_dependents();
CREATE TRIGGER account_key_peer_network_generation AFTER UPDATE OF revoked_at ON paperboat.account_e2ee_keys FOR EACH ROW WHEN ((old.revoked_at IS DISTINCT FROM new.revoked_at)) EXECUTE FUNCTION paperboat.advance_peer_network_for_account_key();
CREATE TRIGGER account_e2ee_roots_revoke_keys AFTER UPDATE OF revoked_at ON paperboat.account_e2ee_roots FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_account_e2ee_keys_for_root();
CREATE TRIGGER account_root_peer_network_generation AFTER UPDATE OF revoked_at, generation ON paperboat.account_e2ee_roots FOR EACH ROW EXECUTE FUNCTION paperboat.advance_peer_network_for_account_root();
CREATE TRIGGER end_api_token_pairings AFTER UPDATE OF revoked_at ON paperboat.api_tokens FOR EACH ROW WHEN (((old.revoked_at IS NULL) AND (new.revoked_at IS NOT NULL))) EXECUTE FUNCTION paperboat.end_api_token_pairings();
CREATE TRIGGER cli_client_sessions_publish_managed_ssh_reuse AFTER UPDATE OF last_used_at ON paperboat.cli_client_sessions FOR EACH ROW WHEN ((new.last_used_at > (COALESCE(old.last_used_at, old.created_at) + '1 day'::interval))) EXECUTE FUNCTION paperboat.publish_managed_ssh_session_reuse();
CREATE TRIGGER cli_client_sessions_revoke_e2ee_keys AFTER UPDATE OF state ON paperboat.cli_client_sessions FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_account_e2ee_keys_for_cli_session();
CREATE TRIGGER cli_sessions_ended AFTER UPDATE ON paperboat.cli_client_sessions REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_cli_sessions();
CREATE TRIGGER peer_policy AFTER DELETE ON paperboat.cli_client_sessions FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.cli_client_sessions FOR EACH ROW WHEN (((old.state, old.revoked_at, old.recipe_id, old.user_id) IS DISTINCT FROM (new.state, new.revoked_at, new.recipe_id, new.user_id))) EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER trg_cli_client_sessions_revoke_managed_ssh_client_keys AFTER UPDATE OF state ON paperboat.cli_client_sessions FOR EACH ROW WHEN (((old.state IS DISTINCT FROM new.state) AND (new.state = 'revoked'::text))) EXECUTE FUNCTION paperboat.revoke_managed_ssh_client_key_on_session_revocation();
CREATE TRIGGER account_peer_network_generation AFTER UPDATE OF status ON paperboat.users FOR EACH ROW WHEN ((old.status IS DISTINCT FROM new.status)) EXECUTE FUNCTION paperboat.advance_peer_network_for_account();
CREATE TRIGGER control_account_config_sync_revocation_trigger AFTER UPDATE OF status ON paperboat.users FOR EACH ROW EXECUTE FUNCTION paperboat.control_account_config_sync_revocation();
CREATE TRIGGER keep_saml_reach BEFORE UPDATE OF primary_email ON paperboat.users FOR EACH ROW WHEN ((old.primary_email IS DISTINCT FROM new.primary_email)) EXECUTE FUNCTION paperboat.keep_saml_reach();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.users FOR EACH ROW WHEN ((old.status IS DISTINCT FROM new.status)) EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER trg_users_revoke_cli_client_sessions AFTER UPDATE OF status ON paperboat.users FOR EACH ROW WHEN ((old.status IS DISTINCT FROM new.status)) EXECUTE FUNCTION paperboat.revoke_user_cli_client_sessions_on_status_change();
CREATE TRIGGER users_notify_carriers AFTER UPDATE OF status ON paperboat.users FOR EACH ROW WHEN ((old.status IS DISTINCT FROM new.status)) EXECUTE FUNCTION paperboat.notify_all_carriers();
CREATE TRIGGER users_publish_status_peer_network AFTER UPDATE OF status ON paperboat.users FOR EACH ROW WHEN ((old.status IS DISTINCT FROM new.status)) EXECUTE FUNCTION paperboat.publish_account_status_peer_network();
CREATE TRIGGER users_storage_cleanup AFTER UPDATE OF status ON paperboat.users FOR EACH ROW WHEN (((old.status <> 'deleted'::text) AND (new.status = 'deleted'::text))) EXECUTE FUNCTION paperboat.cleanup_account_folder();

-- +goose StatementEnd
