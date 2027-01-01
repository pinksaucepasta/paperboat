-- Encrypted environment variables.

-- +goose Up
-- +goose StatementBegin

SET LOCAL check_function_bodies = false; -- a function may name tables and functions that come later

-- Tables

CREATE TABLE paperboat.environment_named_vault_wraps (
    vault_id text NOT NULL,
    recipient_kind text NOT NULL,
    recipient_id text NOT NULL,
    key_epoch integer NOT NULL,
    wrapped bytea NOT NULL,
    CONSTRAINT environment_named_vault_wraps_recipient_kind_check CHECK ((recipient_kind = ANY (ARRAY['account'::text, 'team'::text]))),
    CONSTRAINT environment_named_vault_wraps_wrapped_check CHECK ((octet_length(wrapped) BETWEEN 1 AND 1168)),
    CONSTRAINT environment_named_vault_wraps_pkey PRIMARY KEY (vault_id, recipient_kind, recipient_id)
);

CREATE TABLE paperboat.environment_named_vaults (
    id text NOT NULL,
    owner_account text NOT NULL,
    team_id text,
    name text NOT NULL,
    key_epoch integer DEFAULT 1 NOT NULL,
    revision bigint DEFAULT 0 NOT NULL,
    envelope bytea,
    rekey_required boolean DEFAULT false NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_at timestamp with time zone,
    CONSTRAINT environment_named_vaults_envelope_check CHECK ((octet_length(envelope) <= 1048576)),
    CONSTRAINT environment_named_vaults_key_epoch_check CHECK ((key_epoch >= 1)),
    CONSTRAINT environment_named_vaults_revision_check CHECK ((revision >= 0)),
    CONSTRAINT environment_named_vaults_pkey PRIMARY KEY (id)
);
CREATE UNIQUE INDEX environment_named_vaults_live_name ON paperboat.environment_named_vaults USING btree (COALESCE(team_id, ('personal:'::text || owner_account)), name) WHERE (deleted_at IS NULL);

CREATE TABLE paperboat.environment_password_vaults (
    account_id text NOT NULL,
    generation bigint NOT NULL,
    document_id text NOT NULL,
    envelope bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    passkey_offer_answered boolean DEFAULT false NOT NULL,
    CONSTRAINT environment_password_vaults_document_id_check CHECK ((document_id ~ '^sha256:[0-9a-f]{64}$'::text)),
    CONSTRAINT environment_password_vaults_envelope_check CHECK ((octet_length(envelope) BETWEEN 1 AND 270432)),
    CONSTRAINT environment_password_vaults_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_password_vaults_pkey PRIMARY KEY (account_id)
);

CREATE TABLE paperboat.environment_vault_account_configurations (
    account_id text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    configured_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT environment_vault_account_configurations_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_account_configurations_pkey PRIMARY KEY (account_id)
);

CREATE TABLE paperboat.environment_vault_hosts (
    machine_id text NOT NULL,
    account_id text NOT NULL,
    installation_generation bigint NOT NULL,
    host_key_generation bigint NOT NULL,
    host_public bytea NOT NULL,
    CONSTRAINT environment_vault_hosts_host_key_generation_check CHECK ((host_key_generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_hosts_host_public_check CHECK ((octet_length(host_public) = 1216)),
    CONSTRAINT environment_vault_hosts_installation_generation_check CHECK ((installation_generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_hosts_pkey PRIMARY KEY (machine_id)
);

CREATE TABLE paperboat.environment_vault_layer_fences (
    workspace_id text NOT NULL,
    owner_kind text NOT NULL,
    owner_id text NOT NULL,
    source_machine_id text NOT NULL,
    generation bigint NOT NULL,
    CONSTRAINT environment_vault_layer_fences_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_layer_fences_pkey PRIMARY KEY (workspace_id, owner_kind, owner_id, source_machine_id)
);

CREATE TABLE paperboat.environment_vault_layers (
    machine_id text NOT NULL,
    workspace_id text NOT NULL,
    owner_kind text NOT NULL,
    owner_id text NOT NULL,
    source_machine_id text NOT NULL,
    delivery_generation bigint NOT NULL,
    document_id text NOT NULL,
    installation_generation bigint NOT NULL,
    host_key_generation bigint NOT NULL,
    applied_fence_generation bigint NOT NULL,
    writer_account text NOT NULL,
    writer_public bytea NOT NULL,
    envelope bytea NOT NULL,
    observation_seq bigint DEFAULT 0 NOT NULL,
    observation_digest bytea,
    observation bytea,
    CONSTRAINT environment_vault_layer_observation_complete CHECK ((((observation_seq = 0) AND (observation_digest IS NULL) AND (observation IS NULL)) OR ((observation_seq > 0) AND (observation_digest IS NOT NULL) AND (observation IS NOT NULL)))),
    CONSTRAINT environment_vault_layers_applied_fence_generation_check CHECK ((applied_fence_generation > 0)),
    CONSTRAINT environment_vault_layers_delivery_generation_check CHECK ((delivery_generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_layers_document_id_check CHECK ((document_id ~ '^sha256:[a-f0-9]{64}$'::text)),
    CONSTRAINT environment_vault_layers_envelope_check CHECK ((octet_length(envelope) BETWEEN 1 AND 327680)),
    CONSTRAINT environment_vault_layers_host_key_generation_check CHECK ((host_key_generation > 0)),
    CONSTRAINT environment_vault_layers_installation_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT environment_vault_layers_observation_check CHECK (((observation IS NULL) OR (octet_length(observation) BETWEEN 1 AND 4096))),
    CONSTRAINT environment_vault_layers_observation_digest_check CHECK (((observation_digest IS NULL) OR (octet_length(observation_digest) = 32))),
    CONSTRAINT environment_vault_layers_observation_seq_check CHECK ((observation_seq BETWEEN 0 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_layers_writer_public_check CHECK ((octet_length(writer_public) = 32)),
    CONSTRAINT environment_vault_layers_pkey PRIMARY KEY (machine_id, workspace_id, owner_kind, owner_id, source_machine_id)
);

CREATE TABLE paperboat.environment_vault_operations (
    account_id text NOT NULL,
    operation_id text NOT NULL,
    request_digest bytea NOT NULL,
    result bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT environment_vault_operations_request_digest_check CHECK ((octet_length(request_digest) = 32)),
    CONSTRAINT environment_vault_operations_result_check CHECK ((octet_length(result) BETWEEN 1 AND 2097152)),
    CONSTRAINT environment_vault_operations_pkey PRIMARY KEY (account_id, operation_id)
);
CREATE INDEX environment_vault_operations_created ON paperboat.environment_vault_operations USING btree (created_at);

CREATE TABLE paperboat.environment_vault_passkeys (
    account_id text NOT NULL,
    credential_id text NOT NULL,
    name text NOT NULL,
    salt bytea NOT NULL,
    public_key bytea NOT NULL,
    signature bytea NOT NULL,
    wrapped_key bytea NOT NULL,
    transports text[] DEFAULT '{}'::text[] NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_used_at timestamp with time zone,
    CONSTRAINT environment_vault_passkeys_credential_id_check CHECK (((credential_id ~ '^[A-Za-z0-9_-]+$'::text) AND (char_length(credential_id) <= 1364))),
    CONSTRAINT environment_vault_passkeys_name_check CHECK ((char_length(name) BETWEEN 1 AND 64)),
    CONSTRAINT environment_vault_passkeys_salt_check CHECK ((octet_length(salt) = 32)),
    CONSTRAINT environment_vault_passkeys_signature_check CHECK ((octet_length(signature) = 64)),
    CONSTRAINT environment_vault_passkeys_transports_check CHECK ((cardinality(transports) <= 8)),
    CONSTRAINT environment_vault_passkeys_pkey PRIMARY KEY (account_id, credential_id)
);

CREATE TABLE paperboat.environment_vault_personal_epochs (
    account_id text NOT NULL,
    key_epoch bigint NOT NULL,
    rotation_required boolean DEFAULT false NOT NULL,
    CONSTRAINT environment_vault_personal_epochs_key_epoch_check CHECK ((key_epoch BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_personal_epochs_pkey PRIMARY KEY (account_id)
);

CREATE TABLE paperboat.environment_vault_personal_rotation_scopes (
    account_id text NOT NULL,
    operation_id text NOT NULL,
    machine_id text DEFAULT ''::text NOT NULL,
    document_id text NOT NULL,
    envelope bytea NOT NULL,
    workspace_id text NOT NULL,
    record_replacement jsonb DEFAULT '{"envelopes": [], "document_ids": [], "expected_sequence": 0}'::jsonb NOT NULL,
    CONSTRAINT environment_vault_personal_rotation_scopes_document_id_check CHECK ((document_id ~ '^sha256:[0-9a-f]{64}$'::text)),
    CONSTRAINT environment_vault_personal_rotation_scopes_envelope_check CHECK ((octet_length(envelope) BETWEEN 1 AND 264192)),
    CONSTRAINT environment_vault_personal_rotation_scopes_pkey PRIMARY KEY (account_id, workspace_id, machine_id)
);

CREATE TABLE paperboat.environment_vault_personal_rotations (
    account_id text NOT NULL,
    operation_id text NOT NULL,
    expected_vault_document_id text NOT NULL,
    CONSTRAINT environment_vault_personal_rotation_account_id_operation_id_key UNIQUE (account_id, operation_id)
);
ALTER TABLE paperboat.environment_vault_personal_rotations
    ADD CONSTRAINT environment_vault_personal_rotations_pkey PRIMARY KEY (account_id);

CREATE TABLE paperboat.environment_vault_record_heads (
    workspace_id text NOT NULL,
    owner_kind text NOT NULL,
    owner_id text NOT NULL,
    machine_id text NOT NULL,
    key_epoch bigint NOT NULL,
    sequence bigint DEFAULT 0 NOT NULL,
    floor_sequence bigint DEFAULT 0 NOT NULL,
    cursor_key bytea NOT NULL,
    CONSTRAINT environment_vault_record_heads_check CHECK (((floor_sequence >= 0) AND (floor_sequence <= sequence))),
    CONSTRAINT environment_vault_record_heads_cursor_key_check CHECK ((octet_length(cursor_key) = 32)),
    CONSTRAINT environment_vault_record_heads_key_epoch_check CHECK ((key_epoch BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_record_heads_sequence_check CHECK ((sequence BETWEEN 0 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_record_heads_pkey PRIMARY KEY (workspace_id, owner_kind, owner_id, machine_id)
);

CREATE TABLE paperboat.environment_vault_record_versions (
    workspace_id text NOT NULL,
    owner_kind text NOT NULL,
    owner_id text NOT NULL,
    machine_id text NOT NULL,
    key_epoch bigint NOT NULL,
    record_id text NOT NULL,
    revision bigint NOT NULL,
    deleted boolean NOT NULL,
    sequence bigint NOT NULL,
    document_id text NOT NULL,
    envelope bytea NOT NULL,
    ciphertext_bytes integer NOT NULL,
    writer_public bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT environment_vault_record_versions_ciphertext_bytes_check CHECK ((ciphertext_bytes BETWEEN 17 AND 32927)),
    CONSTRAINT environment_vault_record_versions_document_id_check CHECK ((document_id ~ '^sha256:[a-f0-9]{64}$'::text)),
    CONSTRAINT environment_vault_record_versions_envelope_check CHECK ((octet_length(envelope) BETWEEN 1 AND 34943)),
    CONSTRAINT environment_vault_record_versions_key_epoch_check CHECK ((key_epoch BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_record_versions_record_id_check CHECK ((record_id ~ '^[a-f0-9]{64}$'::text)),
    CONSTRAINT environment_vault_record_versions_revision_check CHECK ((revision BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_record_versions_sequence_check CHECK ((sequence BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_record_versions_writer_public_check CHECK ((octet_length(writer_public) = 32)),
    CONSTRAINT environment_vault_record_versions_pkey PRIMARY KEY (workspace_id, owner_kind, owner_id, machine_id, key_epoch, record_id, revision)
);
CREATE INDEX environment_vault_record_delta ON paperboat.environment_vault_record_versions USING btree (workspace_id, owner_kind, owner_id, machine_id, key_epoch, sequence, record_id);

CREATE TABLE paperboat.environment_vault_scopes (
    owner_kind text NOT NULL,
    owner_id text NOT NULL,
    machine_id text DEFAULT ''::text NOT NULL,
    key_epoch bigint NOT NULL,
    revision bigint NOT NULL,
    document_id text NOT NULL,
    envelope bytea NOT NULL,
    writer_public bytea NOT NULL,
    workspace_id text NOT NULL,
    CONSTRAINT environment_vault_scopes_check CHECK (((owner_kind = 'personal'::text) OR (machine_id = ''::text))),
    CONSTRAINT environment_vault_scopes_document_id_check CHECK ((document_id ~ '^sha256:[0-9a-f]{64}$'::text)),
    CONSTRAINT environment_vault_scopes_envelope_check CHECK ((octet_length(envelope) BETWEEN 1 AND 264192)),
    CONSTRAINT environment_vault_scopes_key_epoch_check CHECK ((key_epoch BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_scopes_owner_kind_check CHECK ((owner_kind = ANY (ARRAY['personal'::text, 'team'::text]))),
    CONSTRAINT environment_vault_scopes_revision_check CHECK ((revision BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_scopes_writer_public_check CHECK ((octet_length(writer_public) = 32)),
    CONSTRAINT environment_vault_scopes_pkey PRIMARY KEY (workspace_id, owner_kind, owner_id, machine_id)
);

CREATE TABLE paperboat.environment_vault_team_grants (
    team_id text NOT NULL,
    account_id text NOT NULL,
    membership_generation bigint NOT NULL,
    team_epoch bigint NOT NULL,
    recipient_vault_generation bigint NOT NULL,
    recipient_sharing_public bytea NOT NULL,
    document_id text NOT NULL,
    envelope bytea NOT NULL,
    sender_writer_public bytea NOT NULL,
    acknowledged boolean DEFAULT false NOT NULL,
    CONSTRAINT environment_vault_team_grants_document_id_check CHECK ((document_id ~ '^sha256:[0-9a-f]{64}$'::text)),
    CONSTRAINT environment_vault_team_grants_envelope_check CHECK ((octet_length(envelope) BETWEEN 1 AND 4816)),
    CONSTRAINT environment_vault_team_grants_recipient_sharing_public_check CHECK ((octet_length(recipient_sharing_public) = 1216)),
    CONSTRAINT environment_vault_team_grants_sender_writer_public_check CHECK ((octet_length(sender_writer_public) = 32)),
    CONSTRAINT environment_vault_team_grants_pkey PRIMARY KEY (team_id, account_id)
);

CREATE TABLE paperboat.environment_vault_team_members (
    team_id text NOT NULL,
    account_id text NOT NULL,
    grant_epoch bigint NOT NULL,
    CONSTRAINT environment_vault_team_members_grant_epoch_check CHECK ((grant_epoch BETWEEN 0 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_team_members_pkey PRIMARY KEY (team_id, account_id)
);

CREATE TABLE paperboat.environment_vault_teams (
    team_id text NOT NULL,
    key_epoch bigint NOT NULL,
    rotation_required boolean DEFAULT false NOT NULL,
    CONSTRAINT environment_vault_teams_key_epoch_check CHECK ((key_epoch BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT environment_vault_teams_pkey PRIMARY KEY (team_id)
);

-- Functions

CREATE FUNCTION paperboat.expire_environment_personal_rotation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 DELETE FROM environment_vault_personal_rotations WHERE account_id=NEW.account_id AND expected_vault_document_id<>NEW.document_id;
 RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.mark_environment_vault_account_configured() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  INSERT INTO paperboat.environment_vault_account_configurations(account_id, generation)
  VALUES (NEW.account_id, 1)
  ON CONFLICT (account_id) DO NOTHING;
  RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.publish_environment_host_key() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machines_audience(ARRAY[NEW.machine_id], 'inventory');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.team_env_permission(actor text, team text) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN workspace_policy_env_allowed(actor, team, 'env_write') THEN 'write'
             WHEN workspace_policy_env_allowed(actor, team, 'env_read') THEN 'read' ELSE '' END;
$$;

CREATE FUNCTION paperboat.workspace_policy_env_allowed(actor text, team text, wanted text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH p AS (SELECT id FROM workspace_policies WHERE team_id = team),
 actor_role AS (
  SELECT CASE WHEN t.owner_account = actor THEN 'owner' ELSE member.role END AS role
  FROM teams t JOIN team_members member USING (team_id)
  WHERE t.team_id = team AND member.account_id = actor AND member.active
 ), matching AS (
  SELECT r.deny FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id CROSS JOIN actor_role a
  WHERE r.action = wanted AND r.target_kind = 'env' AND r.target_id = team
   AND (r.subject_kind = 'all'
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = p.id AND g.group_name = r.subject_id AND g.account_id = actor)))
 )
 SELECT EXISTS(SELECT 1 FROM actor_role WHERE role = 'owner')
  OR (EXISTS(SELECT 1 FROM matching WHERE NOT deny) AND NOT EXISTS(SELECT 1 FROM matching WHERE deny));
$$;

-- Triggers

CREATE TRIGGER environment_password_vaults_mark_account_configured AFTER INSERT OR UPDATE ON paperboat.environment_password_vaults FOR EACH ROW EXECUTE FUNCTION paperboat.mark_environment_vault_account_configured();
CREATE TRIGGER environment_personal_rotation_expiry AFTER UPDATE OF document_id ON paperboat.environment_password_vaults FOR EACH ROW WHEN ((old.document_id IS DISTINCT FROM new.document_id)) EXECUTE FUNCTION paperboat.expire_environment_personal_rotation();
CREATE TRIGGER environment_vault_hosts_publish AFTER INSERT OR UPDATE ON paperboat.environment_vault_hosts FOR EACH ROW EXECUTE FUNCTION paperboat.publish_environment_host_key();

-- +goose StatementEnd
