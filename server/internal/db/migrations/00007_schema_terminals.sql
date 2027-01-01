-- Terminals, SSH, recordings and files.

-- +goose Up
-- +goose StatementBegin

SET LOCAL check_function_bodies = false; -- a function may name tables and functions that come later

-- Tables

CREATE TABLE paperboat.app_deliveries (
    id text NOT NULL,
    user_id text NOT NULL,
    app_session_id text NOT NULL,
    source_machine_id text NOT NULL,
    batch_id text NOT NULL,
    file_count integer NOT NULL,
    total_bytes bigint NOT NULL,
    created_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT app_deliveries_batch_id_check CHECK ((octet_length(batch_id) BETWEEN 1 AND 128)),
    CONSTRAINT app_deliveries_file_count_check CHECK ((file_count BETWEEN 1 AND 10000)),
    CONSTRAINT app_deliveries_total_bytes_check CHECK ((total_bytes >= 0)),
    CONSTRAINT app_deliveries_pkey PRIMARY KEY (id),
    CONSTRAINT app_deliveries_app_session_id_source_machine_id_batch_id_key UNIQUE (app_session_id, source_machine_id, batch_id)
);
CREATE INDEX app_deliveries_source_machine ON paperboat.app_deliveries USING btree (source_machine_id);
CREATE INDEX app_deliveries_expiry ON paperboat.app_deliveries USING btree (expires_at);
CREATE INDEX app_deliveries_user ON paperboat.app_deliveries USING btree (user_id);

CREATE TABLE paperboat.browser_machine_credentials (
    credential_id text NOT NULL,
    token_hash bytea NOT NULL,
    account_id text NOT NULL,
    hostname text NOT NULL,
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    route_id text NOT NULL,
    action text NOT NULL,
    resource_generation bigint NOT NULL,
    preview_owner_session_id text,
    owner_account_id text NOT NULL,
    access_mode text NOT NULL,
    team_id text,
    team_generation bigint,
    membership_generation bigint,
    binding_generation bigint,
    grant_generation bigint,
    issued_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    CONSTRAINT browser_machine_credentials_access_mode_check CHECK ((access_mode = ANY (ARRAY['private'::text, 'team'::text]))),
    CONSTRAINT browser_machine_credentials_action_check CHECK ((action = 'use'::text)),
    CONSTRAINT browser_machine_credentials_check CHECK (((expires_at > issued_at) AND (expires_at <= (issued_at + '00:05:00'::interval)))),
    CONSTRAINT browser_machine_credentials_resource_generation_check CHECK ((resource_generation > 0)),
    CONSTRAINT browser_machine_credentials_resource_kind_check CHECK ((resource_kind = ANY (ARRAY['preview'::text, 'tunnel'::text, 'lazy_policy'::text]))),
    CONSTRAINT browser_machine_credentials_team_authority_check CHECK ((((team_id IS NULL) AND (team_generation IS NULL) AND (membership_generation IS NULL) AND (binding_generation IS NULL) AND (grant_generation IS NULL)) OR ((team_id IS NOT NULL) AND (team_generation > 0) AND (membership_generation > 0) AND (binding_generation > 0) AND (grant_generation > 0)))),
    CONSTRAINT browser_machine_credentials_token_hash_check CHECK ((octet_length(token_hash) = 32)),
    CONSTRAINT browser_machine_credentials_pkey PRIMARY KEY (credential_id),
    CONSTRAINT browser_machine_credentials_token_hash_key UNIQUE (token_hash)
);
CREATE INDEX browser_machine_credentials_expiry ON paperboat.browser_machine_credentials USING btree (expires_at, credential_id) WHERE (revoked_at IS NULL);

CREATE TABLE paperboat.browser_terminal_tickets (
    token_hash bytea NOT NULL,
    user_id text,
    browser_session_id text,
    terminal_session_id text,
    origin text NOT NULL,
    role text NOT NULL,
    policy_generation bigint NOT NULL,
    team_generation bigint DEFAULT 0 NOT NULL,
    membership_generation bigint DEFAULT 0 NOT NULL,
    binding_generation bigint DEFAULT 0 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    consumed_at timestamp with time zone,
    browser_public_key_sha256 text NOT NULL,
    guest_session_id text,
    inspector_credential_id text,
    edge_attachment_id text,
    recording_id text,
    machine_id text,
    recording_share_id text,
    cli_client_session_id text,
    CONSTRAINT browser_terminal_ticket_principal CHECK ((((user_id IS NOT NULL) AND (browser_session_id IS NOT NULL) AND (cli_client_session_id IS NULL) AND (guest_session_id IS NULL)) OR ((user_id IS NOT NULL) AND (browser_session_id IS NULL) AND (cli_client_session_id IS NOT NULL) AND (guest_session_id IS NULL) AND (role = ANY (ARRAY['viewer'::text, 'interactive'::text]))) OR ((user_id IS NULL) AND (browser_session_id IS NULL) AND (cli_client_session_id IS NULL) AND (guest_session_id IS NOT NULL) AND (role = ANY (ARRAY['viewer'::text, 'interactive'::text]))) OR ((user_id IS NULL) AND (browser_session_id IS NULL) AND (cli_client_session_id IS NULL) AND (guest_session_id IS NULL) AND (role = 'recording'::text) AND (recording_share_id IS NOT NULL)))),
    CONSTRAINT browser_terminal_ticket_resource CHECK ((((role <> ALL (ARRAY['inspector'::text, 'recording'::text, 'machine'::text])) AND (terminal_session_id IS NOT NULL) AND (inspector_credential_id IS NULL) AND (recording_id IS NULL) AND (recording_share_id IS NULL) AND (machine_id IS NULL)) OR ((role = 'inspector'::text) AND (terminal_session_id IS NULL) AND (inspector_credential_id IS NOT NULL) AND (guest_session_id IS NULL) AND (recording_id IS NULL) AND (recording_share_id IS NULL) AND (machine_id IS NULL)) OR ((role = 'recording'::text) AND (terminal_session_id IS NULL) AND (inspector_credential_id IS NULL) AND (guest_session_id IS NULL) AND (recording_id IS NOT NULL) AND (machine_id IS NULL)) OR ((role = 'machine'::text) AND (terminal_session_id IS NULL) AND (inspector_credential_id IS NULL) AND (guest_session_id IS NULL) AND (recording_id IS NULL) AND (recording_share_id IS NULL) AND (machine_id IS NOT NULL)))),
    CONSTRAINT browser_terminal_tickets_binding_generation_check CHECK ((binding_generation >= 0)),
    CONSTRAINT browser_terminal_tickets_check CHECK ((expires_at > created_at)),
    CONSTRAINT browser_terminal_tickets_key_digest_check CHECK ((length(browser_public_key_sha256) = 43)),
    CONSTRAINT browser_terminal_tickets_membership_generation_check CHECK ((membership_generation >= 0)),
    CONSTRAINT browser_terminal_tickets_policy_generation_check CHECK ((policy_generation > 0)),
    CONSTRAINT browser_terminal_tickets_role_check CHECK ((role = ANY (ARRAY['owner'::text, 'viewer'::text, 'interactive'::text, 'inspector'::text, 'recording'::text, 'machine'::text]))),
    CONSTRAINT browser_terminal_tickets_team_generation_check CHECK ((team_generation >= 0)),
    CONSTRAINT browser_terminal_tickets_token_hash_check CHECK ((octet_length(token_hash) = 32)),
    CONSTRAINT browser_terminal_tickets_pkey PRIMARY KEY (token_hash)
);
CREATE INDEX browser_terminal_tickets_expiry_idx ON paperboat.browser_terminal_tickets USING btree (expires_at);
CREATE INDEX browser_terminal_tickets_guest_idx ON paperboat.browser_terminal_tickets USING btree (guest_session_id) WHERE (guest_session_id IS NOT NULL);

CREATE TABLE paperboat.machine_ssh_host_key_conflicts (
    user_machine_id text NOT NULL,
    other_machine_id text NOT NULL,
    observed_at timestamp with time zone NOT NULL,
    CONSTRAINT machine_ssh_host_key_conflicts_pkey PRIMARY KEY (user_machine_id)
);
CREATE INDEX machine_ssh_host_key_conflicts_other ON paperboat.machine_ssh_host_key_conflicts USING btree (other_machine_id);

CREATE TABLE paperboat.machine_ssh_host_key_owners (
    fingerprint bytea NOT NULL,
    user_machine_id text NOT NULL,
    algorithm text NOT NULL,
    public_key text NOT NULL,
    first_observed_at timestamp with time zone NOT NULL,
    account_id text NOT NULL,
    CONSTRAINT machine_ssh_host_key_owners_algorithm_check CHECK ((algorithm = ANY (ARRAY['ssh-ed25519'::text, 'ecdsa-sha2-nistp256'::text, 'ecdsa-sha2-nistp384'::text, 'ecdsa-sha2-nistp521'::text, 'ssh-rsa'::text]))),
    CONSTRAINT machine_ssh_host_key_owners_fingerprint_check CHECK ((octet_length(fingerprint) = 32)),
    CONSTRAINT machine_ssh_host_key_owners_public_key_check CHECK ((octet_length(public_key) BETWEEN 80 AND 8192)),
    CONSTRAINT machine_ssh_host_key_owners_fingerprint_user_machine_id_key UNIQUE (fingerprint, user_machine_id)
);
CREATE INDEX machine_ssh_host_key_owners_account_fingerprint_lookup ON paperboat.machine_ssh_host_key_owners USING btree (account_id, fingerprint);

CREATE TABLE paperboat.machine_ssh_host_key_sets (
    id text NOT NULL,
    user_machine_id text NOT NULL,
    machine_generation bigint NOT NULL,
    observation_generation bigint NOT NULL,
    set_fingerprint bytea NOT NULL,
    state text NOT NULL,
    reconciliation_version bigint NOT NULL,
    observed_at timestamp with time zone NOT NULL,
    promoted_at timestamp with time zone,
    rejected_at timestamp with time zone,
    rejection_reason text,
    CONSTRAINT machine_ssh_host_key_sets_check CHECK (((state = ANY (ARRAY['active'::text, 'superseded'::text])) = (promoted_at IS NOT NULL))),
    CONSTRAINT machine_ssh_host_key_sets_check1 CHECK (((state = 'rejected'::text) = (rejected_at IS NOT NULL))),
    CONSTRAINT machine_ssh_host_key_sets_check2 CHECK (((rejected_at IS NULL) = (rejection_reason IS NULL))),
    CONSTRAINT machine_ssh_host_key_sets_check3 CHECK (((promoted_at IS NULL) OR (promoted_at >= observed_at))),
    CONSTRAINT machine_ssh_host_key_sets_check4 CHECK (((rejected_at IS NULL) OR (rejected_at >= observed_at))),
    CONSTRAINT machine_ssh_host_key_sets_id_check CHECK ((id ~ '^keyset_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'::text)),
    CONSTRAINT machine_ssh_host_key_sets_machine_generation_check CHECK ((machine_generation > 0)),
    CONSTRAINT machine_ssh_host_key_sets_observation_generation_check CHECK ((observation_generation > 0)),
    CONSTRAINT machine_ssh_host_key_sets_reconciliation_version_check CHECK ((reconciliation_version > 0)),
    CONSTRAINT machine_ssh_host_key_sets_rejection_reason_check CHECK (((rejection_reason IS NULL) OR (rejection_reason = ANY (ARRAY['operator_rejected'::text, 'machine_reenrolled'::text, 'account_revoked'::text, 'key_conflict'::text])))),
    CONSTRAINT machine_ssh_host_key_sets_set_fingerprint_check CHECK ((octet_length(set_fingerprint) = 32)),
    CONSTRAINT machine_ssh_host_key_sets_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'active'::text, 'superseded'::text, 'rejected'::text]))),
    CONSTRAINT machine_ssh_host_key_sets_id_user_machine_id_key UNIQUE (id, user_machine_id)
);
ALTER TABLE paperboat.machine_ssh_host_key_sets
    ADD CONSTRAINT machine_ssh_host_key_sets_pkey PRIMARY KEY (id);
CREATE UNIQUE INDEX machine_ssh_host_key_sets_active_idx ON paperboat.machine_ssh_host_key_sets USING btree (user_machine_id) WHERE (state = 'active'::text);
CREATE UNIQUE INDEX machine_ssh_host_key_sets_live_fingerprint_idx ON paperboat.machine_ssh_host_key_sets USING btree (user_machine_id, machine_generation, set_fingerprint) WHERE (state = ANY (ARRAY['active'::text, 'pending'::text]));
CREATE UNIQUE INDEX machine_ssh_host_key_sets_live_observation_idx ON paperboat.machine_ssh_host_key_sets USING btree (user_machine_id, machine_generation, observation_generation) WHERE (state = ANY (ARRAY['active'::text, 'pending'::text]));
CREATE UNIQUE INDEX machine_ssh_host_key_sets_pending_idx ON paperboat.machine_ssh_host_key_sets USING btree (user_machine_id) WHERE (state = 'pending'::text);

CREATE TABLE paperboat.machine_ssh_host_keys (
    set_id text NOT NULL,
    user_machine_id text NOT NULL,
    fingerprint bytea NOT NULL,
    ordinal smallint NOT NULL,
    CONSTRAINT machine_ssh_host_keys_ordinal_check CHECK (((ordinal >= 0) AND (ordinal < 16))),
    CONSTRAINT machine_ssh_host_keys_pkey PRIMARY KEY (set_id, fingerprint),
    CONSTRAINT machine_ssh_host_keys_set_id_ordinal_key UNIQUE (set_id, ordinal)
);

CREATE TABLE paperboat.machine_ssh_targets (
    user_machine_id text NOT NULL,
    machine_generation bigint NOT NULL,
    os_user text NOT NULL,
    target_port integer DEFAULT 22 NOT NULL,
    reconciliation_version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone NOT NULL,
    CONSTRAINT machine_ssh_targets_check CHECK ((updated_at >= created_at)),
    CONSTRAINT machine_ssh_targets_machine_generation_check CHECK ((machine_generation > 0)),
    CONSTRAINT machine_ssh_targets_os_user_check CHECK (((octet_length(os_user) BETWEEN 1 AND 255) AND (os_user = btrim(os_user)) AND (os_user !~ '[[:cntrl:]@]'::text) AND ("left"(os_user, 1) <> '-'::text))),
    CONSTRAINT machine_ssh_targets_reconciliation_version_check CHECK ((reconciliation_version > 0)),
    CONSTRAINT machine_ssh_targets_target_port_check CHECK ((target_port BETWEEN 1 AND 65535)),
    CONSTRAINT machine_ssh_targets_pkey PRIMARY KEY (user_machine_id)
);

CREATE TABLE paperboat.managed_ssh_ca_fetches (
    machine_id text NOT NULL,
    fetched_at timestamp with time zone NOT NULL,
    set_version bigint DEFAULT 0 NOT NULL,
    set_digest bytea,
    CONSTRAINT managed_ssh_ca_fetches_pkey PRIMARY KEY (machine_id)
);

CREATE TABLE paperboat.managed_ssh_certificate_holders (
    machine_id text NOT NULL,
    cli_client_session_id text NOT NULL,
    user_id text NOT NULL,
    valid_before timestamp with time zone NOT NULL,
    CONSTRAINT managed_ssh_certificate_holders_pkey PRIMARY KEY (machine_id, cli_client_session_id)
);
CREATE INDEX managed_ssh_certificate_holders_session ON paperboat.managed_ssh_certificate_holders USING btree (cli_client_session_id);
CREATE INDEX managed_ssh_certificate_holders_valid_before ON paperboat.managed_ssh_certificate_holders USING btree (valid_before);
CREATE INDEX managed_ssh_certificate_holders_user ON paperboat.managed_ssh_certificate_holders USING btree (user_id);

CREATE TABLE paperboat.managed_ssh_client_keys (
    fingerprint bytea NOT NULL,
    user_id text NOT NULL,
    cli_client_session_id text NOT NULL,
    algorithm text NOT NULL,
    public_key text NOT NULL,
    state text DEFAULT 'active'::text NOT NULL,
    reconciliation_version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone,
    revocation_reason text,
    CONSTRAINT managed_ssh_client_keys_algorithm_check CHECK ((algorithm = 'ssh-ed25519'::text)),
    CONSTRAINT managed_ssh_client_keys_check CHECK (((state = 'active'::text) = (revoked_at IS NULL))),
    CONSTRAINT managed_ssh_client_keys_check1 CHECK (((revoked_at IS NULL) = (revocation_reason IS NULL))),
    CONSTRAINT managed_ssh_client_keys_check2 CHECK (((revoked_at IS NULL) OR (revoked_at >= created_at))),
    CONSTRAINT managed_ssh_client_keys_fingerprint_check CHECK ((octet_length(fingerprint) = 32)),
    CONSTRAINT managed_ssh_client_keys_public_key_check CHECK ((octet_length(public_key) BETWEEN 80 AND 256)),
    CONSTRAINT managed_ssh_client_keys_reconciliation_version_check CHECK ((reconciliation_version > 0)),
    CONSTRAINT managed_ssh_client_keys_revocation_reason_check CHECK (((revocation_reason IS NULL) OR (revocation_reason = ANY (ARRAY['client_revoked'::text, 'client_logout'::text, 'account_revoked'::text, 'key_rotated'::text, 'key_compromise'::text])))),
    CONSTRAINT managed_ssh_client_keys_state_check CHECK ((state = ANY (ARRAY['active'::text, 'revoked'::text]))),
    CONSTRAINT managed_ssh_client_keys_pkey PRIMARY KEY (fingerprint),
    CONSTRAINT managed_ssh_client_keys_public_key_key UNIQUE (public_key)
);
CREATE UNIQUE INDEX managed_ssh_client_keys_active_session_idx ON paperboat.managed_ssh_client_keys USING btree (cli_client_session_id) WHERE (state = 'active'::text);
CREATE INDEX managed_ssh_client_keys_active_user_idx ON paperboat.managed_ssh_client_keys USING btree (user_id, reconciliation_version) WHERE (state = 'active'::text);
CREATE INDEX managed_ssh_client_keys_revoked ON paperboat.managed_ssh_client_keys USING btree (revoked_at) WHERE (state = 'revoked'::text);

CREATE TABLE paperboat.managed_ssh_operations (
    operation_id text NOT NULL,
    user_id text NOT NULL,
    operation_kind text NOT NULL,
    request_hash bytea NOT NULL,
    resource_id text NOT NULL,
    result_revision bigint NOT NULL,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT managed_ssh_operations_operation_id_check CHECK ((operation_id ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{15,255}$'::text)),
    CONSTRAINT managed_ssh_operations_operation_kind_check CHECK ((operation_kind = ANY (ARRAY['client_key_register'::text, 'client_key_revoke'::text, 'target_register'::text, 'target_update'::text, 'host_keys_observe'::text, 'host_keys_promote'::text]))),
    CONSTRAINT managed_ssh_operations_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT managed_ssh_operations_resource_id_check CHECK ((octet_length(resource_id) BETWEEN 1 AND 256)),
    CONSTRAINT managed_ssh_operations_result_revision_check CHECK ((result_revision > 0)),
    CONSTRAINT managed_ssh_operations_pkey PRIMARY KEY (operation_id)
);
CREATE INDEX managed_ssh_operations_created ON paperboat.managed_ssh_operations USING btree (created_at);

CREATE TABLE paperboat.managed_ssh_user_cas (
    id text NOT NULL,
    account_id text NOT NULL,
    state text NOT NULL,
    public_key text NOT NULL,
    private_key_ciphertext bytea NOT NULL,
    created_at timestamp with time zone NOT NULL,
    state_changed_at timestamp with time zone NOT NULL,
    CONSTRAINT managed_ssh_user_cas_private_key_ciphertext_check CHECK ((length(private_key_ciphertext) <= 1024)),
    CONSTRAINT managed_ssh_user_cas_public_key_check CHECK (((public_key ~~ 'ssh-ed25519 %'::text) AND (length(public_key) <= 256))),
    CONSTRAINT managed_ssh_user_cas_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'active'::text, 'retiring'::text]))),
    CONSTRAINT managed_ssh_user_cas_pkey PRIMARY KEY (id)
);
CREATE UNIQUE INDEX managed_ssh_user_cas_one_per_state ON paperboat.managed_ssh_user_cas USING btree (account_id, state);

CREATE TABLE paperboat.personal_buckets (
    account_id text NOT NULL,
    endpoint text NOT NULL,
    region text NOT NULL,
    bucket text NOT NULL,
    prefix text DEFAULT ''::text NOT NULL,
    path_style boolean DEFAULT false NOT NULL,
    access_key_id text NOT NULL,
    secret bytea NOT NULL,
    checked_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT personal_buckets_access_key_id_check CHECK ((char_length(access_key_id) BETWEEN 1 AND 128)),
    CONSTRAINT personal_buckets_bucket_check CHECK ((char_length(bucket) BETWEEN 3 AND 63)),
    CONSTRAINT personal_buckets_endpoint_check CHECK ((char_length(endpoint) BETWEEN 8 AND 512)),
    CONSTRAINT personal_buckets_prefix_check CHECK ((char_length(prefix) <= 128)),
    CONSTRAINT personal_buckets_region_check CHECK ((char_length(region) BETWEEN 1 AND 32)),
    CONSTRAINT personal_buckets_pkey PRIMARY KEY (account_id)
);

CREATE TABLE paperboat.phone_deliveries (
    id text NOT NULL,
    user_id text NOT NULL,
    phone_id text NOT NULL,
    source_machine_id text NOT NULL,
    batch_id text NOT NULL,
    file_count integer NOT NULL,
    total_bytes bigint NOT NULL,
    created_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    kept_at timestamp with time zone,
    collected_at timestamp with time zone,
    CONSTRAINT phone_deliveries_batch_id_check CHECK ((octet_length(batch_id) BETWEEN 1 AND 128)),
    CONSTRAINT phone_deliveries_file_count_check CHECK ((file_count BETWEEN 1 AND 10000)),
    CONSTRAINT phone_deliveries_total_bytes_check CHECK ((total_bytes >= 0)),
    CONSTRAINT phone_deliveries_pkey PRIMARY KEY (id),
    CONSTRAINT phone_deliveries_phone_id_source_machine_id_batch_id_key UNIQUE (phone_id, source_machine_id, batch_id)
);
CREATE INDEX phone_deliveries_source_machine ON paperboat.phone_deliveries USING btree (source_machine_id);
CREATE INDEX phone_deliveries_expiry ON paperboat.phone_deliveries USING btree (expires_at);
CREATE INDEX phone_deliveries_user ON paperboat.phone_deliveries USING btree (user_id);

CREATE TABLE paperboat.recording_key_grants (
    team_id text NOT NULL,
    account_id text NOT NULL,
    generation bigint NOT NULL,
    recipient_sharing_public bytea NOT NULL,
    sealed bytea NOT NULL,
    granted_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT recording_key_grants_recipient_sharing_public_check CHECK ((octet_length(recipient_sharing_public) = 1216)),
    CONSTRAINT recording_key_grants_sealed_check CHECK ((octet_length(sealed) BETWEEN 1 AND 4096)),
    CONSTRAINT recording_key_grants_pkey PRIMARY KEY (team_id, account_id)
);

CREATE TABLE paperboat.recording_keys (
    team_id text NOT NULL,
    generation bigint NOT NULL,
    public_key bytea NOT NULL,
    signing_public_key bytea NOT NULL,
    rotation_signature bytea,
    sealed_previous bytea,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    reset_public_key bytea,
    reset_signature bytea,
    CONSTRAINT recording_keys_chain CHECK ((((generation = 1) AND (rotation_signature IS NULL) AND (reset_signature IS NULL) AND (sealed_previous IS NULL)) OR ((generation > 1) AND (rotation_signature IS NOT NULL) AND (reset_signature IS NULL) AND (sealed_previous IS NOT NULL)) OR ((generation > 1) AND (rotation_signature IS NULL) AND (reset_signature IS NOT NULL) AND (sealed_previous IS NULL)))),
    CONSTRAINT recording_keys_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT recording_keys_public_key_check CHECK ((octet_length(public_key) = 1216)),
    CONSTRAINT recording_keys_reset_public_key_check CHECK ((octet_length(reset_public_key) = 32)),
    CONSTRAINT recording_keys_reset_signature_check CHECK ((octet_length(reset_signature) = 64)),
    CONSTRAINT recording_keys_rotation_signature_check CHECK ((octet_length(rotation_signature) = 64)),
    CONSTRAINT recording_keys_sealed_previous_check CHECK ((octet_length(sealed_previous) BETWEEN 1 AND 4096)),
    CONSTRAINT recording_keys_signing_public_key_check CHECK ((octet_length(signing_public_key) = 32)),
    CONSTRAINT recording_keys_pkey PRIMARY KEY (team_id, generation)
);

CREATE TABLE paperboat.recording_native_admissions (
    id text NOT NULL,
    recording_id text NOT NULL,
    account_id text NOT NULL,
    native_cli_session_id text NOT NULL,
    machine_id text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT recording_native_admissions_id_check CHECK ((length(id) BETWEEN 1 AND 128)),
    CONSTRAINT recording_native_admissions_recording_id_check CHECK ((length(recording_id) BETWEEN 1 AND 128)),
    CONSTRAINT recording_native_admissions_pkey PRIMARY KEY (id)
);
CREATE INDEX recording_native_admissions_cli ON paperboat.recording_native_admissions USING btree (native_cli_session_id, account_id);
CREATE INDEX recording_native_admissions_machine ON paperboat.recording_native_admissions USING btree (machine_id);
CREATE INDEX recording_native_admissions_expiry ON paperboat.recording_native_admissions USING btree (expires_at);

CREATE TABLE paperboat.recording_shares (
    id text NOT NULL,
    recording_id text NOT NULL,
    machine_id text NOT NULL,
    created_by text NOT NULL,
    audience text NOT NULL,
    allowed_emails text[] DEFAULT '{}'::text[] NOT NULL,
    expires_at timestamp with time zone,
    secret_sealed bytea NOT NULL,
    key_sealed bytea NOT NULL,
    name_sealed bytea,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT recording_shares_allowed_emails_check CHECK (((cardinality(allowed_emails) <= 100) AND (array_position(allowed_emails, NULL::text) IS NULL))),
    CONSTRAINT recording_shares_audience_check CHECK ((audience = ANY (ARRAY['public'::text, 'specific_emails'::text, 'team'::text]))),
    CONSTRAINT recording_shares_check CHECK (((audience = 'specific_emails'::text) = (cardinality(allowed_emails) > 0))),
    CONSTRAINT recording_shares_id_check CHECK ((id ~ '^rsh_[A-Za-z0-9_-]{22}$'::text)),
    CONSTRAINT recording_shares_key_sealed_check CHECK ((octet_length(key_sealed) = 60)),
    CONSTRAINT recording_shares_name_sealed_check CHECK ((octet_length(name_sealed) BETWEEN 1 AND 1392)),
    CONSTRAINT recording_shares_secret_sealed_check CHECK ((octet_length(secret_sealed) = 1168)),
    CONSTRAINT recording_shares_pkey PRIMARY KEY (id),
    CONSTRAINT recording_shares_recording_id_key UNIQUE (recording_id)
);
CREATE INDEX recording_shares_machine ON paperboat.recording_shares USING btree (machine_id);
CREATE INDEX recording_shares_created_by ON paperboat.recording_shares USING btree (created_by);

CREATE TABLE paperboat.session_recordings (
    id text NOT NULL,
    team_id text NOT NULL,
    machine_id text NOT NULL,
    machine_name text NOT NULL,
    session_id text NOT NULL,
    trigger text NOT NULL,
    started_by text,
    key_generation bigint NOT NULL,
    accounts text[] DEFAULT '{}'::text[] NOT NULL,
    started_at timestamp with time zone NOT NULL,
    ended_at timestamp with time zone,
    end_reason text,
    bytes bigint DEFAULT 0 NOT NULL,
    segments bigint DEFAULT 0 NOT NULL,
    state text DEFAULT 'recording'::text NOT NULL,
    deleted_at timestamp with time zone,
    archived_segments bigint DEFAULT 0 NOT NULL,
    kind text DEFAULT 'terminal'::text NOT NULL,
    command_sealed bytea,
    run_as text,
    exit_code integer,
    name_sealed bytea,
    key_sealed bytea,
    archive_on_server boolean DEFAULT false NOT NULL,
    archive_restart boolean DEFAULT false NOT NULL,
    CONSTRAINT session_recordings_accounts_check CHECK ((cardinality(accounts) <= 64)),
    CONSTRAINT session_recordings_bytes_check CHECK ((bytes >= 0)),
    CONSTRAINT session_recordings_check CHECK (((trigger = 'manual'::text) = (started_by IS NOT NULL))),
    CONSTRAINT session_recordings_check1 CHECK (((state = 'deleted'::text) = (deleted_at IS NOT NULL))),
    CONSTRAINT session_recordings_check2 CHECK (((state <> 'ended'::text) OR (ended_at IS NOT NULL))),
    CONSTRAINT session_recordings_command_sealed_check CHECK ((octet_length(command_sealed) BETWEEN 1 AND 2160)),
    CONSTRAINT session_recordings_end_reason_check CHECK ((end_reason = ANY (ARRAY['stopped'::text, 'session_ended'::text, 'quota'::text, 'policy'::text, 'error'::text]))),
    CONSTRAINT session_recordings_exec_fields_check CHECK (((kind = 'exec'::text) OR ((run_as IS NULL) AND (exit_code IS NULL)))),
    CONSTRAINT session_recordings_id_check CHECK ((id ~ '^rec_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text)),
    CONSTRAINT session_recordings_key_generation_check CHECK ((key_generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT session_recordings_key_sealed_check CHECK ((octet_length(key_sealed) = 1168)),
    CONSTRAINT session_recordings_kind_check CHECK ((kind = ANY (ARRAY['terminal'::text, 'exec'::text]))),
    CONSTRAINT session_recordings_machine_id_check CHECK ((length(machine_id) BETWEEN 1 AND 128)),
    CONSTRAINT session_recordings_machine_name_check CHECK ((length(machine_name) <= 256)),
    CONSTRAINT session_recordings_name_sealed_check CHECK ((octet_length(name_sealed) BETWEEN 1 AND 1392)),
    CONSTRAINT session_recordings_run_as_check CHECK ((octet_length(run_as) <= 128)),
    CONSTRAINT session_recordings_segments_check CHECK ((segments >= 0)),
    CONSTRAINT session_recordings_session_id_check CHECK ((length(session_id) BETWEEN 1 AND 128)),
    CONSTRAINT session_recordings_started_by_check CHECK ((length(started_by) BETWEEN 1 AND 128)),
    CONSTRAINT session_recordings_state_check CHECK ((state = ANY (ARRAY['recording'::text, 'ended'::text, 'deleted'::text]))),
    CONSTRAINT session_recordings_trigger_check CHECK ((trigger = ANY (ARRAY['rule'::text, 'manual'::text]))),
    CONSTRAINT session_recordings_pkey PRIMARY KEY (id)
);
CREATE INDEX session_recordings_team ON paperboat.session_recordings USING btree (team_id, started_at DESC, id);
CREATE INDEX session_recordings_machine ON paperboat.session_recordings USING btree (team_id, machine_id, started_at DESC, id);
CREATE INDEX session_recordings_started ON paperboat.session_recordings USING btree (started_at);

CREATE TABLE paperboat.storage_cleanup (
    prefix text NOT NULL,
    queued_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT storage_cleanup_prefix_check CHECK ((prefix ~ '^workspaces/[0-9a-f]{64}/(v1/(recordings|files)/[^/]+/)?$'::text)),
    CONSTRAINT storage_cleanup_pkey PRIMARY KEY (prefix)
);

CREATE TABLE paperboat.team_buckets (
    team_id text NOT NULL,
    endpoint text NOT NULL,
    region text NOT NULL,
    bucket text NOT NULL,
    prefix text DEFAULT ''::text NOT NULL,
    path_style boolean DEFAULT false NOT NULL,
    access_key_id text NOT NULL,
    secret bytea NOT NULL,
    checked_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT team_buckets_access_key_id_check CHECK ((char_length(access_key_id) BETWEEN 1 AND 128)),
    CONSTRAINT team_buckets_bucket_check CHECK ((char_length(bucket) BETWEEN 3 AND 63)),
    CONSTRAINT team_buckets_endpoint_check CHECK ((char_length(endpoint) BETWEEN 8 AND 512)),
    CONSTRAINT team_buckets_prefix_check CHECK ((char_length(prefix) <= 128)),
    CONSTRAINT team_buckets_region_check CHECK ((char_length(region) BETWEEN 1 AND 32)),
    CONSTRAINT team_buckets_pkey PRIMARY KEY (team_id)
);

CREATE TABLE paperboat.team_inbox_manifest_grants (
    request_id text NOT NULL,
    account_id text NOT NULL,
    sharing_public bytea NOT NULL,
    sealed bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT team_inbox_manifest_grants_sealed_check CHECK ((length(sealed) BETWEEN 1 AND 3024)),
    CONSTRAINT team_inbox_manifest_grants_sharing_public_check CHECK ((length(sharing_public) = 1216)),
    CONSTRAINT team_inbox_manifest_grants_pkey PRIMARY KEY (request_id, account_id)
);

CREATE TABLE paperboat.team_inbox_policies (
    account_id text NOT NULL,
    acceptance text DEFAULT 'manual'::text NOT NULL,
    receipt_email boolean DEFAULT false NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT team_inbox_policies_acceptance_check CHECK ((acceptance = ANY (ARRAY['manual'::text, 'automatic'::text]))),
    CONSTRAINT team_inbox_policies_generation_check CHECK ((generation > 0)),
    CONSTRAINT team_inbox_policies_pkey PRIMARY KEY (account_id)
);

CREATE TABLE paperboat.team_inbox_receipt_outbox (
    request_id text NOT NULL,
    recipient_account text NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    next_attempt_at timestamp with time zone DEFAULT now() NOT NULL,
    provider_message_id text,
    last_error_code text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT team_inbox_receipt_outbox_attempts_check CHECK ((attempts BETWEEN 0 AND 5)),
    CONSTRAINT team_inbox_receipt_outbox_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'delivering'::text, 'delivered'::text, 'failed'::text]))),
    CONSTRAINT team_inbox_receipt_outbox_pkey PRIMARY KEY (request_id)
);
CREATE INDEX team_inbox_receipt_outbox_pending ON paperboat.team_inbox_receipt_outbox USING btree (next_attempt_at, request_id) WHERE (status = ANY (ARRAY['pending'::text, 'failed'::text]));

CREATE TABLE paperboat.team_inbox_requests (
    request_id text NOT NULL,
    operation_id text NOT NULL,
    team_id text NOT NULL,
    sender_account text NOT NULL,
    recipient_account text NOT NULL,
    source_machine_id text NOT NULL,
    destination_machine_id text NOT NULL,
    batch_id text NOT NULL,
    manifest_digest text NOT NULL,
    status text NOT NULL,
    decision_kind text NOT NULL,
    policy_generation bigint NOT NULL,
    decision_generation bigint DEFAULT 1 NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    decided_at timestamp with time zone,
    consumed_at timestamp with time zone,
    completed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    transfer_mode text,
    transfer_state text,
    pause_reason text,
    committed_bytes bigint DEFAULT 0 NOT NULL,
    progress_at timestamp with time zone,
    source_machine_name text DEFAULT ''::text NOT NULL,
    destination_machine_name text DEFAULT ''::text NOT NULL,
    stored_metadata jsonb,
    stored_prefix text,
    stored_uploaded boolean DEFAULT false NOT NULL,
    stored_machine_id text,
    stored_deleted_at timestamp with time zone,
    stored_upload_until timestamp with time zone,
    sealed_manifest bytea,
    file_count integer,
    total_bytes bigint,
    sealed_keys jsonb,
    writer_public bytea,
    held_machine_id text,
    stored_restart boolean DEFAULT false NOT NULL,
    CONSTRAINT team_inbox_requests_check1 CHECK ((source_machine_id <> destination_machine_id)),
    CONSTRAINT team_inbox_requests_committed_bytes_check CHECK ((committed_bytes >= 0)),
    CONSTRAINT team_inbox_requests_decision_generation_check CHECK ((decision_generation > 0)),
    CONSTRAINT team_inbox_requests_decision_kind_check CHECK ((decision_kind = ANY (ARRAY['manual'::text, 'automatic'::text]))),
    CONSTRAINT team_inbox_requests_manifest_digest_check CHECK ((manifest_digest ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT team_inbox_requests_pause_reason_check CHECK ((pause_reason = ANY (ARRAY['no_eligible_path'::text, 'destination_offline'::text, 'relay_quota_exhausted'::text]))),
    CONSTRAINT team_inbox_requests_pause_reason_state CHECK (((transfer_state = 'paused'::text) = (pause_reason IS NOT NULL))),
    CONSTRAINT team_inbox_requests_policy_generation_check CHECK ((policy_generation > 0)),
    CONSTRAINT team_inbox_requests_sealed_keys_check CHECK ((((sealed_keys IS NULL) = (writer_public IS NULL)) AND (octet_length(writer_public) = 32) AND (octet_length((sealed_keys)::text) <= 8704))),
    CONSTRAINT team_inbox_requests_sealed_manifest_check CHECK ((((sealed_manifest IS NULL) AND (file_count IS NULL) AND (total_bytes IS NULL)) OR ((octet_length(sealed_manifest) BETWEEN 61 AND 16444) AND (file_count BETWEEN 1 AND 10) AND (total_bytes >= 0)))),
    CONSTRAINT team_inbox_requests_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'approved'::text, 'declined'::text, 'expired'::text, 'revoked'::text, 'consumed'::text, 'completed'::text]))),
    CONSTRAINT team_inbox_requests_transfer_mode_check CHECK ((transfer_mode = ANY (ARRAY['automatic'::text, 'unlimited'::text]))),
    CONSTRAINT team_inbox_requests_transfer_state_check CHECK ((transfer_state = ANY (ARRAY['sending'::text, 'paused'::text, 'done'::text, 'failed'::text]))),
    CONSTRAINT team_inbox_stored_metadata_bound CHECK (((stored_metadata IS NULL) OR ((jsonb_typeof(stored_metadata) = 'object'::text) AND (octet_length((stored_metadata)::text) <= 16777216)))),
    CONSTRAINT team_inbox_requests_pkey PRIMARY KEY (request_id),
    CONSTRAINT team_inbox_requests_sender_account_batch_id_key UNIQUE (sender_account, batch_id),
    CONSTRAINT team_inbox_requests_sender_account_operation_id_key UNIQUE (sender_account, operation_id)
);
CREATE INDEX team_inbox_requests_recipient_pending ON paperboat.team_inbox_requests USING btree (recipient_account, created_at, request_id) WHERE (status = 'pending'::text);
CREATE INDEX team_inbox_requests_held ON paperboat.team_inbox_requests USING btree (stored_machine_id) WHERE ((held_machine_id IS NOT NULL) AND (status = ANY (ARRAY['approved'::text, 'consumed'::text])));

CREATE TABLE paperboat.team_inbox_sender_policies (
    recipient_account text NOT NULL,
    sender_account text NOT NULL,
    acceptance text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT team_inbox_sender_policies_acceptance_check CHECK ((acceptance = ANY (ARRAY['manual'::text, 'automatic'::text]))),
    CONSTRAINT team_inbox_sender_policies_check CHECK ((recipient_account <> sender_account)),
    CONSTRAINT team_inbox_sender_policies_generation_check CHECK ((generation > 0)),
    CONSTRAINT team_inbox_sender_policies_pkey PRIMARY KEY (recipient_account, sender_account)
);

CREATE TABLE paperboat.team_receipt_smtp (
    team_id text NOT NULL,
    host text NOT NULL,
    port integer NOT NULL,
    username text NOT NULL,
    password_ciphertext bytea NOT NULL,
    from_address text NOT NULL,
    tls_mode text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT team_receipt_smtp_generation_check CHECK ((generation > 0)),
    CONSTRAINT team_receipt_smtp_port_check CHECK ((port = ANY (ARRAY[465, 587]))),
    CONSTRAINT team_receipt_smtp_tls_mode_check CHECK ((tls_mode = ANY (ARRAY['implicit'::text, 'starttls'::text]))),
    CONSTRAINT team_receipt_smtp_pkey PRIMARY KEY (team_id)
);

CREATE TABLE paperboat.team_terminal_session_grants (
    team_id text NOT NULL,
    resource_kind text DEFAULT 'terminal_session'::text NOT NULL,
    terminal_session_id text NOT NULL,
    audience text NOT NULL,
    account_id text,
    role text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    active boolean DEFAULT true NOT NULL,
    CONSTRAINT team_terminal_session_grants_audience_check CHECK ((audience = ANY (ARRAY['all_members'::text, 'selected_member'::text]))),
    CONSTRAINT team_terminal_session_grants_check CHECK ((((audience = 'all_members'::text) AND (account_id IS NULL)) OR ((audience = 'selected_member'::text) AND (account_id IS NOT NULL)))),
    CONSTRAINT team_terminal_session_grants_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT team_terminal_session_grants_resource_kind_check CHECK ((resource_kind = 'terminal_session'::text)),
    CONSTRAINT team_terminal_session_grants_role_check CHECK ((role = ANY (ARRAY['viewer'::text, 'interactive'::text])))
);
CREATE UNIQUE INDEX team_terminal_session_grants_all ON paperboat.team_terminal_session_grants USING btree (team_id, terminal_session_id) WHERE (audience = 'all_members'::text);
CREATE UNIQUE INDEX team_terminal_session_grants_selected ON paperboat.team_terminal_session_grants USING btree (team_id, terminal_session_id, account_id) WHERE (audience = 'selected_member'::text);

CREATE TABLE paperboat.terminal_browser_access_policies (
    terminal_session_id text NOT NULL,
    audience text DEFAULT 'owner'::text NOT NULL,
    team_id text,
    allowed_emails text[] DEFAULT ARRAY[]::text[] NOT NULL,
    interactive_emails text[] DEFAULT ARRAY[]::text[] NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT terminal_browser_access_policies_audience_check CHECK ((audience = ANY (ARRAY['owner'::text, 'team'::text, 'specific_emails'::text]))),
    CONSTRAINT terminal_browser_access_policies_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT terminal_browser_access_policy_shape CHECK (((cardinality(allowed_emails) <= 100) AND (cardinality(interactive_emails) <= 100) AND (array_position(allowed_emails, NULL::text) IS NULL) AND (array_position(interactive_emails, NULL::text) IS NULL) AND (((audience = 'owner'::text) AND (team_id IS NULL) AND (cardinality(allowed_emails) = 0) AND (cardinality(interactive_emails) = 0)) OR ((audience = 'team'::text) AND (team_id IS NOT NULL) AND (cardinality(allowed_emails) = 0)) OR ((audience = 'specific_emails'::text) AND (team_id IS NULL) AND (cardinality(allowed_emails) BETWEEN 1 AND 100))))),
    CONSTRAINT terminal_browser_access_policies_pkey PRIMARY KEY (terminal_session_id)
);
CREATE INDEX terminal_browser_access_policies_emails ON paperboat.terminal_browser_access_policies USING gin (allowed_emails) WHERE (audience = 'specific_emails'::text);
CREATE INDEX terminal_browser_access_policies_team ON paperboat.terminal_browser_access_policies USING btree (team_id) WHERE (audience = 'team'::text);

CREATE TABLE paperboat.terminal_code_access (
    terminal_session_id text NOT NULL,
    generation bigint NOT NULL,
    enabled boolean DEFAULT false NOT NULL,
    code_hash bytea,
    role text DEFAULT 'viewer'::text NOT NULL,
    expires_at timestamp with time zone,
    attempts_window timestamp with time zone DEFAULT now() NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    CONSTRAINT terminal_code_access_attempts_check CHECK ((attempts BETWEEN 0 AND 120)),
    CONSTRAINT terminal_code_access_check CHECK (((enabled AND (code_hash IS NOT NULL) AND (octet_length(code_hash) = 32) AND (expires_at IS NOT NULL)) OR ((NOT enabled) AND (code_hash IS NULL) AND (expires_at IS NULL)))),
    CONSTRAINT terminal_code_access_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT terminal_code_access_role_check CHECK ((role = ANY (ARRAY['viewer'::text, 'interactive'::text]))),
    CONSTRAINT terminal_code_access_pkey PRIMARY KEY (terminal_session_id)
);

CREATE TABLE paperboat.terminal_guest_sessions (
    id text NOT NULL,
    token_hash bytea NOT NULL,
    terminal_session_id text NOT NULL,
    code_generation bigint NOT NULL,
    display_name text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    role text,
    signed_in boolean DEFAULT false NOT NULL,
    CONSTRAINT terminal_guest_sessions_check CHECK ((expires_at > created_at)),
    CONSTRAINT terminal_guest_sessions_code_generation_check CHECK ((code_generation > 0)),
    CONSTRAINT terminal_guest_sessions_display_name_check CHECK ((length(display_name) BETWEEN 1 AND 64)),
    CONSTRAINT terminal_guest_sessions_role_check CHECK ((role = ANY (ARRAY['viewer'::text, 'interactive'::text]))),
    CONSTRAINT terminal_guest_sessions_token_hash_check CHECK ((octet_length(token_hash) = 32)),
    CONSTRAINT terminal_guest_sessions_pkey PRIMARY KEY (id),
    CONSTRAINT terminal_guest_sessions_token_hash_key UNIQUE (token_hash)
);
CREATE INDEX terminal_guest_sessions_terminal_idx ON paperboat.terminal_guest_sessions USING btree (terminal_session_id);
CREATE INDEX terminal_guest_sessions_expiry_idx ON paperboat.terminal_guest_sessions USING btree (expires_at);

CREATE TABLE paperboat.user_machine_access_sessions (
    id text NOT NULL,
    user_machine_id text NOT NULL,
    user_id text NOT NULL,
    environment_id text NOT NULL,
    cli_client_session_id text NOT NULL,
    http_base_url text NOT NULL,
    helper_terminal_session_id text,
    helper_file_session_id text,
    state text DEFAULT 'active'::text NOT NULL,
    revocation_reason text,
    revoked_at timestamp with time zone,
    helper_revoked_at timestamp with time zone,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    team_id text,
    capabilities text[] DEFAULT '{}'::text[] NOT NULL,
    operation_id text DEFAULT ''::text NOT NULL,
    terminal_session_id text,
    terminal_role text,
    terminal_grant_generation bigint,
    terminal_binding_generation bigint,
    terminal_membership_generation bigint,
    terminal_team_generation bigint,
    machine_service_port integer,
    machine_service_source_kind text,
    machine_service_source_id text,
    machine_service_source_generation bigint,
    machine_service_team_fence text,
    credential_kind text NOT NULL,
    admitted_seen_at timestamp with time zone,
    operation_key text,
    CONSTRAINT machine_access_capabilities_valid CHECK (((cardinality(capabilities) <= 7) AND (capabilities <@ ARRAY['terminal'::text, 'exec'::text, 'managed_ssh'::text, 'files'::text, 'preview_manage'::text, 'tunnel_manage'::text, 'private_access'::text]))),
    CONSTRAINT machine_access_session_purpose CHECK (((helper_terminal_session_id IS NOT NULL) OR (helper_file_session_id IS NOT NULL) OR ((capabilities = ARRAY['private_access'::text]) AND (machine_service_source_id IS NOT NULL) AND (machine_service_source_generation > 0) AND (((machine_service_source_kind = 'exit'::text) AND (machine_service_port IS NULL)) OR ((machine_service_source_kind = ANY (ARRAY['automatic'::text, 'lazy_policy'::text, 'tunnel'::text, 'lan_service'::text])) AND (machine_service_port IS NOT NULL)))))),
    CONSTRAINT user_machine_access_sessions_credential_kind_check CHECK ((credential_kind = 'control_plane_signed'::text)),
    CONSTRAINT user_machine_access_sessions_machine_service_port_check CHECK ((machine_service_port BETWEEN 1 AND 65535)),
    CONSTRAINT user_machine_access_sessions_state_check CHECK ((state = ANY (ARRAY['active'::text, 'revoked'::text]))),
    CONSTRAINT user_machine_access_sessions_terminal_role_check CHECK ((terminal_role = ANY (ARRAY['owner'::text, 'viewer'::text, 'interactive'::text]))),
    CONSTRAINT user_machine_access_sessions_pkey PRIMARY KEY (id)
);
CREATE INDEX user_machine_access_sessions_machine_active ON paperboat.user_machine_access_sessions USING btree (user_machine_id, created_at) WHERE (state = 'active'::text);
CREATE INDEX user_machine_access_sessions_network_authority_idx ON paperboat.user_machine_access_sessions USING btree (user_id, cli_client_session_id, user_machine_id, expires_at) WHERE ((state = 'active'::text) AND (revoked_at IS NULL));
CREATE INDEX user_machine_access_sessions_pending_revocation ON paperboat.user_machine_access_sessions USING btree (created_at) WHERE ((state = 'revoked'::text) AND (helper_revoked_at IS NULL));
CREATE INDEX user_machine_access_sessions_revocation_expiry ON paperboat.user_machine_access_sessions USING btree (expires_at) WHERE (revoked_at IS NOT NULL);
CREATE INDEX user_machine_access_sessions_account_cli ON paperboat.user_machine_access_sessions USING btree (user_id, cli_client_session_id, user_machine_id);
CREATE INDEX user_machine_access_sessions_account_machine ON paperboat.user_machine_access_sessions USING btree (user_id, user_machine_id, cli_client_session_id);
CREATE INDEX user_machine_access_sessions_account_environment ON paperboat.user_machine_access_sessions USING btree (user_id, environment_id);
CREATE INDEX user_machine_access_sessions_expires ON paperboat.user_machine_access_sessions USING btree (expires_at);
CREATE INDEX user_machine_access_sessions_machine_cleanup ON paperboat.user_machine_access_sessions USING btree (user_machine_id);
CREATE INDEX user_machine_access_sessions_terminal_active ON paperboat.user_machine_access_sessions USING btree (terminal_session_id) WHERE (state = 'active'::text);
CREATE INDEX user_machine_access_sessions_active_expiry ON paperboat.user_machine_access_sessions USING btree (expires_at) WHERE (state = 'active'::text);
CREATE INDEX user_machine_access_sessions_machine_active_expiry ON paperboat.user_machine_access_sessions USING btree (user_machine_id, expires_at) WHERE (state = 'active'::text);
CREATE INDEX user_machine_access_sessions_live_operation ON paperboat.user_machine_access_sessions USING btree (operation_key, expires_at DESC) WHERE ((state = 'active'::text) AND (operation_key IS NOT NULL));
CREATE INDEX user_machine_access_sessions_shared_terminal_active ON paperboat.user_machine_access_sessions USING btree (user_machine_id) WHERE ((state = 'active'::text) AND (terminal_role = ANY (ARRAY['viewer'::text, 'interactive'::text])));

CREATE TABLE paperboat.user_machine_terminal_session_operations (
    id text NOT NULL,
    user_machine_id text NOT NULL,
    terminal_session_id text NOT NULL,
    operation text NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    next_attempt_at timestamp with time zone DEFAULT now() NOT NULL,
    last_error text,
    completed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_machine_terminal_session_operations_operation_check CHECK ((operation = ANY (ARRAY['create'::text, 'close'::text, 'delete_history'::text]))),
    CONSTRAINT user_machine_terminal_session_operations_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'applied'::text, 'failed'::text, 'superseded'::text]))),
    CONSTRAINT user_machine_terminal_session_operations_pkey PRIMARY KEY (id)
);
CREATE UNIQUE INDEX user_machine_terminal_session_operations_one_pending ON paperboat.user_machine_terminal_session_operations USING btree (terminal_session_id, operation) WHERE (state = 'pending'::text);
CREATE INDEX user_machine_terminal_session_operations_pending_created ON paperboat.user_machine_terminal_session_operations USING btree (created_at) WHERE (state = 'pending'::text);
CREATE INDEX user_machine_terminal_session_operations_finished ON paperboat.user_machine_terminal_session_operations USING btree (completed_at) WHERE (state = ANY (ARRAY['applied'::text, 'failed'::text]));
CREATE INDEX user_machine_terminal_session_operations_session ON paperboat.user_machine_terminal_session_operations USING btree (terminal_session_id);

CREATE TABLE paperboat.user_machine_terminal_sessions (
    id text NOT NULL,
    user_machine_id text NOT NULL,
    name text NOT NULL,
    idempotency_key text,
    is_default boolean DEFAULT false NOT NULL,
    desired_state text DEFAULT 'open'::text NOT NULL,
    runtime_state text DEFAULT 'unknown'::text NOT NULL,
    last_activity_at timestamp with time zone,
    last_runtime_sync_at timestamp with time zone,
    last_runtime_sequence bigint,
    deleted_at timestamp with time zone,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    transfer_destination_machine_id text,
    owner_account text NOT NULL,
    closed_at timestamp with time zone,
    owner_team_id text,
    closed_reason text,
    runtime_generation bigint,
    in_use boolean DEFAULT false NOT NULL,
    attention text DEFAULT ''::text NOT NULL,
    attention_at timestamp with time zone,
    CONSTRAINT user_machine_terminal_sessions_check CHECK (((is_default AND (name = 'default'::text)) OR (NOT is_default))),
    CONSTRAINT user_machine_terminal_sessions_desired_state_check CHECK ((desired_state = ANY (ARRAY['open'::text, 'closed'::text, 'deleted'::text]))),
    CONSTRAINT user_machine_terminal_sessions_name_valid CHECK (((char_length(name) BETWEEN 1 AND 64) AND (name !~ '[[:cntrl:]]'::text))),
    CONSTRAINT user_machine_terminal_sessions_pkey PRIMARY KEY (id)
);
CREATE UNIQUE INDEX user_machine_terminal_sessions_idempotency ON paperboat.user_machine_terminal_sessions USING btree (user_machine_id, owner_account, idempotency_key) WHERE (idempotency_key IS NOT NULL);
CREATE INDEX user_machine_terminal_sessions_retention ON paperboat.user_machine_terminal_sessions USING btree (closed_at, id) WHERE ((deleted_at IS NULL) AND (closed_at IS NOT NULL));
CREATE INDEX user_machine_terminal_sessions_owner ON paperboat.user_machine_terminal_sessions USING btree (owner_account) WHERE (deleted_at IS NULL);
CREATE INDEX user_machine_terminal_sessions_deleted ON paperboat.user_machine_terminal_sessions USING btree (deleted_at) WHERE (deleted_at IS NOT NULL);
CREATE UNIQUE INDEX user_machine_terminal_sessions_active_name ON paperboat.user_machine_terminal_sessions USING btree (user_machine_id, owner_account, COALESCE(owner_team_id, ''::text), lower(name)) WHERE (deleted_at IS NULL);
CREATE UNIQUE INDEX user_machine_terminal_sessions_one_default ON paperboat.user_machine_terminal_sessions USING btree (user_machine_id, owner_account, COALESCE(owner_team_id, ''::text)) WHERE (is_default AND (deleted_at IS NULL));

-- Functions

CREATE FUNCTION paperboat.advance_peer_network_for_access_sessions() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  -- Only the branch taken is planned: an insert trigger has no old table.
  IF TG_OP = 'INSERT' THEN
    WITH changed AS (SELECT DISTINCT n.user_id, n.cli_client_session_id, n.user_machine_id FROM new_sessions n),
    endpoints AS (
      SELECT c.user_id, c.cli_client_session_id AS endpoint_id FROM changed c
      UNION
      SELECT m.user_id, m.id FROM changed c JOIN paperboat.user_machines m ON m.id = c.user_machine_id),
    locked AS (
      SELECT n.user_id,n.endpoint_id FROM paperboat.peer_network_identities n JOIN endpoints e USING(user_id,endpoint_id)
      ORDER BY n.user_id,n.endpoint_id FOR NO KEY UPDATE OF n)
    UPDATE paperboat.peer_network_identities n SET config_generation = config_generation + 1, updated_at = now()
    FROM locked e WHERE n.user_id = e.user_id AND n.endpoint_id = e.endpoint_id;
  ELSE
    WITH changed AS (
      SELECT n.user_id, n.cli_client_session_id, n.user_machine_id,
        bool_or((o.state = 'active' AND n.state = 'revoked'
          AND n.revocation_reason IN ('transfer_finished', 'operation_ended', 'policy_renewed')) IS NOT TRUE) AS fence
      FROM new_sessions n JOIN old_sessions o USING (id)
      WHERE ROW(n.user_id, n.cli_client_session_id, n.user_machine_id, n.state, n.revoked_at, n.expires_at)
        IS DISTINCT FROM ROW(o.user_id, o.cli_client_session_id, o.user_machine_id, o.state, o.revoked_at, o.expires_at)
      GROUP BY n.user_id, n.cli_client_session_id, n.user_machine_id),
    ends AS (
      SELECT c.user_id, c.cli_client_session_id AS endpoint_id, c.fence FROM changed c
      UNION ALL
      SELECT m.user_id, m.id, c.fence FROM changed c JOIN paperboat.user_machines m ON m.id = c.user_machine_id),
    endpoints AS (SELECT user_id, endpoint_id, bool_or(fence) AS fence FROM ends GROUP BY user_id, endpoint_id),
    locked AS (
      SELECT n.user_id,n.endpoint_id,e.fence FROM paperboat.peer_network_identities n JOIN endpoints e USING(user_id,endpoint_id)
      ORDER BY n.user_id,n.endpoint_id FOR NO KEY UPDATE OF n)
    UPDATE paperboat.peer_network_identities n
    SET relay_revocation_generation = CASE WHEN e.fence THEN n.config_generation + 1 ELSE n.relay_revocation_generation END,
      config_generation = n.config_generation + 1, updated_at = now()
    FROM locked e WHERE n.user_id = e.user_id AND n.endpoint_id = e.endpoint_id;
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.cleanup_recording_archive() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 PERFORM paperboat.queue_storage_cleanup(paperboat.workspace_folder(OLD.team_id) || 'v1/recordings/' || OLD.id || '/');
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.cleanup_waiting_files() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF OLD.stored_prefix || '/' = paperboat.workspace_folder(OLD.team_id) THEN
  PERFORM paperboat.queue_storage_cleanup(OLD.stored_prefix || '/v1/files/' || OLD.request_id || '/');
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.end_terminal_sharing_with_session() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE session text;
BEGIN
 IF TG_OP='DELETE' THEN session:=OLD.id; ELSE session:=NEW.id; END IF;
 IF TG_OP='DELETE' THEN
  UPDATE team_resource_bindings SET active=false,generation=generation+1 WHERE resource_kind='terminal_session' AND resource_id=session AND active;
 ELSIF NEW.deleted_at IS NOT NULL OR NEW.desired_state IN ('closed','deleted') OR NEW.runtime_state IN ('closed','exited','deleted') THEN
  UPDATE team_resource_bindings SET active=false,generation=generation+1 WHERE resource_kind='terminal_session' AND resource_id=session AND active;
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.login_credential(login text) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT coalesce((SELECT c.user_id || ' ' || c.api_token_id FROM cli_client_sessions c WHERE c.id=login), '')
$$;

CREATE FUNCTION paperboat.login_team_machine_capability_allowed(login text, actor text, team text, machine text, capability text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
DECLARE asked text := coalesce(current_setting('paperboat.credential', true), ''); opened text := login_credential(login); allowed boolean;
BEGIN
 IF opened=asked THEN RETURN team_machine_capability_allowed(actor, team, machine, capability); END IF;
 PERFORM set_config('paperboat.credential', opened, true);
 allowed := team_machine_capability_allowed(actor, team, machine, capability);
 PERFORM set_config('paperboat.credential', asked, true);
 RETURN allowed;
END $$;

CREATE FUNCTION paperboat.login_terminal_session_role(login text, actor text, session text) RETURNS text
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
DECLARE asked text := coalesce(current_setting('paperboat.credential', true), ''); opened text := login_credential(login); role text;
BEGIN
 IF opened=asked THEN RETURN terminal_session_role(actor, session); END IF;
 PERFORM set_config('paperboat.credential', opened, true);
 role := terminal_session_role(actor, session);
 PERFORM set_config('paperboat.credential', asked, true);
 RETURN role;
END $$;

CREATE FUNCTION paperboat.machine_ssh_host_key_owner_account() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.account_id IS NULL THEN
    SELECT user_id INTO NEW.account_id FROM paperboat.user_machines WHERE id = NEW.user_machine_id;
  END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.peer_network_recording_admissions(wanted_endpoint text, wanted_account text, at_time timestamp with time zone, admitted text[]) RETURNS TABLE(id text, cli text, machine text, cli_account text, machine_account text, expiry timestamp with time zone)
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN RETURN QUERY
 SELECT DISTINCT ON (a.recording_id, a.native_cli_session_id, a.machine_id) a.recording_id, a.native_cli_session_id, a.machine_id, a.account_id, m.user_id, a.expires_at
 FROM paperboat.recording_native_admissions a
 JOIN paperboat.cli_client_sessions c ON c.id = a.native_cli_session_id AND c.user_id = a.account_id AND c.state = 'active' AND c.revoked_at IS NULL
 JOIN paperboat.users u ON u.id = a.account_id AND u.status = 'active'
 JOIN paperboat.user_machines m ON m.id = a.machine_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL
 JOIN paperboat.session_recordings r ON r.id = a.recording_id AND r.machine_id = a.machine_id
 LEFT JOIN paperboat.teams t ON t.team_id = r.team_id AND t.deleted_at IS NULL AND NOT t.suspended
 WHERE ((a.native_cli_session_id = wanted_endpoint AND a.account_id = wanted_account) OR (a.machine_id = wanted_endpoint AND m.user_id = wanted_account))
 AND (a.expires_at > at_time OR a.recording_id = ANY(admitted))
 AND (r.team_id = 'personal:' || a.account_id OR NOT isempty(paperboat.workspace_policy_rule_ports(a.account_id, t.team_id, a.machine_id, 'recording_view')))
 ORDER BY a.recording_id, a.native_cli_session_id, a.machine_id, a.expires_at DESC LIMIT 257;
END $$;

CREATE FUNCTION paperboat.publish_machine_access_sessions() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM paperboat.publish_access_session_topic(ARRAY(SELECT DISTINCT user_machine_id FROM new_sessions));
  ELSE
    PERFORM paperboat.publish_access_session_topic(ARRAY(SELECT DISTINCT c.user_machine_id FROM (
      SELECT id, user_machine_id, state FROM new_sessions
       WHERE (state = 'revoked' AND revocation_reason IN ('transfer_finished', 'operation_ended')) IS NOT TRUE
      EXCEPT SELECT id, user_machine_id, state FROM old_sessions) c));
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_managed_ssh_account(account text) RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_account_topic(ARRAY[account], 'machine_access');
  PERFORM paperboat.publish_machine_topic(ARRAY(
    SELECT own.id FROM paperboat.user_machines own
     JOIN paperboat.team_members member ON member.team_id = own.owner_team_id AND member.active
     WHERE member.account_id = account AND own.deleted_at IS NULL AND own.revoked_at IS NULL
    UNION
    SELECT b.resource_id FROM paperboat.team_resource_bindings b
     JOIN paperboat.team_members member ON member.team_id = b.team_id AND member.active
     WHERE member.account_id = account AND b.resource_kind = 'machine' AND b.active), 'machine_access');
END $$;

CREATE FUNCTION paperboat.publish_managed_ssh_client_key() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_managed_ssh_account(NEW.user_id);
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_peer_policy_access_sessions() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  -- A changed row's new version is not in old_sessions and its old version not in new_sessions.
  PERFORM paperboat.publish_peer_policy(ARRAY(
    SELECT DISTINCT k FROM (
      (SELECT id, user_machine_id, user_id, cli_client_session_id, state, revoked_at, expires_at, capabilities, team_id, terminal_session_id,
        terminal_role, terminal_grant_generation, terminal_binding_generation, terminal_membership_generation, machine_service_port FROM new_sessions
       EXCEPT SELECT id, user_machine_id, user_id, cli_client_session_id, state, revoked_at, expires_at, capabilities, team_id, terminal_session_id,
        terminal_role, terminal_grant_generation, terminal_binding_generation, terminal_membership_generation, machine_service_port FROM old_sessions)
      UNION ALL
      (SELECT id, user_machine_id, user_id, cli_client_session_id, state, revoked_at, expires_at, capabilities, team_id, terminal_session_id,
        terminal_role, terminal_grant_generation, terminal_binding_generation, terminal_membership_generation, machine_service_port FROM old_sessions
       EXCEPT SELECT id, user_machine_id, user_id, cli_client_session_id, state, revoked_at, expires_at, capabilities, team_id, terminal_session_id,
        terminal_role, terminal_grant_generation, terminal_binding_generation, terminal_membership_generation, machine_service_port FROM new_sessions)) c,
      LATERAL unnest(ARRAY['self:' || c.user_machine_id, 'self:' || c.cli_client_session_id]) k));
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_ssh_host_key_set() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machines_audience(ARRAY[NEW.user_machine_id], 'inventory');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_stored_files() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF TG_OP = 'UPDATE' AND OLD.status IS NOT DISTINCT FROM NEW.status AND OLD.stored_uploaded IS NOT DISTINCT FROM NEW.stored_uploaded
    AND OLD.stored_prefix IS NOT DISTINCT FROM NEW.stored_prefix THEN
  RETURN NULL;
 END IF;
 IF NEW.held_machine_id IS NOT NULL THEN
  IF TG_OP = 'UPDATE' THEN
   PERFORM paperboat.publish_machine_topic(ARRAY[NEW.held_machine_id], 'stored_files');
  END IF;
 ELSIF NEW.stored_prefix IS NOT NULL AND NEW.stored_uploaded AND NEW.status='approved' THEN
  PERFORM paperboat.publish_machine_topic(coalesce((SELECT array_agg(m.id) FROM paperboat.user_machines m
   WHERE (m.user_id=NEW.recipient_account OR m.id=NEW.destination_machine_id) AND m.deleted_at IS NULL AND m.revoked_at IS NULL), '{}'::text[]), 'stored_files');
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_team_inbox() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF TG_OP = 'UPDATE' AND OLD.status IS NOT DISTINCT FROM NEW.status THEN
  RETURN NULL;
 END IF;
 PERFORM paperboat.publish_machine_topic(coalesce((SELECT array_agg(m.id) FROM paperboat.user_machines m
  WHERE m.user_id=NEW.recipient_account AND m.deleted_at IS NULL AND m.revoked_at IS NULL), '{}'::text[]), 'team_inbox');
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_team_recording_policy(wanted_teams text[]) RETURNS void
    LANGUAGE sql
    AS $$
 SELECT paperboat.publish_machine_topic(coalesce((SELECT array_agg(c.id) FROM (
   SELECT m.id FROM paperboat.user_machines m
    WHERE m.owner_team_id = ANY(wanted_teams) AND m.deleted_at IS NULL AND m.revoked_at IS NULL
   UNION
   SELECT m.id FROM paperboat.team_resource_bindings b JOIN paperboat.user_machines m ON m.id = b.resource_id
    WHERE b.team_id = ANY(wanted_teams) AND b.resource_kind = 'machine' AND b.active AND m.owner_team_id IS NULL AND m.deleted_at IS NULL AND m.revoked_at IS NULL) c), '{}'::text[]), 'recording_policy');
$$;

CREATE FUNCTION paperboat.queue_storage_cleanup(folder text) RETURNS void
    LANGUAGE sql
    AS $$
 INSERT INTO paperboat.storage_cleanup(prefix) VALUES(folder) ON CONFLICT (prefix) DO UPDATE SET queued_at = now()
$$;

CREATE FUNCTION paperboat.record_terminal_ended() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 INSERT INTO paperboat.audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,idempotency_key,metadata)
 VALUES('event_'||gen_random_uuid()::text,NEW.owner_account,'system','terminal.ended','terminal_session',NEW.id,
  'terminal.ended:'||NEW.id||':'||coalesce(NEW.runtime_generation,0),jsonb_build_object('reason',coalesce(NEW.closed_reason,'exited')))
 ON CONFLICT(event_type,resource_type,resource_id,idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.recording_viewers(team text) RETURNS SETOF text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH p AS (SELECT id FROM workspace_policies WHERE team_id = team),
 members AS (
  SELECT m.account_id, CASE WHEN t.owner_account = m.account_id THEN 'owner' ELSE m.role END AS role
  FROM teams t JOIN team_members m USING (team_id) WHERE t.team_id = team AND m.active)
 SELECT DISTINCT a.account_id FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id JOIN members a ON
      r.subject_kind = 'all'
   OR (r.subject_kind = 'account' AND r.subject_id = a.account_id)
   OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
   OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = a.account_id))
 WHERE r.action = 'recording_view' AND NOT r.deny;
$$;

CREATE FUNCTION paperboat.seed_terminal_browser_access_policy() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
    INSERT INTO terminal_browser_access_policies (terminal_session_id, audience)
    VALUES (NEW.id, 'owner')
    ON CONFLICT (terminal_session_id) DO NOTHING;
    RETURN NEW;
END
$$;

CREATE FUNCTION paperboat.snapshot_native_usage_authority() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 INSERT INTO paperboat.native_usage_authorities(access_session_id,machine_id,installation_generation,workspace_id,resource_kind,resource_id,resource_name,resource_route_id,machine_name,capabilities,admitted_at,expires_at,retain_until,actor_account_id)
 SELECT NEW.id,m.id,m.installation_generation,
 CASE WHEN pub.id IS NOT NULL THEN coalesce('team:'||pub.owner_team_id,'personal:'||pub.account_id) WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.owner_account) ELSE coalesce('team:'||NEW.team_id,'team:'||m.owner_team_id,'personal:'||m.user_id) END,
 CASE WHEN pub.id IS NOT NULL THEN 'tunnel' WHEN NEW.machine_service_source_kind='lazy_policy' THEN 'lazy_policy' WHEN NEW.machine_service_port IS NOT NULL OR NEW.machine_service_source_kind='exit' THEN 'machine_service' WHEN t.id IS NOT NULL THEN 'terminal' ELSE 'machine' END,
 coalesce(pub.id,CASE WHEN NEW.machine_service_source_kind='lazy_policy' THEN NEW.machine_service_source_id END,t.id,m.id),
 coalesce(pub.name,CASE WHEN NEW.machine_service_port IS NOT NULL THEN m.alias||':'||NEW.machine_service_port END,t.name,m.alias),
 CASE WHEN NEW.machine_service_port IS NOT NULL THEN 'tcp:'||NEW.machine_service_port ELSE '' END,m.alias,
 CASE WHEN t.id IS NOT NULL AND cardinality(NEW.capabilities)=0 THEN ARRAY['terminal'] ELSE NEW.capabilities END,NEW.created_at,least(NEW.expires_at,coalesce(NEW.revoked_at,NEW.expires_at)),NEW.expires_at+interval '7 days',NEW.user_id
 FROM paperboat.user_machines m
 LEFT JOIN paperboat.user_machine_terminal_sessions t ON t.id=coalesce(NEW.terminal_session_id,nullif(NEW.operation_id,'')) AND t.user_machine_id=m.id
 LEFT JOIN paperboat.tunnels pub ON NEW.machine_service_source_kind='tunnel' AND pub.id=NEW.machine_service_source_id AND pub.created_by_host_id=m.id
 WHERE m.id=NEW.user_machine_id
 ON CONFLICT(access_session_id) DO UPDATE SET
 actor_account_id=coalesce(native_usage_authorities.actor_account_id,EXCLUDED.actor_account_id),
 expires_at=EXCLUDED.expires_at,retain_until=greatest(native_usage_authorities.retain_until,EXCLUDED.retain_until);
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.terminal_policy_role(actor text, session text, open_to text) RETURNS text
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
DECLARE
 host text := (SELECT s.user_machine_id FROM user_machine_terminal_sessions s WHERE s.id = session);
 deciding text[] := terminal_policy_teams(session);
 sharing text := terminal_sharing_mode(session, deciding);
BEGIN
 IF sharing = 'off' OR (sharing = 'emails' AND actor = '') THEN RETURN 'none'; END IF;
 -- Most teams have no such rule, and lists ask for every shared terminal: two lookups instead of every deny below.
 IF NOT EXISTS(SELECT 1 FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action IN ('terminal_watch', 'terminal_control') WHERE w.team_id = ANY(deciding))
  AND NOT EXISTS(SELECT 1 FROM user_machines m JOIN workspace_policies w ON w.owner_account = m.user_id
   JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action IN ('terminal_watch', 'terminal_control') WHERE m.id = host AND m.owner_team_id IS NULL) THEN RETURN NULL; END IF;
 IF machine_policy_denies(actor, host, 'terminal_watch')
  OR EXISTS(SELECT 1 FROM unnest(deciding) d WHERE workspace_policy_denies(actor, d, host, 'terminal_watch')) THEN RETURN 'none'; END IF;
 IF machine_policy_denies(actor, host, 'terminal_control')
  OR EXISTS(SELECT 1 FROM unnest(deciding) d WHERE workspace_policy_denies(actor, d, host, 'terminal_control')) THEN RETURN 'viewer'; END IF;
 IF open_to IS NOT NULL AND team_machine_bound_for(actor, open_to, host)
  AND NOT isempty(workspace_policy_rule_ports(actor, open_to, host, 'terminal_control')) THEN RETURN 'interactive'; END IF;
 RETURN NULL;
END
$$;

CREATE FUNCTION paperboat.terminal_policy_teams(session text) RETURNS text[]
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT coalesce(array_agg(DISTINCT team), '{}') FROM (
  SELECT unnest(ARRAY[s.owner_team_id, m.owner_team_id]) AS team FROM user_machine_terminal_sessions s JOIN user_machines m ON m.id = s.user_machine_id WHERE s.id = session
  UNION ALL SELECT b.team_id FROM team_resource_bindings b WHERE b.resource_kind = 'terminal_session' AND b.resource_id = session AND b.active
  UNION ALL SELECT p.team_id FROM terminal_browser_access_policies p WHERE p.terminal_session_id = session AND p.audience = 'team') t WHERE team IS NOT NULL;
$$;

CREATE FUNCTION paperboat.terminal_session_role(actor text, session text) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE
  WHEN NOT EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id=session AND machine_capability_allowed(s.owner_account,s.user_machine_id,'terminal')) THEN NULL
  WHEN EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id=session AND s.owner_account=actor AND s.deleted_at IS NULL) THEN 'owner'
  ELSE (SELECT CASE WHEN shared.role IS NOT NULL THEN nullif(coalesce(terminal_policy_role(actor,session,shared.open_to),shared.role),'none') END
   FROM (SELECT all_grant.team_id AS open_to,CASE WHEN selected.account_id IS NOT NULL THEN CASE WHEN selected.active THEN selected.role END ELSE all_grant.role END AS role
    FROM team_resource_bindings b
    JOIN teams t USING(team_id)
    JOIN team_members m ON m.team_id=b.team_id AND m.account_id=actor AND m.active
    LEFT JOIN team_terminal_session_grants selected ON selected.team_id=b.team_id AND selected.terminal_session_id=b.resource_id AND selected.audience='selected_member' AND selected.account_id=actor
    LEFT JOIN team_terminal_session_grants all_grant ON all_grant.team_id=b.team_id AND all_grant.terminal_session_id=b.resource_id AND all_grant.audience='all_members' AND all_grant.active
    WHERE b.resource_kind='terminal_session' AND b.resource_id=session AND b.active AND t.deleted_at IS NULL
     AND team_paid_entitled(b.team_id)
     AND team_member_sso_ok(b.team_id,actor)
     AND (selected.account_id IS NOT NULL OR all_grant.team_id IS NOT NULL)
    ORDER BY CASE WHEN selected.account_id IS NOT NULL THEN 0 ELSE 1 END LIMIT 1) shared)
 END;
$$;

CREATE FUNCTION paperboat.terminal_sharing_mode(session text, teams text[]) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN bool_or(mode = 'off') THEN 'off' WHEN bool_or(mode = 'emails') THEN 'emails' ELSE 'anyone' END FROM (
  SELECT w.terminal_sharing AS mode FROM workspace_policies w WHERE w.team_id = ANY(teams)
  UNION ALL SELECT w.terminal_sharing FROM user_machine_terminal_sessions s JOIN workspace_policies w ON w.owner_account = s.owner_account WHERE s.id = session AND s.owner_team_id IS NULL) modes;
$$;

CREATE FUNCTION paperboat.workspace_folder(scope text) RETURNS text
    LANGUAGE sql IMMUTABLE
    AS $$
 SELECT 'workspaces/' || encode(sha256(convert_to(scope, 'UTF8')), 'hex') || '/'
$$;

-- Triggers

CREATE TRIGGER machine_ssh_host_key_owner_account BEFORE INSERT ON paperboat.machine_ssh_host_key_owners FOR EACH ROW EXECUTE FUNCTION paperboat.machine_ssh_host_key_owner_account();
CREATE TRIGGER machine_ssh_host_key_sets_publish_insert AFTER INSERT ON paperboat.machine_ssh_host_key_sets FOR EACH ROW WHEN ((new.state = 'active'::text)) EXECUTE FUNCTION paperboat.publish_ssh_host_key_set();
CREATE TRIGGER machine_ssh_host_key_sets_publish_update AFTER UPDATE OF state ON paperboat.machine_ssh_host_key_sets FOR EACH ROW WHEN (((new.state = 'active'::text) AND (old.state IS DISTINCT FROM new.state))) EXECUTE FUNCTION paperboat.publish_ssh_host_key_set();
CREATE TRIGGER managed_ssh_client_keys_publish_insert AFTER INSERT ON paperboat.managed_ssh_client_keys FOR EACH ROW EXECUTE FUNCTION paperboat.publish_managed_ssh_client_key();
CREATE TRIGGER managed_ssh_client_keys_publish_update AFTER UPDATE OF state, public_key ON paperboat.managed_ssh_client_keys FOR EACH ROW WHEN (((old.state, old.public_key) IS DISTINCT FROM (new.state, new.public_key))) EXECUTE FUNCTION paperboat.publish_managed_ssh_client_key();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE OR UPDATE ON paperboat.recording_keys FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE OR UPDATE ON paperboat.recording_native_admissions FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER session_recordings_storage_cleanup AFTER DELETE ON paperboat.session_recordings FOR EACH ROW WHEN (old.archive_on_server) EXECUTE FUNCTION paperboat.cleanup_recording_archive();
CREATE TRIGGER team_inbox_requests_machine_snapshot BEFORE INSERT ON paperboat.team_inbox_requests FOR EACH ROW EXECUTE FUNCTION paperboat.snapshot_machine_history();
CREATE TRIGGER team_inbox_storage_cleanup AFTER DELETE ON paperboat.team_inbox_requests FOR EACH ROW WHEN (((old.stored_prefix IS NOT NULL) AND (old.stored_deleted_at IS NULL))) EXECUTE FUNCTION paperboat.cleanup_waiting_files();
CREATE TRIGGER team_inbox_stored_files AFTER INSERT OR UPDATE OF status, stored_uploaded ON paperboat.team_inbox_requests FOR EACH ROW EXECUTE FUNCTION paperboat.publish_stored_files();
CREATE TRIGGER team_inbox_topic AFTER INSERT OR UPDATE OF status ON paperboat.team_inbox_requests FOR EACH ROW EXECUTE FUNCTION paperboat.publish_team_inbox();
CREATE TRIGGER peer_policy_delete AFTER DELETE ON paperboat.team_terminal_session_grants REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_teams();
CREATE TRIGGER peer_policy_insert AFTER INSERT ON paperboat.team_terminal_session_grants REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_teams();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.team_terminal_session_grants REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_teams();
CREATE TRIGGER terminal_access_grant AFTER INSERT OR DELETE OR UPDATE ON paperboat.team_terminal_session_grants FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_invalid_terminal_session_access();
CREATE TRIGGER native_usage_admission AFTER INSERT ON paperboat.user_machine_access_sessions FOR EACH ROW EXECUTE FUNCTION paperboat.snapshot_native_usage_authority();
CREATE TRIGGER native_usage_admission_update AFTER UPDATE OF expires_at, revoked_at ON paperboat.user_machine_access_sessions FOR EACH ROW WHEN (((old.expires_at IS DISTINCT FROM new.expires_at) OR (LEAST(old.expires_at, COALESCE(old.revoked_at, old.expires_at)) IS DISTINCT FROM LEAST(new.expires_at, COALESCE(new.revoked_at, new.expires_at))))) EXECUTE FUNCTION paperboat.snapshot_native_usage_authority();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE ON paperboat.user_machine_access_sessions FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.user_machine_access_sessions REFERENCING OLD TABLE AS old_sessions NEW TABLE AS new_sessions FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_access_sessions();
CREATE TRIGGER user_machine_access_peer_network_generation_insert AFTER INSERT ON paperboat.user_machine_access_sessions REFERENCING NEW TABLE AS new_sessions FOR EACH STATEMENT EXECUTE FUNCTION paperboat.advance_peer_network_for_access_sessions();
CREATE TRIGGER user_machine_access_peer_network_generation_update AFTER UPDATE ON paperboat.user_machine_access_sessions REFERENCING OLD TABLE AS old_sessions NEW TABLE AS new_sessions FOR EACH STATEMENT EXECUTE FUNCTION paperboat.advance_peer_network_for_access_sessions();
CREATE TRIGGER user_machine_access_sessions_publish_update AFTER UPDATE ON paperboat.user_machine_access_sessions REFERENCING OLD TABLE AS old_sessions NEW TABLE AS new_sessions FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_machine_access_sessions();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE ON paperboat.user_machine_terminal_sessions FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.user_machine_terminal_sessions FOR EACH ROW WHEN (((old.user_machine_id, old.owner_account, old.owner_team_id, old.deleted_at, old.desired_state, old.closed_at, old.transfer_destination_machine_id) IS DISTINCT FROM (new.user_machine_id, new.owner_account, new.owner_team_id, new.deleted_at, new.desired_state, new.closed_at, new.transfer_destination_machine_id))) EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER terminal_browser_access_policy_default AFTER INSERT ON paperboat.user_machine_terminal_sessions FOR EACH ROW EXECUTE FUNCTION paperboat.seed_terminal_browser_access_policy();
CREATE TRIGGER terminal_sharing_machine_session AFTER DELETE OR UPDATE ON paperboat.user_machine_terminal_sessions FOR EACH ROW EXECUTE FUNCTION paperboat.end_terminal_sharing_with_session();
CREATE TRIGGER user_machine_terminal_session_ended AFTER UPDATE OF closed_at ON paperboat.user_machine_terminal_sessions FOR EACH ROW WHEN (((old.closed_at IS NULL) AND (new.closed_at IS NOT NULL) AND (new.desired_state = 'open'::text))) EXECUTE FUNCTION paperboat.record_terminal_ended();

-- +goose StatementEnd
