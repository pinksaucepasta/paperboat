-- Machines.

-- +goose Up
-- +goose StatementBegin

SET LOCAL check_function_bodies = false; -- a function may name tables and functions that come later

-- Tables

CREATE TABLE paperboat.control_environments (
    id text NOT NULL,
    workspace_id text NOT NULL,
    owner_user_id text,
    desired_state text DEFAULT 'active'::text NOT NULL,
    desired_version bigint DEFAULT 1 NOT NULL,
    applied_state text DEFAULT 'unknown'::text NOT NULL,
    applied_version bigint DEFAULT 0 NOT NULL,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_environments_applied_state_check CHECK ((applied_state = ANY (ARRAY['unknown'::text, 'pending'::text, 'ready'::text, 'degraded'::text, 'suspended'::text, 'revoked'::text, 'deleted'::text]))),
    CONSTRAINT control_environments_check CHECK (((desired_version > 0) AND (applied_version >= 0))),
    CONSTRAINT control_environments_desired_state_check CHECK ((desired_state = ANY (ARRAY['active'::text, 'suspended'::text, 'revoked'::text, 'deleting'::text]))),
    CONSTRAINT control_environments_pkey PRIMARY KEY (id)
);
CREATE INDEX control_environments_owner_state ON paperboat.control_environments USING btree (owner_user_id, desired_state);
CREATE INDEX control_environments_workspace_state ON paperboat.control_environments USING btree (workspace_id, desired_state);

CREATE TABLE paperboat.control_helper_enrollments (
    id text NOT NULL,
    environment_id text NOT NULL,
    helper_id text NOT NULL,
    jti_hash bytea NOT NULL,
    operation_key text NOT NULL,
    request_hash bytea NOT NULL,
    grant_ciphertext bytea NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    consumed_at timestamp with time zone,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_helper_enrollments_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'consumed'::text, 'expired'::text, 'revoked'::text]))),
    CONSTRAINT control_helper_enrollments_jti_hash_key UNIQUE (jti_hash),
    CONSTRAINT control_helper_enrollments_operation_key_key UNIQUE (operation_key)
);
ALTER TABLE paperboat.control_helper_enrollments
    ADD CONSTRAINT control_helper_enrollments_pkey PRIMARY KEY (id);
CREATE INDEX control_helper_enrollments_active ON paperboat.control_helper_enrollments USING btree (environment_id, helper_id, expires_at) WHERE (state = 'pending'::text);
CREATE UNIQUE INDEX control_helper_enrollments_one_pending_per_environment ON paperboat.control_helper_enrollments USING btree (environment_id) WHERE ((state = 'pending'::text) AND (revoked_at IS NULL));
CREATE INDEX control_helper_enrollments_expired ON paperboat.control_helper_enrollments USING btree (expires_at);

CREATE TABLE paperboat.control_helpers (
    id text NOT NULL,
    environment_id text NOT NULL,
    key_thumbprint text,
    public_key bytea,
    state text DEFAULT 'pending'::text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    replacement_operation_key text,
    replacement_connector_generation bigint,
    last_seen_at timestamp with time zone,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_helpers_generation_check CHECK ((generation > 0)),
    CONSTRAINT control_helpers_public_key_check CHECK (((public_key IS NULL) OR (octet_length(public_key) = 32))),
    CONSTRAINT control_helpers_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'active'::text, 'replaced'::text, 'revoked'::text, 'deleted'::text]))),
    CONSTRAINT control_helpers_environment_id_id_key UNIQUE (environment_id, id)
);
ALTER TABLE paperboat.control_helpers
    ADD CONSTRAINT control_helpers_pkey PRIMARY KEY (id);
ALTER TABLE paperboat.control_helpers
    ADD CONSTRAINT control_helpers_replacement_operation_key_key UNIQUE (replacement_operation_key);
CREATE INDEX control_helpers_environment_state ON paperboat.control_helpers USING btree (environment_id, state);

CREATE TABLE paperboat.control_operation_recoveries (
    operation_key text NOT NULL,
    operation_id text NOT NULL,
    actor_user_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_operation_recoveries_operation_key_check CHECK ((length(TRIM(BOTH FROM operation_key)) BETWEEN 1 AND 256)),
    CONSTRAINT control_operation_recoveries_pkey PRIMARY KEY (operation_key)
);

CREATE TABLE paperboat.control_operations (
    id text NOT NULL,
    operation_key text NOT NULL,
    operation_type text NOT NULL,
    request_hash bytea NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    result jsonb DEFAULT '{}'::jsonb NOT NULL,
    last_error text,
    attempts integer DEFAULT 0 NOT NULL,
    next_attempt_at timestamp with time zone,
    lease_expires_at timestamp with time zone,
    uncertain_at timestamp with time zone,
    completed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_operations_attempts_check CHECK ((attempts >= 0)),
    CONSTRAINT control_operations_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'running'::text, 'succeeded'::text, 'failed'::text, 'uncertain'::text, 'dead_letter'::text]))),
    CONSTRAINT control_operations_operation_key_key UNIQUE (operation_key)
);
ALTER TABLE paperboat.control_operations
    ADD CONSTRAINT control_operations_pkey PRIMARY KEY (id);
CREATE INDEX control_operations_retry ON paperboat.control_operations USING btree (next_attempt_at, lease_expires_at, created_at) WHERE (state = ANY (ARRAY['pending'::text, 'running'::text, 'failed'::text, 'uncertain'::text]));
CREATE INDEX control_operations_completed ON paperboat.control_operations USING btree (completed_at) WHERE (completed_at IS NOT NULL);
CREATE INDEX control_operations_state_newest ON paperboat.control_operations USING btree (state, created_at DESC, id DESC);

CREATE TABLE paperboat.control_reconciliation_attempts (
    id text NOT NULL,
    environment_id text NOT NULL,
    desired_version bigint NOT NULL,
    state text DEFAULT 'started'::text NOT NULL,
    operation_id text,
    started_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    last_error text,
    CONSTRAINT control_reconciliation_attempts_state_check CHECK ((state = ANY (ARRAY['started'::text, 'succeeded'::text, 'failed'::text, 'cancelled'::text, 'uncertain'::text]))),
    CONSTRAINT control_reconciliation_attempts_pkey PRIMARY KEY (id)
);
CREATE INDEX control_reconciliation_pending ON paperboat.control_reconciliation_attempts USING btree (environment_id, desired_version, started_at) WHERE (state = ANY (ARRAY['started'::text, 'uncertain'::text]));
CREATE INDEX control_reconciliation_attempts_finished ON paperboat.control_reconciliation_attempts USING btree (finished_at) WHERE (state = ANY (ARRAY['succeeded'::text, 'failed'::text, 'cancelled'::text]));

CREATE TABLE paperboat.control_signing_key_revocation_operations (
    operation_key text NOT NULL,
    key_id text NOT NULL,
    reason text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_signing_key_revocation_operations_operation_key_check CHECK ((length(TRIM(BOTH FROM operation_key)) BETWEEN 1 AND 256)),
    CONSTRAINT control_signing_key_revocation_operations_pkey PRIMARY KEY (operation_key)
);

CREATE TABLE paperboat.control_signing_key_revocations (
    key_id text NOT NULL,
    reason text NOT NULL,
    revoked_at timestamp with time zone NOT NULL,
    actor_user_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_signing_key_revocations_key_id_check CHECK ((length(TRIM(BOTH FROM key_id)) BETWEEN 1 AND 128)),
    CONSTRAINT control_signing_key_revocations_reason_check CHECK ((length(TRIM(BOTH FROM reason)) BETWEEN 1 AND 512)),
    CONSTRAINT control_signing_key_revocations_pkey PRIMARY KEY (key_id)
);

CREATE TABLE paperboat.diagnostic_upload_intents (
    id text NOT NULL,
    user_id text NOT NULL,
    cli_client_session_id text NOT NULL,
    operation_key text NOT NULL,
    request_hash bytea NOT NULL,
    correlation_id text NOT NULL,
    object_key text NOT NULL,
    expected_bytes bigint NOT NULL,
    sha256 bytea NOT NULL,
    categories text[] NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    retain_until timestamp with time zone NOT NULL,
    created_at timestamp with time zone NOT NULL,
    uploaded_at timestamp with time zone,
    object_etag text,
    failure_references text[] DEFAULT '{}'::text[] NOT NULL,
    CONSTRAINT diagnostic_upload_intents_categories_check CHECK (((cardinality(categories) >= 1) AND (cardinality(categories) <= 16) AND (categories <@ ARRAY['manifest'::text, 'recent_events'::text, 'redacted_events'::text, 'status'::text]))),
    CONSTRAINT diagnostic_upload_intents_check CHECK ((expires_at > created_at)),
    CONSTRAINT diagnostic_upload_intents_check1 CHECK ((retain_until >= expires_at)),
    CONSTRAINT diagnostic_upload_intents_check2 CHECK (((state = 'uploaded'::text) = (uploaded_at IS NOT NULL))),
    CONSTRAINT diagnostic_upload_intents_check3 CHECK (((state = 'uploaded'::text) = (object_etag IS NOT NULL))),
    CONSTRAINT diagnostic_upload_intents_check4 CHECK (((uploaded_at IS NULL) OR ((uploaded_at >= created_at) AND (uploaded_at <= retain_until)))),
    CONSTRAINT diagnostic_upload_intents_correlation_id_check CHECK ((correlation_id ~ '^support_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'::text)),
    CONSTRAINT diagnostic_upload_intents_expected_bytes_check CHECK ((expected_bytes BETWEEN 1 AND 26214400)),
    CONSTRAINT diagnostic_upload_intents_id_check CHECK ((id ~ '^[A-Za-z0-9_-]{1,128}$'::text)),
    CONSTRAINT diagnostic_upload_intents_object_etag_check CHECK (((object_etag IS NULL) OR (octet_length(object_etag) BETWEEN 1 AND 256))),
    CONSTRAINT diagnostic_upload_intents_object_key_check CHECK ((object_key ~ '^diagnostics/[A-Za-z0-9_-]{16,128}/[A-Za-z0-9_-]{16,128}\.zip$'::text)),
    CONSTRAINT diagnostic_upload_intents_operation_key_check CHECK ((octet_length(operation_key) BETWEEN 16 AND 200)),
    CONSTRAINT diagnostic_upload_intents_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT diagnostic_upload_intents_sha256_check CHECK ((octet_length(sha256) = 32)),
    CONSTRAINT diagnostic_upload_intents_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'uploaded'::text, 'expired'::text]))),
    CONSTRAINT diagnostic_upload_intents_correlation_id_key UNIQUE (correlation_id),
    CONSTRAINT diagnostic_upload_intents_object_key_key UNIQUE (object_key)
);
ALTER TABLE paperboat.diagnostic_upload_intents
    ADD CONSTRAINT diagnostic_upload_intents_pkey PRIMARY KEY (id);
ALTER TABLE paperboat.diagnostic_upload_intents
    ADD CONSTRAINT diagnostic_upload_intents_user_id_operation_key_key UNIQUE (user_id, operation_key);
CREATE INDEX diagnostic_upload_intents_expiry_idx ON paperboat.diagnostic_upload_intents USING btree (expires_at, id) WHERE (state = 'pending'::text);
CREATE INDEX diagnostic_upload_intents_retention_idx ON paperboat.diagnostic_upload_intents USING btree (retain_until, id) WHERE (state = ANY (ARRAY['uploaded'::text, 'expired'::text]));
CREATE INDEX diagnostic_upload_intents_failures ON paperboat.diagnostic_upload_intents USING gin (failure_references) WHERE (state = 'uploaded'::text);

CREATE TABLE paperboat.helper_identity_renewals (
    operation_key text NOT NULL,
    helper_id text NOT NULL,
    environment_id text NOT NULL,
    request_hash bytea NOT NULL,
    identity_ciphertext bytea NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT hosted_helper_identity_renewals_operation_key_check CHECK ((length(operation_key) BETWEEN 8 AND 320)),
    CONSTRAINT hosted_helper_identity_renewals_helper_id_operation_key_key UNIQUE (helper_id, operation_key)
);
ALTER TABLE paperboat.helper_identity_renewals
    ADD CONSTRAINT hosted_helper_identity_renewals_pkey PRIMARY KEY (operation_key);
CREATE INDEX hosted_helper_identity_renewals_expiry ON paperboat.helper_identity_renewals USING btree (expires_at);

CREATE TABLE paperboat.machine_control_renewals (
    operation_id text NOT NULL,
    machine_id text NOT NULL,
    installation_generation bigint NOT NULL,
    credential_jti text NOT NULL,
    issued_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    session_generation bigint,
    superseded_at timestamp with time zone,
    CONSTRAINT machine_control_renewals_check CHECK ((expires_at > issued_at)),
    CONSTRAINT machine_control_renewals_installation_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT machine_control_renewals_operation_id_check CHECK ((length(operation_id) BETWEEN 8 AND 128)),
    CONSTRAINT machine_control_renewals_session_generation_positive CHECK (((session_generation IS NULL) OR (session_generation > 0))),
    CONSTRAINT machine_control_renewals_credential_jti_key UNIQUE (credential_jti),
    CONSTRAINT machine_control_renewals_operation_machine_installation_unique UNIQUE (operation_id, machine_id, installation_generation)
);
ALTER TABLE paperboat.machine_control_renewals
    ADD CONSTRAINT machine_control_renewals_pkey PRIMARY KEY (operation_id);
CREATE INDEX machine_control_renewals_expiry_idx ON paperboat.machine_control_renewals USING btree (expires_at);
CREATE UNIQUE INDEX machine_control_renewals_machine_session_generation_idx ON paperboat.machine_control_renewals USING btree (machine_id, session_generation) WHERE (session_generation IS NOT NULL);

CREATE TABLE paperboat.machine_control_sessions (
    machine_id text NOT NULL,
    installation_generation bigint NOT NULL,
    session_generation bigint NOT NULL,
    operation_id text NOT NULL,
    credential_jti text NOT NULL,
    issued_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT machine_control_sessions_check CHECK ((expires_at > issued_at)),
    CONSTRAINT machine_control_sessions_installation_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT machine_control_sessions_session_generation_check CHECK ((session_generation > 0)),
    CONSTRAINT machine_control_sessions_credential_jti_key UNIQUE (credential_jti),
    CONSTRAINT machine_control_sessions_machine_id_session_generation_key UNIQUE (machine_id, session_generation)
);
ALTER TABLE paperboat.machine_control_sessions
    ADD CONSTRAINT machine_control_sessions_pkey PRIMARY KEY (machine_id);

CREATE TABLE paperboat.machine_front_desks (
    machine_id text NOT NULL,
    port integer NOT NULL,
    scheme text NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    workspace text NOT NULL,
    CONSTRAINT machine_front_desks_port_check CHECK ((port BETWEEN 1 AND 65535)),
    CONSTRAINT machine_front_desks_scheme_check CHECK ((scheme = ANY (ARRAY['http'::text, 'https'::text]))),
    CONSTRAINT machine_front_desks_pkey PRIMARY KEY (machine_id, workspace)
);

CREATE TABLE paperboat.machine_sign_ins (
    machine_id text NOT NULL,
    session_id text NOT NULL,
    CONSTRAINT machine_sign_ins_pkey PRIMARY KEY (machine_id)
);
CREATE INDEX machine_sign_ins_session ON paperboat.machine_sign_ins USING btree (session_id);

CREATE TABLE paperboat.machine_topic_generations (
    machine_id text NOT NULL,
    topic text NOT NULL,
    generation bigint NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT machine_topic_generations_generation_check CHECK ((generation > 0)),
    CONSTRAINT machine_topic_generations_topic_check CHECK ((topic = ANY (ARRAY['machine_access'::text, 'peer_network'::text, 'previews'::text, 'tunnels'::text, 'config'::text, 'inventory'::text, 'machine_services'::text, 'recording_policy'::text, 'recipe'::text, 'stored_files'::text, 'team_inbox'::text, 'lan_requests'::text]))),
    CONSTRAINT machine_topic_generations_pkey PRIMARY KEY (machine_id, topic)
)
WITH (autovacuum_analyze_threshold='5000', autovacuum_analyze_scale_factor='1', autovacuum_vacuum_threshold='2000');

CREATE TABLE paperboat.presence_servers (
    id text NOT NULL,
    seen_at timestamp with time zone NOT NULL,
    CONSTRAINT presence_servers_pkey PRIMARY KEY (id)
);

CREATE TABLE paperboat.user_machine_availability_operations (
    user_machine_id text NOT NULL,
    user_id text NOT NULL,
    idempotency_key text NOT NULL,
    request_hash bytea NOT NULL,
    expected_version bigint NOT NULL,
    resulting_version bigint NOT NULL,
    mode text NOT NULL,
    result jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_machine_availability_operations_expected_version_check CHECK ((expected_version >= 0)),
    CONSTRAINT user_machine_availability_operations_mode_check CHECK ((mode = ANY (ARRAY['allow_sleep'::text, 'keep_awake'::text]))),
    CONSTRAINT user_machine_availability_operations_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT user_machine_availability_operations_resulting_version_check CHECK ((resulting_version > 0)),
    CONSTRAINT user_machine_availability_operations_pkey PRIMARY KEY (user_id, user_machine_id, idempotency_key)
);

CREATE TABLE paperboat.user_machine_capability_operations (
    user_machine_id text NOT NULL,
    user_id text NOT NULL,
    idempotency_key text NOT NULL,
    request_hash bytea NOT NULL,
    expected_version bigint NOT NULL,
    resulting_version bigint NOT NULL,
    configured_capabilities text[] NOT NULL,
    result jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_machine_capability_operations_check CHECK ((resulting_version = (expected_version + 1))),
    CONSTRAINT user_machine_capability_operations_expected_version_check CHECK ((expected_version > 0)),
    CONSTRAINT user_machine_capability_operations_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT user_machine_capability_operations_pkey PRIMARY KEY (user_id, user_machine_id, idempotency_key)
);
CREATE INDEX user_machine_capability_operations_created ON paperboat.user_machine_capability_operations USING btree (created_at);

CREATE TABLE paperboat.user_machine_entitlements (
    id text NOT NULL,
    user_id text NOT NULL,
    provider_subscription_id text NOT NULL,
    product_code text NOT NULL,
    state text NOT NULL,
    seat_quantity integer NOT NULL,
    allowance_bytes bigint NOT NULL,
    current_period_start timestamp with time zone NOT NULL,
    current_period_end timestamp with time zone NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_machine_entitlements_allowance_bytes_check CHECK ((allowance_bytes >= 0)),
    CONSTRAINT user_machine_entitlements_check CHECK ((current_period_end > current_period_start)),
    CONSTRAINT user_machine_entitlements_seat_quantity_check CHECK ((seat_quantity >= 0)),
    CONSTRAINT user_machine_entitlements_state_check CHECK ((state = ANY (ARRAY['trialing'::text, 'active'::text, 'past_due'::text, 'canceled'::text, 'revoked'::text]))),
    CONSTRAINT user_machine_entitlements_pkey PRIMARY KEY (id),
    CONSTRAINT user_machine_entitlements_provider_subscription_id_key UNIQUE (provider_subscription_id),
    CONSTRAINT user_machine_entitlements_user_id_key UNIQUE (user_id)
);
CREATE INDEX user_machine_entitlements_active ON paperboat.user_machine_entitlements USING btree (user_id, current_period_end) WHERE (state = ANY (ARRAY['trialing'::text, 'active'::text]));

CREATE TABLE paperboat.user_machine_maintenance_approvals (
    id text NOT NULL,
    user_machine_id text NOT NULL,
    user_id text NOT NULL,
    schema text NOT NULL,
    action text NOT NULL,
    target_version text NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    idempotency_key text NOT NULL,
    request_hash bytea NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    decided_at timestamp with time zone,
    decided_by_user_id text,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_machine_maintenance_approvals_action_check CHECK ((action = ANY (ARRAY['update'::text, 'restart'::text, 'migration'::text]))),
    CONSTRAINT user_machine_maintenance_approvals_check CHECK ((((status = 'pending'::text) AND (decided_at IS NULL) AND (decided_by_user_id IS NULL)) OR (status <> 'pending'::text))),
    CONSTRAINT user_machine_maintenance_approvals_idempotency_key_check CHECK ((length(TRIM(BOTH FROM idempotency_key)) BETWEEN 8 AND 128)),
    CONSTRAINT user_machine_maintenance_approvals_reason_check CHECK ((length(reason) <= 512)),
    CONSTRAINT user_machine_maintenance_approvals_schema_check CHECK ((length(TRIM(BOTH FROM schema)) BETWEEN 1 AND 128)),
    CONSTRAINT user_machine_maintenance_approvals_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'approved'::text, 'rejected'::text, 'expired'::text, 'consumed'::text]))),
    CONSTRAINT user_machine_maintenance_approvals_target_version_check CHECK ((length(TRIM(BOTH FROM target_version)) BETWEEN 1 AND 64)),
    CONSTRAINT user_machine_maintenance_approvals_version_check CHECK ((version > 0)),
    CONSTRAINT user_machine_maintenance_appr_user_id_user_machine_id_idemp_key UNIQUE (user_id, user_machine_id, idempotency_key)
);
ALTER TABLE paperboat.user_machine_maintenance_approvals
    ADD CONSTRAINT user_machine_maintenance_approvals_pkey PRIMARY KEY (id);
CREATE INDEX user_machine_maintenance_approvals_machine ON paperboat.user_machine_maintenance_approvals USING btree (user_id, user_machine_id, created_at DESC);
CREATE INDEX user_machine_maintenance_approvals_pending ON paperboat.user_machine_maintenance_approvals USING btree (expires_at) WHERE (status = 'pending'::text);

CREATE TABLE paperboat.user_machine_pairing_resets (
    enrollment_id text NOT NULL,
    enrollment_generation bigint NOT NULL,
    account_id text NOT NULL,
    verifier_hash bytea NOT NULL,
    request_hash bytea NOT NULL,
    retired_machine_ids jsonb NOT NULL,
    completed_at timestamp with time zone NOT NULL,
    CONSTRAINT user_machine_pairing_resets_enrollment_generation_check CHECK ((enrollment_generation > 0)),
    CONSTRAINT user_machine_pairing_resets_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT user_machine_pairing_resets_retired_machine_ids_check CHECK (((jsonb_typeof(retired_machine_ids) = 'array'::text) AND (jsonb_array_length(retired_machine_ids) BETWEEN 1 AND 16))),
    CONSTRAINT user_machine_pairing_resets_verifier_hash_check CHECK ((octet_length(verifier_hash) = 32)),
    CONSTRAINT user_machine_pairing_resets_pkey PRIMARY KEY (enrollment_id, enrollment_generation)
);
CREATE INDEX user_machine_pairing_resets_completed ON paperboat.user_machine_pairing_resets USING btree (completed_at);

CREATE TABLE paperboat.user_machine_pairings (
    id text NOT NULL,
    verifier_hash bytea,
    user_code text,
    requested_alias text,
    platform text,
    architecture text,
    workspace_root text,
    runtime_versions jsonb DEFAULT '{}'::jsonb NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    approved_by_user_id text,
    user_machine_id text,
    installation_config_ciphertext bytea,
    installation_config_nonce bytea,
    installation_config_consumed_at timestamp with time zone,
    expires_at timestamp with time zone NOT NULL,
    approved_at timestamp with time zone,
    denied_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    public_identity_key text,
    ssh_user text,
    ssh_port integer,
    can_reuse_runtime_identity boolean DEFAULT false NOT NULL,
    installation_recovery_operation_key text,
    authenticated_setup_cli_session_id text,
    authenticated_setup_operation_id text,
    authenticated_setup_generation bigint,
    authenticated_setup_helper_enrollment_id text,
    keep_awake boolean DEFAULT false NOT NULL,
    bootstrap_owner_account text,
    operation_id text,
    idempotency_key text,
    bootstrap_token_hash bytea,
    bootstrap_token_ciphertext bytea,
    installation_state text NOT NULL,
    generation bigint NOT NULL,
    cancelled_at timestamp with time zone,
    workspace_team_id text,
    replaces_machine_id text,
    failure_code text,
    alias_explicit boolean DEFAULT false NOT NULL,
    device_type_detected text,
    origin text,
    api_token_id text,
    recipe_id text,
    CONSTRAINT user_machine_pairings_authenticated_setup_check CHECK ((((authenticated_setup_cli_session_id IS NULL) AND (authenticated_setup_operation_id IS NULL) AND (authenticated_setup_generation IS NULL) AND (authenticated_setup_helper_enrollment_id IS NULL)) OR ((authenticated_setup_cli_session_id IS NOT NULL) AND (authenticated_setup_operation_id IS NOT NULL) AND (length(authenticated_setup_operation_id) BETWEEN 8 AND 128) AND (authenticated_setup_generation IS NOT NULL) AND (authenticated_setup_generation >= 1) AND (approved_by_user_id IS NOT NULL) AND (user_machine_id IS NOT NULL) AND (state = ANY (ARRAY['approved'::text, 'consumed'::text, 'expired'::text]))))),
    CONSTRAINT user_machine_pairings_bootstrap_grant CHECK ((((bootstrap_owner_account IS NULL) AND (operation_id IS NULL) AND (idempotency_key IS NULL) AND (bootstrap_token_hash IS NULL) AND (bootstrap_token_ciphertext IS NULL)) OR ((bootstrap_owner_account IS NOT NULL) AND (operation_id IS NOT NULL) AND (idempotency_key IS NOT NULL) AND (((bootstrap_token_hash IS NOT NULL) AND (bootstrap_token_ciphertext IS NOT NULL)) OR ((installation_state = 'deleted'::text) AND (bootstrap_token_hash IS NULL) AND (bootstrap_token_ciphertext IS NULL)))))),
    CONSTRAINT user_machine_pairings_bound_device CHECK ((((state <> ALL (ARRAY['pending'::text, 'approved'::text, 'consumed'::text])) AND (installation_state <> ALL (ARRAY['approved'::text, 'material_issued'::text, 'installing'::text, 'connecting'::text, 'ready'::text]))) OR ((verifier_hash IS NOT NULL) AND (user_code IS NOT NULL) AND (requested_alias IS NOT NULL) AND (platform IS NOT NULL) AND (architecture IS NOT NULL) AND (workspace_root IS NOT NULL) AND (public_identity_key IS NOT NULL)))),
    CONSTRAINT user_machine_pairings_failure_code_check CHECK (((failure_code IS NULL) OR (failure_code ~ '^[a-z][a-z0-9_]{0,63}$'::text))),
    CONSTRAINT user_machine_pairings_generation_check CHECK ((generation > 0)),
    CONSTRAINT user_machine_pairings_installation_state CHECK ((installation_state = ANY (ARRAY['awaiting_bootstrap'::text, 'awaiting_approval'::text, 'approved'::text, 'material_issued'::text, 'installing'::text, 'connecting'::text, 'ready'::text, 'cancelled'::text, 'expired'::text, 'denied'::text, 'failed_retryable'::text, 'revoked'::text, 'disconnected'::text, 'deleted'::text, 'auth_consumed'::text]))),
    CONSTRAINT user_machine_pairings_origin_check CHECK (
CASE origin
    WHEN 'person'::text THEN ((api_token_id IS NULL) AND (recipe_id IS NULL))
    WHEN 'api_token'::text THEN ((api_token_id IS NOT NULL) AND (recipe_id IS NULL))
    WHEN 'recipe'::text THEN ((recipe_id IS NOT NULL) AND (api_token_id IS NULL))
    ELSE ((origin IS NULL) AND (api_token_id IS NULL) AND (recipe_id IS NULL))
END),
    CONSTRAINT user_machine_pairings_public_identity_key_check CHECK ((length(public_identity_key) BETWEEN 40 AND 256)),
    CONSTRAINT user_machine_pairings_replaces_machine_id_check CHECK (((replaces_machine_id IS NULL) OR (length(replaces_machine_id) BETWEEN 1 AND 128))),
    CONSTRAINT user_machine_pairings_ssh_target_check CHECK ((((ssh_user IS NULL) AND (ssh_port IS NULL)) OR ((ssh_user IS NOT NULL) AND (ssh_user = btrim(ssh_user)) AND (length(ssh_user) BETWEEN 1 AND 128) AND (ssh_user !~ '[\x00\r\n]'::text) AND (ssh_port BETWEEN 1 AND 65535)))),
    CONSTRAINT user_machine_pairings_state_check CHECK ((state = ANY (ARRAY['awaiting_bootstrap'::text, 'pending'::text, 'approved'::text, 'denied'::text, 'expired'::text, 'consumed'::text]))),
    CONSTRAINT user_machine_pairings_user_code_check CHECK ((length(TRIM(BOTH FROM user_code)) BETWEEN 4 AND 32)),
    CONSTRAINT user_machine_pairings_workspace_root_check CHECK (((workspace_root ~ '^/'::text) OR ((workspace_root ~ '^[A-Za-z]:'::text) AND (SUBSTRING(workspace_root FROM 3 FOR 1) = chr(92))) OR (SUBSTRING(workspace_root FROM 1 FOR 2) = (chr(92) || chr(92))))),
    CONSTRAINT user_machine_pairings_pkey PRIMARY KEY (id),
    CONSTRAINT user_machine_pairings_user_code_key UNIQUE (user_code),
    CONSTRAINT user_machine_pairings_verifier_hash_key UNIQUE (verifier_hash)
);
CREATE UNIQUE INDEX user_machine_pairings_authenticated_setup_helper_enrollment ON paperboat.user_machine_pairings USING btree (authenticated_setup_helper_enrollment_id) WHERE ((authenticated_setup_helper_enrollment_id IS NOT NULL) AND (state = ANY (ARRAY['approved'::text, 'consumed'::text])));
CREATE UNIQUE INDEX user_machine_pairings_authenticated_setup_operation ON paperboat.user_machine_pairings USING btree (authenticated_setup_cli_session_id, authenticated_setup_operation_id) WHERE (authenticated_setup_cli_session_id IS NOT NULL);
CREATE INDEX user_machine_pairings_pending_code ON paperboat.user_machine_pairings USING btree (user_code, expires_at) WHERE (state = 'pending'::text);
CREATE UNIQUE INDEX user_machine_pairings_bootstrap_idempotency ON paperboat.user_machine_pairings USING btree (bootstrap_owner_account, idempotency_key);
CREATE UNIQUE INDEX user_machine_pairings_bootstrap_token ON paperboat.user_machine_pairings USING btree (bootstrap_token_hash) WHERE (bootstrap_token_hash IS NOT NULL);
CREATE INDEX user_machine_pairings_finished ON paperboat.user_machine_pairings USING btree (expires_at) WHERE (installation_state = ANY (ARRAY['cancelled'::text, 'expired'::text, 'denied'::text, 'revoked'::text, 'deleted'::text]));
CREATE INDEX user_machine_pairings_failed ON paperboat.user_machine_pairings USING btree (updated_at) WHERE (installation_state = 'failed_retryable'::text);
CREATE INDEX user_machine_pairings_installed ON paperboat.user_machine_pairings USING btree (expires_at) WHERE (installation_state = ANY (ARRAY['ready'::text, 'disconnected'::text, 'auth_consumed'::text]));
CREATE INDEX user_machine_pairings_api_token ON paperboat.user_machine_pairings USING btree (api_token_id) WHERE (api_token_id IS NOT NULL);

CREATE TABLE paperboat.user_machine_update_observations (
    user_machine_id text NOT NULL,
    environment_id text NOT NULL,
    schema text NOT NULL,
    current_version text NOT NULL,
    target_version text,
    channel text NOT NULL,
    state text NOT NULL,
    error_code text,
    operation_id text NOT NULL,
    installation_generation bigint NOT NULL,
    worker_generation bigint NOT NULL,
    os_boot_id text NOT NULL,
    rollback_count bigint DEFAULT 0 NOT NULL,
    observed_at timestamp with time zone NOT NULL,
    payload_hash bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_machine_update_observations_channel_check CHECK ((length(TRIM(BOTH FROM channel)) BETWEEN 1 AND 32)),
    CONSTRAINT user_machine_update_observations_code CHECK (
CASE
    WHEN (state = ANY (ARRAY['failed'::text, 'rolled_back'::text])) THEN (error_code IS NOT NULL)
    ELSE ((error_code IS NULL) OR (state = 'deferred'::text))
END),
    CONSTRAINT user_machine_update_observations_current_version_check CHECK ((length(TRIM(BOTH FROM current_version)) BETWEEN 1 AND 64)),
    CONSTRAINT user_machine_update_observations_installation_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT user_machine_update_observations_operation_id_check CHECK ((length(TRIM(BOTH FROM operation_id)) BETWEEN 8 AND 128)),
    CONSTRAINT user_machine_update_observations_os_boot_id_check CHECK ((length(TRIM(BOTH FROM os_boot_id)) BETWEEN 1 AND 256)),
    CONSTRAINT user_machine_update_observations_rollback_count_check CHECK ((rollback_count >= 0)),
    CONSTRAINT user_machine_update_observations_schema_check CHECK ((length(TRIM(BOTH FROM schema)) BETWEEN 1 AND 128)),
    CONSTRAINT user_machine_update_observations_state_check CHECK ((state = ANY (ARRAY['idle'::text, 'checking'::text, 'downloading'::text, 'staged'::text, 'activating'::text, 'deferred'::text, 'healthy'::text, 'failed'::text, 'rolled_back'::text]))),
    CONSTRAINT user_machine_update_observations_target_version_check CHECK (((target_version IS NULL) OR (length(TRIM(BOTH FROM target_version)) BETWEEN 1 AND 64))),
    CONSTRAINT user_machine_update_observations_worker_generation_check CHECK ((worker_generation > 0)),
    CONSTRAINT user_machine_update_observations_pkey PRIMARY KEY (user_machine_id)
)
WITH (fillfactor='70', autovacuum_analyze_threshold='5000', autovacuum_analyze_scale_factor='1', autovacuum_vacuum_threshold='2000');
CREATE INDEX user_machine_update_observations_env ON paperboat.user_machine_update_observations USING btree (environment_id);

CREATE TABLE paperboat.user_machines (
    id text NOT NULL,
    user_id text NOT NULL,
    environment_id text NOT NULL,
    platform text NOT NULL,
    architecture text NOT NULL,
    workspace_root text NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    seat_state text DEFAULT 'reserved'::text NOT NULL,
    online boolean DEFAULT false NOT NULL,
    provider_route_route_id text,
    provider_route_client_id text,
    provider_route_http_base_url text,
    provider_route_websocket_base_url text,
    runtime_versions jsonb DEFAULT '{}'::jsonb NOT NULL,
    enrolled_at timestamp with time zone,
    last_seen_at timestamp with time zone,
    revoked_at timestamp with time zone,
    disconnected_at timestamp with time zone,
    deleted_at timestamp with time zone,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    availability_mode text DEFAULT 'allow_sleep'::text NOT NULL,
    availability_desired_version bigint DEFAULT 0 NOT NULL,
    availability_observed_mode text,
    availability_observed_version bigint DEFAULT 0 NOT NULL,
    availability_observed_at timestamp with time zone,
    availability_status text DEFAULT 'pending'::text NOT NULL,
    availability_error_code text,
    host_service_version text,
    host_service_scope text,
    worker_generation bigint DEFAULT 0 NOT NULL,
    os_boot_id text,
    worker_service_scope text DEFAULT 'unknown'::text NOT NULL,
    connector_state text DEFAULT 'unavailable'::text NOT NULL,
    connector_generation bigint DEFAULT 0 NOT NULL,
    host_update_rollbacks bigint DEFAULT 0 NOT NULL,
    runtime_diagnostics_observed_at timestamp with time zone,
    public_identity_key text,
    installation_generation bigint DEFAULT 1 NOT NULL,
    configured_capabilities text[] DEFAULT ARRAY['file_receive'::text, 'preview_launch'::text, 'session_host'::text, 'ssh_host'::text, 'terminal_host'::text, 'tunnel_host'::text] NOT NULL,
    observed_capabilities text[] DEFAULT '{}'::text[] NOT NULL,
    alias text NOT NULL,
    update_health text DEFAULT 'unknown'::text NOT NULL,
    capabilities_desired_version bigint DEFAULT 1 NOT NULL,
    capabilities_observed_version bigint DEFAULT 0 NOT NULL,
    capabilities_status text DEFAULT 'pending'::text NOT NULL,
    capabilities_error_code text,
    owner_team_id text,
    personal_auto_enabled boolean DEFAULT true NOT NULL,
    machine_service_policy_generation bigint DEFAULT 1 NOT NULL,
    capabilities_applied text[] DEFAULT '{}'::text[] NOT NULL,
    reporter_version text,
    reporter_sha256 text,
    reporter_protocol_version integer,
    reporter_capability_version integer,
    device_type_detected text,
    device_type_override text,
    presence_server text,
    owned_since timestamp with time zone,
    CONSTRAINT user_machines_alias_format CHECK ((alias ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$'::text)),
    CONSTRAINT user_machines_availability_desired_version_check CHECK ((availability_desired_version >= 0)),
    CONSTRAINT user_machines_availability_mode_check CHECK ((availability_mode = ANY (ARRAY['allow_sleep'::text, 'keep_awake'::text]))),
    CONSTRAINT user_machines_availability_observed_mode_check CHECK (((availability_observed_mode IS NULL) OR (availability_observed_mode = ANY (ARRAY['allow_sleep'::text, 'keep_awake'::text])))),
    CONSTRAINT user_machines_availability_observed_version_check CHECK ((availability_observed_version >= 0)),
    CONSTRAINT user_machines_availability_status_check CHECK ((availability_status = ANY (ARRAY['applied'::text, 'pending'::text, 'unsupported'::text, 'error'::text]))),
    CONSTRAINT user_machines_capabilities_desired_version_check CHECK ((capabilities_desired_version > 0)),
    CONSTRAINT user_machines_capabilities_observed_version_check CHECK ((capabilities_observed_version >= 0)),
    CONSTRAINT user_machines_capabilities_status_check CHECK ((capabilities_status = ANY (ARRAY['pending'::text, 'applied'::text, 'offline'::text, 'error'::text]))),
    CONSTRAINT user_machines_configured_capabilities_check CHECK ((configured_capabilities <@ ARRAY['file_receive'::text, 'preview_launch'::text, 'tunnel_host'::text, 'terminal_host'::text, 'session_host'::text, 'ssh_host'::text, 'keep_awake'::text, 'environment_injection'::text])),
    CONSTRAINT user_machines_connector_generation_check CHECK ((connector_generation >= 0)),
    CONSTRAINT user_machines_connector_state_check CHECK ((connector_state = ANY (ARRAY['ready'::text, 'degraded'::text, 'unavailable'::text]))),
    CONSTRAINT user_machines_host_service_scope_check CHECK (((host_service_scope IS NULL) OR (host_service_scope = 'system'::text))),
    CONSTRAINT user_machines_host_update_rollbacks_check CHECK ((host_update_rollbacks >= 0)),
    CONSTRAINT user_machines_installation_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT user_machines_machine_service_policy_generation_check CHECK ((machine_service_policy_generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT user_machines_observed_capabilities_check CHECK ((observed_capabilities <@ ARRAY['file_receive'::text, 'preview_launch'::text, 'tunnel_host'::text, 'terminal_host'::text, 'session_host'::text, 'ssh_host'::text, 'keep_awake'::text, 'environment_injection'::text, 'file_transfer_modes'::text, 'ssh_unreachable'::text])),
    CONSTRAINT user_machines_public_identity_key_check CHECK (((public_identity_key IS NULL) OR (length(public_identity_key) BETWEEN 40 AND 256))),
    CONSTRAINT user_machines_revoked_tombstone CHECK (((state <> 'revoked'::text) OR (deleted_at IS NOT NULL))),
    CONSTRAINT user_machines_seat_state_check CHECK ((seat_state = ANY (ARRAY['reserved'::text, 'occupied'::text, 'released'::text]))),
    CONSTRAINT user_machines_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'online'::text, 'offline'::text, 'disconnected'::text, 'revoked'::text, 'deleted'::text]))),
    CONSTRAINT user_machines_update_health_check CHECK ((update_health = ANY (ARRAY['unknown'::text, 'healthy'::text, 'recovery_required'::text]))),
    CONSTRAINT user_machines_worker_generation_check CHECK ((worker_generation >= 0)),
    CONSTRAINT user_machines_worker_service_scope_check CHECK ((worker_service_scope = ANY (ARRAY['unknown'::text, 'user'::text, 'system'::text]))),
    CONSTRAINT user_machines_workspace_root_check CHECK (((workspace_root ~ '^/'::text) OR ((workspace_root ~ '^[A-Za-z]:'::text) AND (SUBSTRING(workspace_root FROM 3 FOR 1) = chr(92))) OR (SUBSTRING(workspace_root FROM 1 FOR 2) = (chr(92) || chr(92))))),
    CONSTRAINT user_machines_environment_id_key UNIQUE (environment_id),
    CONSTRAINT user_machines_id_user_id_unique UNIQUE (id, user_id)
)
WITH (autovacuum_analyze_threshold='5000', autovacuum_analyze_scale_factor='1', autovacuum_vacuum_threshold='2000');
ALTER TABLE paperboat.user_machines
    ADD CONSTRAINT user_machines_pkey PRIMARY KEY (id);
CREATE UNIQUE INDEX user_machines_active_alias ON paperboat.user_machines USING btree (user_id, lower(alias)) WHERE ((deleted_at IS NULL) AND (owner_team_id IS NULL));
CREATE INDEX user_machines_owner_state ON paperboat.user_machines USING btree (user_id, state);
CREATE INDEX user_machines_provider_route_client ON paperboat.user_machines USING btree (provider_route_client_id) WHERE (provider_route_client_id IS NOT NULL);
CREATE UNIQUE INDEX user_machines_public_identity_key ON paperboat.user_machines USING btree (public_identity_key) WHERE ((public_identity_key IS NOT NULL) AND (deleted_at IS NULL));
CREATE INDEX user_machines_team_alias ON paperboat.user_machines USING btree (owner_team_id, lower(alias)) WHERE ((deleted_at IS NULL) AND (owner_team_id IS NOT NULL));
CREATE INDEX user_machines_team_owner ON paperboat.user_machines USING btree (owner_team_id) WHERE (owner_team_id IS NOT NULL);
CREATE INDEX user_machines_final_delete ON paperboat.user_machines USING btree (COALESCE(deleted_at, revoked_at, created_at), id) WHERE ((deleted_at IS NOT NULL) OR (revoked_at IS NOT NULL));
CREATE INDEX user_machines_presence_unheld ON paperboat.user_machines USING btree (id) WHERE ((state = 'online'::text) AND online AND (presence_server IS NULL));

-- Functions

CREATE FUNCTION paperboat.accessor_machine_gone() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 PERFORM paperboat.tunnel_access_changed(ARRAY(SELECT t.id FROM paperboat.tunnels t WHERE t.account_id = OLD.user_id AND t.deleted_at IS NULL AND t.access_mode <> 'public'));
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.account_machine_ids(wanted_user text) RETURNS text[]
    LANGUAGE sql STABLE
    AS $$
 SELECT coalesce(array_agg(id), '{}'::text[]) FROM paperboat.user_machines WHERE user_id = wanted_user AND deleted_at IS NULL
$$;

CREATE FUNCTION paperboat.advance_peer_network_for_environment() RETURNS trigger
    LANGUAGE plpgsql
    SET enable_seqscan TO 'off'
    SET plan_cache_mode TO 'force_custom_plan'
    AS $$
DECLARE
  ids text[] := ARRAY(
    SELECT a.cli_client_session_id FROM user_machine_access_sessions a WHERE a.user_id = NEW.owner_user_id AND a.environment_id = NEW.id
    UNION SELECT a.user_machine_id FROM user_machine_access_sessions a WHERE a.user_id = NEW.owner_user_id AND a.environment_id = NEW.id);
BEGIN
  UPDATE peer_network_identities n
  SET relay_revocation_generation = n.config_generation + 1, config_generation = n.config_generation + 1, updated_at = now()
  WHERE n.user_id = NEW.owner_user_id AND n.endpoint_id = ANY (ids);
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.advance_peer_network_for_machine() RETURNS trigger
    LANGUAGE plpgsql
    SET enable_seqscan TO 'off'
    SET plan_cache_mode TO 'force_custom_plan'
    AS $$
DECLARE
  fence boolean := NOT (OLD.state IN ('online','offline') AND NEW.state IN ('online','offline'))
    OR ROW(OLD.seat_state, OLD.revoked_at, OLD.deleted_at, OLD.installation_generation)
       IS DISTINCT FROM ROW(NEW.seat_state, NEW.revoked_at, NEW.deleted_at, NEW.installation_generation);
  ids text[] := ARRAY(
    SELECT NEW.id
    UNION SELECT a.cli_client_session_id FROM user_machine_access_sessions a WHERE a.user_id = NEW.user_id AND a.user_machine_id = NEW.id);
BEGIN
  UPDATE peer_network_identities n
  SET relay_revocation_generation = CASE WHEN fence AND n.endpoint_id = NEW.id THEN n.config_generation + 1 ELSE n.relay_revocation_generation END,
      config_generation = n.config_generation + 1, updated_at = now()
  WHERE n.user_id = NEW.user_id AND n.endpoint_id = ANY (ids);
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.assign_user_machine_fallback_alias() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.alias IS NULL THEN
    NEW.alias := 'machine-' || substr(md5(NEW.id), 1, 12);
  END IF;
  RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.control_environment_config_sync_revocation() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_temp'
    AS $$
BEGIN
  IF OLD.desired_state = 'active' AND NEW.desired_state <> 'active' THEN
    PERFORM revoke_config_sync_for_environment(NEW.id);
  END IF;
  RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.control_helper_config_sync_revocation() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_temp'
    AS $$
BEGIN
  IF OLD.state = 'active' AND NEW.state <> 'active' THEN
    PERFORM revoke_config_sync_for_environment(NEW.environment_id);
  END IF;
  RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.delete_machine_environment_operations() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 UPDATE control_config_repository_lease_authority SET
  lease_id=NULL,assignment_id=NULL,environment_id=NULL,machine_id=NULL,
  installation_generation=NULL,base_remote_revision=NULL,operation_id=NULL,
  acquired_at=NULL,expires_at=NULL,revoked_at=NULL,version=version+1,updated_at=now()
 WHERE environment_id=OLD.id;
 DELETE FROM control_config_repository_lease_operations WHERE environment_id=OLD.id;
 DELETE FROM control_config_repository_access_operations WHERE environment_id=OLD.id;
 DELETE FROM control_config_credentials WHERE environment_id=OLD.id;
 DELETE FROM helper_identity_renewals WHERE environment_id=OLD.id;
 DELETE FROM lazy_access_policies WHERE environment_id=OLD.id;
 DELETE FROM user_machine_update_observations WHERE environment_id=OLD.id;
 RETURN OLD;
END $$;

CREATE FUNCTION paperboat.delete_machine_operational_references() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 DELETE FROM user_favorites WHERE (kind='machine' AND resource_id=OLD.id)
  OR (kind='session' AND resource_id IN (SELECT id FROM user_machine_terminal_sessions WHERE user_machine_id=OLD.id))
  OR (kind='preview' AND resource_id IN (SELECT id FROM preview_leases WHERE owner_machine_id=OLD.id));
 -- Endpoint certificates have independent signers, so they
 -- belong to the enrolled endpoint, never to its ENV signing key.
 DELETE FROM peer_endpoint_enrollment_requests WHERE endpoint_id=OLD.id
  OR endpoint_id IN (SELECT id FROM cli_client_sessions WHERE user_machine_id=OLD.id);
 DELETE FROM peer_endpoint_certificates WHERE endpoint_id=OLD.id
  OR endpoint_id IN (SELECT id FROM cli_client_sessions WHERE user_machine_id=OLD.id);
 DELETE FROM control_environments WHERE id=OLD.environment_id;
 DELETE FROM environment_vault_personal_rotation_scopes WHERE machine_id=OLD.id;
 DELETE FROM environment_vault_scopes WHERE machine_id=OLD.id;
 DELETE FROM control_config_repository_access_operations WHERE machine_id=OLD.id;
 RETURN OLD;
END $$;

CREATE FUNCTION paperboat.end_browser_ports_of_moved_machine() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE ended text[];
BEGIN
 WITH gone AS (UPDATE lazy_access_policies p SET deleted_at = now(), updated_at = now(), generation = p.generation + 1
  WHERE p.machine_id = NEW.id AND p.deleted_at IS NULL RETURNING p.id)
 SELECT array_agg(gone.id) INTO ended FROM gone;
 UPDATE team_resource_grants g SET active = false, generation = g.generation + 1 WHERE g.resource_kind = 'lazy_policy' AND g.resource_id = ANY(ended) AND g.active;
 UPDATE team_resource_bindings b SET active = false, generation = b.generation + 1 WHERE b.resource_kind = 'lazy_policy' AND b.resource_id = ANY(ended) AND b.active;
 RETURN NULL;
END
$$;

CREATE FUNCTION paperboat.end_removed_machine_recording_shares() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 DELETE FROM recording_shares WHERE machine_id = NEW.id;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.end_team_entries_of_ended_machine() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 UPDATE paperboat.team_resource_bindings SET active=false, generation=generation+1
 WHERE resource_kind='machine' AND resource_id=NEW.id AND active;
 DELETE FROM paperboat.team_machine_requests WHERE machine_id=NEW.id;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.fold_account_topic_bumps(batch integer) RETURNS bigint
    LANGUAGE sql
    AS $$
 WITH moved AS (
  DELETE FROM paperboat.account_topic_bumps WHERE id IN (SELECT id FROM paperboat.account_topic_bumps ORDER BY id LIMIT batch)
  RETURNING account_id, topic, amount),
 counts AS (SELECT account_id, topic, sum(amount) AS n, count(*) AS bumps FROM moved GROUP BY account_id, topic),
 folded AS (
  INSERT INTO paperboat.account_topic_base(account_id, topic, generation, updated_at)
  SELECT account_id, topic, n, now() FROM counts
  ON CONFLICT (account_id, topic) DO UPDATE SET generation = paperboat.account_topic_base.generation + EXCLUDED.generation, updated_at = now()),
 moved_teams AS (
  DELETE FROM paperboat.team_topic_bumps WHERE id IN (SELECT id FROM paperboat.team_topic_bumps ORDER BY id LIMIT batch)
  RETURNING team_id, topic),
 team_counts AS (SELECT team_id, topic, count(*) AS n FROM moved_teams GROUP BY team_id, topic),
 folded_teams AS (
  INSERT INTO paperboat.team_topic_base(team_id, topic, generation)
  SELECT team_id, topic, n FROM team_counts
  ON CONFLICT (team_id, topic) DO UPDATE SET generation = paperboat.team_topic_base.generation + EXCLUDED.generation)
 SELECT greatest((SELECT sum(bumps) FROM counts), (SELECT sum(n) FROM team_counts), 0)::bigint;
$$;

CREATE FUNCTION paperboat.keep_held_presence() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.online THEN
    NEW.last_seen_at := '9999-12-31 00:00:00+00';
  ELSE
    NEW.presence_server := NULL;
    NEW.last_seen_at := least(NEW.last_seen_at, now());
  END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.keep_machine_name() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 space text := CASE WHEN NEW.owner_team_id IS NULL THEN NEW.user_id ELSE 'team:' || NEW.owner_team_id END;
BEGIN
 IF TG_OP = 'UPDATE' THEN
  IF NEW.alias = OLD.alias AND NEW.owner_team_id IS NOT DISTINCT FROM OLD.owner_team_id AND NEW.user_id = OLD.user_id
   AND NEW.deleted_at IS NOT DISTINCT FROM OLD.deleted_at AND NEW.revoked_at IS NOT DISTINCT FROM OLD.revoked_at THEN RETURN NULL; END IF;
  DELETE FROM workspace_names WHERE machine_id = NEW.id;
 END IF;
 IF NEW.deleted_at IS NOT NULL OR (NEW.owner_team_id IS NOT NULL AND NEW.revoked_at IS NOT NULL) THEN RETURN NULL; END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended(space, 0));
 INSERT INTO workspace_names(workspace, name, machine_id) VALUES (space, lower(NEW.alias), NEW.id) ON CONFLICT DO NOTHING;
 IF NOT FOUND THEN
  RAISE EXCEPTION 'this name is already used in the workspace' USING ERRCODE = '23505', CONSTRAINT = 'user_machines_owner_alias';
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.machine_access_decision(actor text, machine text, capability text, scope_set boolean, scope_team text) RETURNS TABLE(workspace text, reason text, policy_version bigint)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 m user_machines;
 team text;
BEGIN
 SELECT * INTO m FROM user_machines WHERE id=machine AND deleted_at IS NULL;
 IF NOT FOUND THEN
  RETURN QUERY SELECT 'personal:'||actor, 'not_found'::text, NULL::bigint;
  RETURN;
 END IF;
 IF scope_set THEN
  team := scope_team;
 ELSIF NOT (m.user_id=actor AND m.owner_team_id IS NULL) THEN
  -- No selector: the team that allows it, else a team the actor is in, else the owning team.
  SELECT b.team_id INTO team FROM team_resource_bindings b
  WHERE b.resource_kind='machine' AND b.resource_id=machine AND b.active
  ORDER BY team_machine_capability_allowed(actor, b.team_id, machine, capability) DESC,
   EXISTS(SELECT 1 FROM team_members tm WHERE tm.team_id=b.team_id AND tm.account_id=actor AND tm.active) DESC, b.team_id
  LIMIT 1;
  team := coalesce(team, m.owner_team_id);
  IF team IS NULL THEN
   RETURN QUERY SELECT 'personal:'||actor, 'machine_not_in_workspace'::text, NULL::bigint;
   RETURN;
  END IF;
 END IF;
 IF team IS NULL THEN
  RETURN QUERY SELECT 'personal:'||actor,
   CASE WHEN machine_capability_allowed(actor, machine, capability) AND m.user_id=actor AND m.owner_team_id IS NULL THEN NULL
    WHEN m.user_id=actor AND m.owner_team_id IS NULL AND m.revoked_at IS NULL THEN 'policy'
    ELSE 'machine_not_in_workspace' END,
   (SELECT p.version FROM workspace_policies p WHERE p.owner_account=actor);
  RETURN;
 END IF;
 RETURN QUERY SELECT 'team:'||team,
  CASE WHEN team_machine_capability_allowed(actor, team, machine, capability) THEN NULL
   WHEN NOT EXISTS(SELECT 1 FROM team_members tm WHERE tm.team_id=team AND tm.account_id=actor AND tm.active) THEN 'machine_not_in_workspace'
   WHEN NOT team_member_sso_ok(team, actor) THEN 'team_sso_required'
   WHEN NOT team_machine_bound_for(actor, team, machine) THEN 'machine_not_in_workspace'
   ELSE 'policy' END,
  (SELECT p.version FROM workspace_policies p WHERE p.team_id=team);
END $$;

CREATE FUNCTION paperboat.machine_approval_stands(actor text, machine text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT (machine_removal_allowed(actor, machine) OR EXISTS(SELECT 1 FROM user_machines m WHERE m.id = machine AND m.deleted_at IS NULL AND m.owner_team_id IS NOT NULL
   AND team_paid_entitled(m.owner_team_id) AND NOT isempty(workspace_policy_rule_ports(actor, m.owner_team_id, m.id, 'machine_manage'))))
  AND NOT EXISTS(SELECT 1 FROM user_machines m JOIN teams t ON t.team_id = m.owner_team_id WHERE m.id = machine AND t.suspended)
$$;

CREATE FUNCTION paperboat.machine_audience(wanted_machine text) RETURNS text[]
    LANGUAGE sql STABLE
    AS $$
 SELECT coalesce(array_agg(DISTINCT audience.id), '{}'::text[]) FROM (
  SELECT peer.id FROM paperboat.user_machines own
   JOIN paperboat.user_machines peer ON peer.user_id = own.user_id AND peer.deleted_at IS NULL
   WHERE own.id = wanted_machine AND (own.owner_team_id IS NULL OR peer.id = own.id)
  UNION
  SELECT peer.id FROM paperboat.user_machines own
   JOIN paperboat.team_members member ON member.team_id = own.owner_team_id AND member.active
   JOIN paperboat.user_machines peer ON peer.user_id = member.account_id AND peer.deleted_at IS NULL
   WHERE own.id = wanted_machine AND own.owner_team_id IS NOT NULL
  UNION
  SELECT peer.id FROM paperboat.team_resource_bindings b
   CROSS JOIN LATERAL paperboat.workspace_policy_audience(b.team_id, wanted_machine) AS allowed(account_id)
   JOIN paperboat.user_machines peer ON peer.user_id = allowed.account_id AND peer.deleted_at IS NULL
   WHERE b.resource_kind = 'machine' AND b.resource_id = wanted_machine AND b.active
 ) audience
$$;

CREATE FUNCTION paperboat.machine_audience_accounts(wanted_machine text) RETURNS text[]
    LANGUAGE sql STABLE
    AS $$ SELECT paperboat.machines_audience_accounts(ARRAY[wanted_machine]) $$;

CREATE FUNCTION paperboat.machine_capability_allowed(actor text, machine text, capability text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT capability=ANY(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access']) AND (
  (EXISTS(SELECT 1 FROM user_machines WHERE id=machine AND user_id=actor AND owner_team_id IS NULL AND revoked_at IS NULL AND deleted_at IS NULL)
   -- the owner's personal policy is the home policy: no deny rule for the action there, no deny lookup (lists call this per row)
   AND NOT (EXISTS(SELECT 1 FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = capability AND r.deny
     WHERE w.owner_account = actor) AND machine_policy_denies(actor, machine, capability)))
  OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=machine AND b.active AND team_machine_capability_allowed(actor,b.team_id,machine,capability))
 ));
END
$$;

CREATE FUNCTION paperboat.machine_details_visible(actor text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM user_machines m WHERE m.id = machine AND m.owner_team_id IS NULL AND m.user_id = actor)
  OR EXISTS(SELECT 1 FROM team_resource_bindings b JOIN teams t ON t.team_id = b.team_id
   JOIN team_members member ON member.team_id = b.team_id AND member.account_id = actor AND member.active
   WHERE b.resource_kind = 'machine' AND b.resource_id = machine AND b.active AND (t.owner_account = actor OR member.role = 'admin')
    AND team_machine_bound_for(actor, b.team_id, machine))
  OR machine_upkeep_allowed(actor, machine)
  OR EXISTS(SELECT 1 FROM unnest(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage']) cap
   WHERE machine_capability_allowed(actor, machine, cap)));
END
$$;

CREATE FUNCTION paperboat.machine_management_allowed(actor text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=machine AND m.deleted_at IS NULL AND (
  (m.owner_team_id IS NULL AND m.user_id=actor) OR EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) WHERE t.team_id=m.owner_team_id AND t.deleted_at IS NULL AND NOT t.suspended AND member.account_id=actor AND member.active AND (t.owner_account=actor OR member.role='admin')
   AND team_member_sso_ok(t.team_id,actor))
 )));
END
$$;

CREATE FUNCTION paperboat.machine_policy_denied_ports(actor text, machine text, capability text) RETURNS int4multirange
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce(range_agg(r.ports), '{}')
  FROM user_machines m
  -- two indexed lookups (workspace_policies_owner / team_id), not one CASE join no index serves
  JOIN LATERAL (SELECT w.id FROM workspace_policies w WHERE m.owner_team_id IS NULL AND w.owner_account = m.user_id
   UNION ALL SELECT w.id FROM workspace_policies w WHERE w.team_id = m.owner_team_id) p ON true
  JOIN workspace_policy_rules r ON r.policy_id = p.id AND r.action = capability AND r.deny
  WHERE m.id = machine
   AND (r.subject_kind = 'all' OR (m.owner_team_id IS NULL AND actor = m.user_id AND ((r.subject_kind = 'role' AND r.subject_id IN ('owner', 'admin', 'member'))
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = p.id AND g.group_name = r.subject_id AND g.account_id = actor)))))
   AND (r.target_kind = 'all_machines'
     OR (r.target_kind = 'machine' AND r.target_id = m.id)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = m.id))));
END
$$;

CREATE FUNCTION paperboat.machine_policy_denies(actor text, machine text, capability text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN paperboat.machine_policy_denied_ports(actor, machine, capability) @> int4range(1, 65536);
END
$$;

CREATE FUNCTION paperboat.machine_policy_denies_port(actor text, machine text, capability text, port integer) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN paperboat.machine_policy_denied_ports(actor, machine, capability) @> port;
END
$$;

CREATE FUNCTION paperboat.machine_removal_allowed(actor text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=machine AND m.deleted_at IS NULL AND (
  (m.owner_team_id IS NULL AND m.user_id=actor) OR EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) WHERE t.team_id=m.owner_team_id AND t.deleted_at IS NULL AND member.account_id=actor AND member.active AND (t.owner_account=actor OR member.role='admin'))
 )));
END
$$;

CREATE FUNCTION paperboat.machine_switches(machine text, current text[]) RETURNS text[]
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT ARRAY(SELECT DISTINCT c FROM unnest(
   array_remove(array_remove(array_remove(array_remove(array_remove(array_remove(coalesce(current, '{}'::text[]),
     'terminal_host'), 'session_host'), 'ssh_host'), 'file_receive'), 'preview_launch'), 'tunnel_host')
   || CASE WHEN machine_policy_denies('', machine, 'terminal') THEN '{}'::text[] ELSE ARRAY['terminal_host','session_host'] END
   || CASE WHEN machine_policy_denies('', machine, 'managed_ssh') THEN '{}'::text[] ELSE ARRAY['ssh_host'] END
   || CASE WHEN machine_policy_denies('', machine, 'files') THEN '{}'::text[] ELSE ARRAY['file_receive'] END
   || CASE WHEN machine_policy_denies('', machine, 'preview_manage') THEN '{}'::text[] ELSE ARRAY['preview_launch'] END
   || CASE WHEN machine_policy_denies('', machine, 'tunnel_manage') THEN '{}'::text[] ELSE ARRAY['tunnel_host'] END) c ORDER BY c);
$$;

CREATE FUNCTION paperboat.machine_upkeep_allowed(actor text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN machine_management_allowed(actor, machine) OR coalesce((SELECT team_machine_bound_for(actor, t.team_id, m.id)
   AND NOT isempty(workspace_policy_rule_ports(actor, t.team_id, m.id, 'machine_manage'))
  FROM user_machines m JOIN teams t ON t.team_id = m.owner_team_id AND NOT t.suspended WHERE m.id = machine
   -- Most teams have no such rule: lists ask for every machine.
   AND EXISTS(SELECT 1 FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = 'machine_manage' AND NOT r.deny
    WHERE w.team_id = m.owner_team_id)), false);
END
$$;

CREATE FUNCTION paperboat.move_service_addresses() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 left_ text := coalesce(OLD.owner_team_id, OLD.user_id);
 account text := CASE WHEN NEW.owner_team_id IS NULL THEN NEW.user_id END;
 moved text[] := ARRAY(SELECT n.id FROM machine_port_names n WHERE n.machine_id = NEW.id AND coalesce(n.owner_team_id, n.owner_account_id) = left_);
BEGIN
 UPDATE machine_port_names n SET scope = 'machine', owner_account_id = account, owner_team_id = NEW.owner_team_id,
   name = CASE WHEN EXISTS(SELECT 1 FROM machine_port_names o WHERE o.machine_id = NEW.id AND o.name = n.name AND o.device_id IS NOT DISTINCT FROM n.device_id
     AND coalesce(o.owner_team_id, o.owner_account_id) = coalesce(NEW.owner_team_id, account)) THEN left(n.name, 56) || '-' || left(md5(n.id), 6) ELSE n.name END
  WHERE n.id = ANY(moved);
 UPDATE machine_port_names p SET address = a.address
  FROM (SELECT o.id, row_number() OVER (ORDER BY o.id) AS n FROM machine_port_names o WHERE o.id = ANY(moved) AND o.kind = 'host') o
  JOIN take_service_addresses(NEW.owner_team_id, account, (SELECT count(*) FROM machine_port_names WHERE id = ANY(moved) AND kind = 'host')::integer) a ON a.n = o.n
  WHERE p.id = o.id;
 UPDATE machine_subnet_hosts h SET address = a.address
  FROM (SELECT s.service_id, s.ip, row_number() OVER (ORDER BY s.service_id, s.ip) AS n FROM machine_subnet_hosts s WHERE s.service_id = ANY(moved)) o
  JOIN take_service_addresses(NEW.owner_team_id, account, (SELECT count(*) FROM machine_subnet_hosts s WHERE s.service_id = ANY(moved))::integer) a ON a.n = o.n
  WHERE h.service_id = o.service_id AND h.ip = o.ip;
 INSERT INTO machine_front_desks(machine_id, workspace, port, scheme, updated_by, updated_at)
  SELECT d.machine_id, coalesce(NEW.owner_team_id, 'personal'), d.port, d.scheme, d.updated_by, d.updated_at FROM machine_front_desks d
  WHERE d.machine_id = NEW.id AND d.workspace = coalesce(OLD.owner_team_id, 'personal') ON CONFLICT DO NOTHING;
 DELETE FROM machine_front_desks d WHERE d.machine_id = NEW.id AND d.workspace = coalesce(OLD.owner_team_id, 'personal')
  AND d.workspace <> coalesce(NEW.owner_team_id, 'personal');
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.notify_environment_carriers() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'carrier:' || r.id) FROM paperboat.control_routes r WHERE r.environment_id = NEW.id AND r.kind = 'runtime_https_wss';
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.notify_machine_carriers() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'carrier:' || a.route_id) FROM paperboat.runtime_carrier_attachments a WHERE a.machine_id = NEW.id;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.notify_machine_identity() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'identity:' || CASE WHEN TG_TABLE_NAME = 'user_machines' THEN to_jsonb(OLD)->>'id' ELSE to_jsonb(OLD)->>'machine_id' END);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.notify_presence_lost() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'presence-lost:' || OLD.presence_server || ':' || OLD.id);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_access_session_topic(machine_ids text[]) RETURNS void
    LANGUAGE sql
    AS $$
 WITH bumped AS (
  INSERT INTO paperboat.machine_topic_generations(machine_id,topic,generation,updated_at)
  SELECT m.id,'machine_access',1,now() FROM paperboat.user_machines m
  WHERE m.id = ANY (machine_ids)
  ON CONFLICT (machine_id,topic) DO UPDATE SET generation=paperboat.machine_topic_generations.generation+1,updated_at=now()
  RETURNING machine_id)
 SELECT pg_notify('machine_events',machine_id) FROM bumped;
$$;

CREATE FUNCTION paperboat.publish_account_topic(account_ids text[], wanted_topic text) RETURNS void
    LANGUAGE sql
    AS $$
 WITH bumped AS (
  INSERT INTO paperboat.account_topic_bumps(account_id, topic)
  SELECT u.id, wanted_topic FROM paperboat.users u WHERE u.id = ANY (account_ids)
  RETURNING account_id)
 SELECT pg_notify('machine_events',CASE wanted_topic WHEN 'machine_updates' THEN 'app:' ELSE 'account:' END||account_id),
  CASE WHEN paperboat.topic_invalidates_peer_policy(wanted_topic) THEN pg_notify('machine_events','policy:account:'||account_id) END
 FROM bumped;
$$;

CREATE FUNCTION paperboat.publish_held_files() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE holders text[];
BEGIN
 SELECT array_agg(DISTINCT r.held_machine_id) INTO holders FROM paperboat.team_inbox_requests r
  WHERE r.stored_machine_id=NEW.id AND r.held_machine_id IS NOT NULL AND r.status IN ('approved','consumed');
 IF holders IS NOT NULL THEN
  PERFORM paperboat.publish_machine_topic(holders, 'stored_files');
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_machine_access_session() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(ARRAY[NEW.user_machine_id], 'machine_access');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_machine_availability() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(ARRAY[NEW.id], 'config');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_machine_inventory() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machines_audience(ARRAY[NEW.id], 'inventory');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_machine_inventory_inserted() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_account_topic(ARRAY(SELECT DISTINCT user_id FROM inserted), 'inventory');
  PERFORM paperboat.publish_team_topics(ARRAY(SELECT DISTINCT owner_team_id FROM inserted WHERE owner_team_id IS NOT NULL), ARRAY['inventory']);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_machine_mesh_membership() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machines_audience(ARRAY[NEW.id], 'peer_network');
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_machine_topic(machine_ids text[], wanted_topic text) RETURNS void
    LANGUAGE sql
    AS $$
 WITH bumped AS (
  INSERT INTO paperboat.machine_topic_generations(machine_id,topic,generation,updated_at)
  SELECT m.id,wanted_topic,1,now() FROM paperboat.user_machines m
  WHERE m.id = ANY (machine_ids)
  ON CONFLICT (machine_id,topic) DO UPDATE SET generation=paperboat.machine_topic_generations.generation+1,updated_at=now()
  RETURNING machine_id)
 SELECT pg_notify('machine_events',machine_id),
  CASE WHEN paperboat.topic_invalidates_peer_policy(wanted_topic) THEN pg_notify('machine_events','policy:'||machine_id) END
 FROM bumped;
$$;

CREATE FUNCTION paperboat.publish_machines_audience(wanted text[], wanted_topic text) RETURNS void
    LANGUAGE plpgsql
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
DECLARE
  whole text[];
  others text[];
  audience text[];
BEGIN
  WITH held AS (
    SELECT owner_team_id AS team_id, id AS machine_id, true AS own FROM paperboat.user_machines WHERE id = ANY (wanted) AND owner_team_id IS NOT NULL
    UNION ALL
    SELECT team_id, resource_id, false FROM paperboat.team_resource_bindings WHERE resource_kind = 'machine' AND resource_id = ANY (wanted) AND active),
  teams AS (
    SELECT h.team_id, bool_or(h.own) AND wanted_topic IN ('machine_services', 'peer_network')
      OR count(DISTINCT h.machine_id) * (SELECT count(*) FROM paperboat.team_members m WHERE m.team_id = h.team_id AND m.active) > 100000 AS whole
    FROM held h GROUP BY h.team_id)
  SELECT coalesce(array_agg(t.team_id) FILTER (WHERE t.whole), '{}'), coalesce(array_agg(t.team_id) FILTER (WHERE NOT t.whole), '{}')
  INTO whole, others FROM teams t;
  audience := paperboat.machines_audience_accounts(wanted, whole);
  whole := whole || ARRAY(SELECT t FROM unnest(others) t WHERE NOT EXISTS (
    SELECT account_id FROM paperboat.team_members WHERE team_id = t AND active EXCEPT SELECT unnest(audience)));
  IF cardinality(whole) > 0 THEN
    audience := ARRAY(SELECT unnest(audience) EXCEPT SELECT account_id FROM paperboat.team_members WHERE team_id = ANY (whole) AND active);
    PERFORM paperboat.publish_team_topics(whole, ARRAY[wanted_topic]);
  END IF;
  PERFORM paperboat.publish_account_topic(audience, wanted_topic);
END $$;

CREATE FUNCTION paperboat.publish_peer_policy_machine() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE r record;
BEGIN
  IF TG_OP = 'DELETE' THEN r := OLD; ELSE r := NEW; END IF;
  IF TG_OP = 'UPDATE'
     AND (OLD.seat_state, OLD.revoked_at, OLD.deleted_at, OLD.installation_generation, OLD.environment_id, OLD.owner_team_id, OLD.user_id, OLD.configured_capabilities, OLD.observed_capabilities)
         IS NOT DISTINCT FROM (NEW.seat_state, NEW.revoked_at, NEW.deleted_at, NEW.installation_generation, NEW.environment_id, NEW.owner_team_id, NEW.user_id, NEW.configured_capabilities, NEW.observed_capabilities)
     AND OLD.state IN ('online', 'offline') AND NEW.state IN ('online', 'offline') THEN
    PERFORM paperboat.publish_peer_policy(ARRAY[NEW.id]
      || ARRAY(SELECT 'account:' || s.user_id FROM paperboat.user_machine_access_sessions s
               WHERE s.user_machine_id = NEW.id AND s.state = 'active' AND s.terminal_role IN ('viewer', 'interactive')));
    RETURN NULL;
  END IF;
  PERFORM paperboat.publish_peer_policy(ARRAY[r.id, 'account:' || r.user_id]
    || CASE WHEN TG_OP = 'UPDATE' THEN ARRAY['account:' || OLD.user_id] ELSE '{}'::text[] END
    || paperboat.peer_policy_team_keys(ARRAY(SELECT x FROM unnest(ARRAY[r.owner_team_id, CASE WHEN TG_OP = 'UPDATE' THEN OLD.owner_team_id END]) x WHERE x IS NOT NULL)));
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_peer_policy_machine_service() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_peer_policy(ARRAY[NEW.id, 'account:' || NEW.user_id]);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.refresh_machine_switches(machines text[]) RETURNS void
    LANGUAGE sql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 UPDATE user_machines m SET configured_capabilities = machine_switches(m.id, m.configured_capabilities), version = version + 1
 WHERE m.id = ANY(machines) AND m.deleted_at IS NULL AND m.revoked_at IS NULL
   AND m.configured_capabilities IS DISTINCT FROM machine_switches(m.id, m.configured_capabilities);
$$;

CREATE FUNCTION paperboat.refresh_machine_switches_row() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.refresh_machine_switches(ARRAY[NEW.id]);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.reserve_machine_hostname(machine text, service_port integer, candidate text) RETURNS text
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE base text := substring(candidate from position('.' in candidate)+1); result text;
BEGIN
 INSERT INTO managed_hostnames(hostname,resource_kind,resource_id,port,domain,machine_id)
 SELECT candidate,'machine',machine,service_port,base,machine
 WHERE NOT EXISTS (SELECT 1 FROM tunnel_address_holds h WHERE h.hostname=candidate AND (h.kind='incoming' OR h.until>now()))
 ON CONFLICT DO NOTHING;
 SELECT hostname INTO result FROM managed_hostnames WHERE resource_kind='machine' AND resource_id=machine AND port=service_port AND domain=base;
 RETURN coalesce(result,'');
END $$;

CREATE FUNCTION paperboat.revoke_account_e2ee_keys_for_machine() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL OR
     OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL THEN
    UPDATE account_e2ee_keys
    SET revoked_at = coalesce(revoked_at, NEW.revoked_at, NEW.deleted_at, now()),
        revocation_reason = coalesce(revocation_reason, 'machine_removed'),
        updated_at = coalesce(NEW.revoked_at, NEW.deleted_at, now())
    WHERE user_machine_id = NEW.id AND revoked_at IS NULL;
  END IF;
  RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.revoke_machine_environment() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 UPDATE control_environments SET desired_state='revoked',revoked_at=coalesce(revoked_at,now()),
  desired_version=desired_version+1,updated_at=now()
 WHERE id=NEW.environment_id AND desired_state<>'revoked';
 UPDATE control_helpers SET state='revoked',revoked_at=now(),updated_at=now()
 WHERE environment_id=NEW.environment_id AND state IN ('pending','active') AND revoked_at IS NULL;
 UPDATE control_helper_enrollments SET state='revoked',revoked_at=now()
 WHERE environment_id=NEW.environment_id AND state='pending' AND revoked_at IS NULL;
 UPDATE control_connector_generations SET state='revoked',revoked_at=now(),version=version+1,updated_at=now()
 WHERE environment_id=NEW.environment_id AND state IN ('pending','admitted','draining') AND revoked_at IS NULL;
 UPDATE control_routes SET desired_state=CASE WHEN applied_node_id IS NULL THEN 'detached' ELSE 'detaching' END,
  desired_revision=desired_revision+1,version=version+1,updated_at=now()
 WHERE environment_id=NEW.environment_id AND desired_state NOT IN ('detaching','detached');
 PERFORM revoke_config_sync_for_environment(NEW.environment_id);
 UPDATE cli_client_sessions SET state='revoked',revoked_at=coalesce(revoked_at,now()),
  revocation_reason=coalesce(revocation_reason,'machine_removed'),version=version+1
 WHERE user_machine_id=NEW.id AND state='active';
 UPDATE cli_access_tokens SET revoked_at=coalesce(revoked_at,now())
 WHERE cli_client_session_id IN (SELECT id FROM cli_client_sessions WHERE user_machine_id=NEW.id);
 UPDATE cli_refresh_tokens SET state='revoked',revoked_at=coalesce(revoked_at,now())
 WHERE cli_client_session_id IN (SELECT id FROM cli_client_sessions WHERE user_machine_id=NEW.id) AND state<>'revoked';
 UPDATE user_machine_access_sessions SET state='revoked',revoked_at=coalesce(revoked_at,now()),
  revocation_reason=coalesce(revocation_reason,'user_machine_revoked'),updated_at=now()
 WHERE user_machine_id=NEW.id AND state='active';
 INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,idempotency_key,metadata)
 VALUES('event_'||gen_random_uuid()::text,NEW.user_id,'system','machine.revoked','user_machine',NEW.id,
  'machine.revoked:'||NEW.id,jsonb_build_object('alias',NEW.alias))
 ON CONFLICT(event_type,resource_type,resource_id,idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.revoke_removed_machine_peer_identity() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  UPDATE paperboat.peer_network_identities SET revoked_at = now()
  WHERE role = 'machine' AND endpoint_id = NEW.id AND revoked_at IS NULL;
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.revoke_unavailable_shared_terminal_target() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF NEW.state<>'online' OR NOT NEW.online OR NEW.revoked_at IS NOT NULL OR NEW.deleted_at IS NOT NULL OR NOT NEW.configured_capabilities @> ARRAY['terminal_host'] OR NOT NEW.observed_capabilities @> ARRAY['terminal_host'] THEN
  UPDATE user_machine_access_sessions SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='terminal_host_unavailable'
   WHERE user_machine_id=NEW.id AND state='active' AND terminal_role IN ('viewer','interactive');
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.tombstone_revoked_machine() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 NEW.deleted_at=coalesce(NEW.deleted_at,now());
 NEW.revoked_at=coalesce(NEW.revoked_at,now());
 NEW.online=false;
 NEW.seat_state='released';
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.waited_topics(machine text, account text) RETURNS TABLE(name text, total bigint)
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
  RETURN QUERY SELECT g.topic, sum(g.generation)::bigint FROM (
    SELECT m.topic, m.generation FROM paperboat.machine_topic_generations m WHERE m.machine_id = machine
    UNION ALL SELECT a.topic, a.generation FROM paperboat.account_topic_generations a WHERE a.account_id = account
    UNION ALL SELECT 'team:', 0
    UNION ALL SELECT 'team:' || t.team_id, 0 FROM paperboat.team_members t WHERE t.account_id = account AND t.active) g GROUP BY g.topic;
END $$;

-- Views

CREATE VIEW paperboat.live_user_machines AS
 SELECT * FROM paperboat.user_machines WHERE deleted_at IS NULL AND revoked_at IS NULL;

-- Triggers

CREATE TRIGGER control_environment_config_sync_revocation_trigger AFTER UPDATE OF desired_state ON paperboat.control_environments FOR EACH ROW EXECUTE FUNCTION paperboat.control_environment_config_sync_revocation();
CREATE TRIGGER control_environments_delete_operations BEFORE DELETE ON paperboat.control_environments FOR EACH ROW EXECUTE FUNCTION paperboat.delete_machine_environment_operations();
CREATE TRIGGER control_environments_notify_carriers AFTER UPDATE OF desired_state ON paperboat.control_environments FOR EACH ROW WHEN ((old.desired_state IS DISTINCT FROM new.desired_state)) EXECUTE FUNCTION paperboat.notify_environment_carriers();
CREATE TRIGGER environment_peer_network_generation AFTER UPDATE OF desired_state, revoked_at ON paperboat.control_environments FOR EACH ROW EXECUTE FUNCTION paperboat.advance_peer_network_for_environment();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE ON paperboat.control_environments FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.control_environments FOR EACH ROW WHEN (((old.desired_state, old.revoked_at, old.owner_user_id) IS DISTINCT FROM (new.desired_state, new.revoked_at, new.owner_user_id))) EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER control_helper_config_sync_revocation_trigger AFTER UPDATE OF state ON paperboat.control_helpers FOR EACH ROW EXECUTE FUNCTION paperboat.control_helper_config_sync_revocation();
CREATE TRIGGER control_operation_recoveries_operator_actor BEFORE INSERT OR UPDATE OF actor_user_id ON paperboat.control_operation_recoveries FOR EACH ROW EXECUTE FUNCTION paperboat.check_operator_actor();
CREATE TRIGGER control_signing_key_revocations_operator_actor BEFORE INSERT OR UPDATE OF actor_user_id ON paperboat.control_signing_key_revocations FOR EACH ROW EXECUTE FUNCTION paperboat.check_operator_actor();
CREATE TRIGGER machine_control_sessions_notify_identity AFTER DELETE OR UPDATE ON paperboat.machine_control_sessions FOR EACH ROW EXECUTE FUNCTION paperboat.notify_machine_identity();
CREATE TRIGGER machine_gone_tells_edges AFTER UPDATE OF revoked_at, deleted_at ON paperboat.user_machines FOR EACH ROW WHEN (((old.revoked_at IS NULL) AND (old.deleted_at IS NULL) AND ((new.revoked_at IS NOT NULL) OR (new.deleted_at IS NOT NULL)))) EXECUTE FUNCTION paperboat.accessor_machine_gone();
CREATE TRIGGER machine_peer_network_generation AFTER UPDATE OF state, seat_state, revoked_at, deleted_at, installation_generation ON paperboat.user_machines FOR EACH ROW WHEN (((old.state IS DISTINCT FROM new.state) OR (old.seat_state IS DISTINCT FROM new.seat_state) OR (old.revoked_at IS DISTINCT FROM new.revoked_at) OR (old.deleted_at IS DISTINCT FROM new.deleted_at) OR (old.installation_generation IS DISTINCT FROM new.installation_generation))) EXECUTE FUNCTION paperboat.advance_peer_network_for_machine();
CREATE TRIGGER machine_removed_peer_identity AFTER UPDATE OF state, revoked_at, deleted_at ON paperboat.user_machines FOR EACH ROW WHEN (((new.state = ANY (ARRAY['revoked'::text, 'disconnected'::text, 'deleted'::text])) OR (new.revoked_at IS NOT NULL) OR (new.deleted_at IS NOT NULL))) EXECUTE FUNCTION paperboat.revoke_removed_machine_peer_identity();
CREATE TRIGGER machine_revoked_environment AFTER INSERT OR UPDATE OF state ON paperboat.user_machines FOR EACH ROW WHEN ((new.state = 'revoked'::text)) EXECUTE FUNCTION paperboat.revoke_machine_environment();
CREATE TRIGGER machine_revoked_tombstone BEFORE INSERT OR UPDATE OF state ON paperboat.user_machines FOR EACH ROW WHEN ((new.state = 'revoked'::text)) EXECUTE FUNCTION paperboat.tombstone_revoked_machine();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE ON paperboat.user_machines FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_machine();
CREATE TRIGGER peer_policy_machine_service AFTER UPDATE ON paperboat.user_machines FOR EACH ROW WHEN (((old.personal_auto_enabled, old.machine_service_policy_generation) IS DISTINCT FROM (new.personal_auto_enabled, new.machine_service_policy_generation))) EXECUTE FUNCTION paperboat.publish_peer_policy_machine_service();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.user_machines FOR EACH ROW WHEN (((old.state, old.online, old.seat_state, old.revoked_at, old.deleted_at, old.installation_generation, old.environment_id, old.owner_team_id, old.user_id, old.configured_capabilities, old.observed_capabilities) IS DISTINCT FROM (new.state, new.online, new.seat_state, new.revoked_at, new.deleted_at, new.installation_generation, new.environment_id, new.owner_team_id, new.user_id, new.configured_capabilities, new.observed_capabilities))) EXECUTE FUNCTION paperboat.publish_peer_policy_machine();
CREATE TRIGGER removed_machine_ends_recording_shares AFTER UPDATE OF deleted_at, revoked_at ON paperboat.user_machines FOR EACH ROW WHEN (((new.deleted_at IS NOT NULL) OR (new.revoked_at IS NOT NULL))) EXECUTE FUNCTION paperboat.end_removed_machine_recording_shares();
CREATE TRIGGER team_entries_of_ended_machine AFTER UPDATE OF state, revoked_at, deleted_at ON paperboat.user_machines FOR EACH ROW WHEN ((((old.revoked_at IS NULL) AND (new.revoked_at IS NOT NULL)) OR ((old.deleted_at IS NULL) AND (new.deleted_at IS NOT NULL)) OR ((old.state <> ALL (ARRAY['revoked'::text, 'deleted'::text])) AND (new.state = ANY (ARRAY['revoked'::text, 'deleted'::text]))))) EXECUTE FUNCTION paperboat.end_team_entries_of_ended_machine();
CREATE TRIGGER team_machine_access_owner AFTER UPDATE OF owner_team_id, configured_capabilities, state, revoked_at, deleted_at ON paperboat.user_machines FOR EACH ROW WHEN (((old.owner_team_id IS DISTINCT FROM new.owner_team_id) OR (old.configured_capabilities IS DISTINCT FROM new.configured_capabilities) OR (old.state IS DISTINCT FROM new.state) OR (old.revoked_at IS DISTINCT FROM new.revoked_at) OR (old.deleted_at IS DISTINCT FROM new.deleted_at))) EXECUTE FUNCTION paperboat.revoke_invalid_team_machine_access();
CREATE TRIGGER terminal_access_target AFTER UPDATE OF state, online, revoked_at, deleted_at, configured_capabilities, observed_capabilities ON paperboat.user_machines FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_unavailable_shared_terminal_target();
CREATE TRIGGER user_machines_assign_fallback_alias BEFORE INSERT ON paperboat.user_machines FOR EACH ROW EXECUTE FUNCTION paperboat.assign_user_machine_fallback_alias();
CREATE TRIGGER user_machines_delete_favorites BEFORE DELETE ON paperboat.user_machines FOR EACH ROW EXECUTE FUNCTION paperboat.delete_machine_operational_references();
CREATE TRIGGER user_machines_end_browser_ports AFTER UPDATE OF owner_team_id ON paperboat.user_machines FOR EACH ROW WHEN ((old.owner_team_id IS DISTINCT FROM new.owner_team_id)) EXECUTE FUNCTION paperboat.end_browser_ports_of_moved_machine();
CREATE TRIGGER user_machines_end_exit_offers AFTER UPDATE OF owner_team_id, user_id ON paperboat.user_machines FOR EACH ROW WHEN (((old.owner_team_id, old.user_id) IS DISTINCT FROM (new.owner_team_id, new.user_id))) EXECUTE FUNCTION paperboat.end_exit_offers();
CREATE TRIGGER user_machines_keep_held_presence BEFORE UPDATE ON paperboat.user_machines FOR EACH ROW WHEN ((new.presence_server IS NOT NULL)) EXECUTE FUNCTION paperboat.keep_held_presence();
CREATE TRIGGER user_machines_move_service_addresses AFTER UPDATE OF owner_team_id, user_id ON paperboat.user_machines FOR EACH ROW WHEN (((old.owner_team_id IS DISTINCT FROM new.owner_team_id) OR (old.user_id <> new.user_id))) EXECUTE FUNCTION paperboat.move_service_addresses();
CREATE TRIGGER user_machines_notify_carriers AFTER UPDATE OF user_id, environment_id, installation_generation, worker_generation, public_identity_key, seat_state, owner_team_id, revoked_at, deleted_at ON paperboat.user_machines FOR EACH ROW WHEN (((old.user_id, old.environment_id, old.installation_generation, old.worker_generation, old.public_identity_key, old.seat_state, old.owner_team_id, old.revoked_at, old.deleted_at) IS DISTINCT FROM (new.user_id, new.environment_id, new.installation_generation, new.worker_generation, new.public_identity_key, new.seat_state, new.owner_team_id, new.revoked_at, new.deleted_at))) EXECUTE FUNCTION paperboat.notify_machine_carriers();
CREATE TRIGGER user_machines_notify_identity AFTER UPDATE OF user_id, environment_id, installation_generation, public_identity_key, seat_state, revoked_at, deleted_at ON paperboat.user_machines FOR EACH ROW WHEN (((old.user_id, old.environment_id, old.installation_generation, old.public_identity_key, old.seat_state, old.revoked_at, old.deleted_at) IS DISTINCT FROM (new.user_id, new.environment_id, new.installation_generation, new.public_identity_key, new.seat_state, new.revoked_at, new.deleted_at))) EXECUTE FUNCTION paperboat.notify_machine_identity();
CREATE TRIGGER user_machines_notify_identity_delete AFTER DELETE ON paperboat.user_machines FOR EACH ROW EXECUTE FUNCTION paperboat.notify_machine_identity();
CREATE TRIGGER user_machines_notify_presence_lost AFTER UPDATE ON paperboat.user_machines FOR EACH ROW WHEN (((old.presence_server IS NOT NULL) AND (old.presence_server IS DISTINCT FROM new.presence_server))) EXECUTE FUNCTION paperboat.notify_presence_lost();
CREATE TRIGGER user_machines_owner_alias AFTER INSERT OR UPDATE OF alias, owner_team_id, user_id, deleted_at, revoked_at ON paperboat.user_machines FOR EACH ROW EXECUTE FUNCTION paperboat.keep_machine_name();
CREATE TRIGGER user_machines_publish_availability AFTER UPDATE OF availability_mode, availability_desired_version ON paperboat.user_machines FOR EACH ROW WHEN (((old.availability_mode, old.availability_desired_version) IS DISTINCT FROM (new.availability_mode, new.availability_desired_version))) EXECUTE FUNCTION paperboat.publish_machine_availability();
CREATE TRIGGER user_machines_publish_held_files AFTER UPDATE OF online, observed_capabilities ON paperboat.user_machines FOR EACH ROW WHEN ((new.online AND ((NOT old.online) OR (old.observed_capabilities IS DISTINCT FROM new.observed_capabilities)))) EXECUTE FUNCTION paperboat.publish_held_files();
CREATE TRIGGER user_machines_publish_inventory_insert AFTER INSERT ON paperboat.user_machines REFERENCING NEW TABLE AS inserted FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_machine_inventory_inserted();
CREATE TRIGGER user_machines_publish_inventory_update AFTER UPDATE OF alias, state, seat_state, deleted_at, revoked_at, owner_team_id, last_seen_at, observed_capabilities ON paperboat.user_machines FOR EACH ROW WHEN (((old.alias IS DISTINCT FROM new.alias) OR ((old.state IS DISTINCT FROM new.state) AND (NOT ((old.state = ANY (ARRAY['online'::text, 'offline'::text])) AND (new.state = ANY (ARRAY['online'::text, 'offline'::text]))))) OR ((old.last_seen_at IS NULL) AND (new.last_seen_at IS NOT NULL)) OR (old.seat_state IS DISTINCT FROM new.seat_state) OR (old.deleted_at IS DISTINCT FROM new.deleted_at) OR (old.revoked_at IS DISTINCT FROM new.revoked_at) OR (old.owner_team_id IS DISTINCT FROM new.owner_team_id) OR (NOT ((COALESCE(old.observed_capabilities, '{}'::text[]) @> COALESCE(new.observed_capabilities, '{}'::text[])) AND (COALESCE(new.observed_capabilities, '{}'::text[]) @> COALESCE(old.observed_capabilities, '{}'::text[])))))) EXECUTE FUNCTION paperboat.publish_machine_inventory();
CREATE TRIGGER user_machines_publish_mesh_membership AFTER UPDATE OF state, seat_state, deleted_at, revoked_at, owner_team_id ON paperboat.user_machines FOR EACH ROW WHEN ((((old.state = ANY (ARRAY['online'::text, 'offline'::text])) IS DISTINCT FROM (new.state = ANY (ARRAY['online'::text, 'offline'::text]))) OR (old.seat_state IS DISTINCT FROM new.seat_state) OR (old.deleted_at IS DISTINCT FROM new.deleted_at) OR (old.revoked_at IS DISTINCT FROM new.revoked_at) OR (old.owner_team_id IS DISTINCT FROM new.owner_team_id))) EXECUTE FUNCTION paperboat.publish_machine_mesh_membership();
CREATE TRIGGER user_machines_refresh_switches AFTER INSERT OR UPDATE OF user_id, owner_team_id ON paperboat.user_machines FOR EACH ROW EXECUTE FUNCTION paperboat.refresh_machine_switches_row();
CREATE TRIGGER user_machines_revoke_e2ee_keys AFTER UPDATE OF revoked_at, deleted_at ON paperboat.user_machines FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_account_e2ee_keys_for_machine();

-- +goose StatementEnd
