-- Private network, relays and machine services.

-- +goose Up
-- +goose StatementBegin

SET LOCAL check_function_bodies = false; -- a function may name tables and functions that come later

-- Tables

CREATE SEQUENCE paperboat.peer_network_virtual_address_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    MAXVALUE 9007199254740991
    CACHE 1;

CREATE TABLE paperboat.access_ip_rules (
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    allow_cidrs text[] DEFAULT '{}'::text[] NOT NULL,
    deny_cidrs text[] DEFAULT '{}'::text[] NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT access_ip_rules_allow_cidrs_check CHECK ((cardinality(allow_cidrs) <= 256)),
    CONSTRAINT access_ip_rules_deny_cidrs_check CHECK ((cardinality(deny_cidrs) <= 256)),
    CONSTRAINT access_ip_rules_resource_id_check CHECK ((char_length(resource_id) BETWEEN 1 AND 128)),
    CONSTRAINT access_ip_rules_resource_kind_check CHECK ((resource_kind = ANY (ARRAY['tunnel'::text, 'preview'::text]))),
    CONSTRAINT access_ip_rules_pkey PRIMARY KEY (resource_kind, resource_id)
);

CREATE TABLE paperboat.ip_blocks (
    id text NOT NULL,
    seq bigint GENERATED ALWAYS AS IDENTITY,
    cidr cidr NOT NULL,
    reason text NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone,
    revoked_at timestamp with time zone,
    revoked_by text,
    CONSTRAINT ip_blocks_check CHECK (((revoked_at IS NULL) = (revoked_by IS NULL))),
    CONSTRAINT ip_blocks_reason_check CHECK ((length(reason) BETWEEN 1 AND 512)),
    CONSTRAINT ip_blocks_pkey PRIMARY KEY (id)
);
CREATE UNIQUE INDEX ip_blocks_cidr_running ON paperboat.ip_blocks USING btree (cidr) WHERE (revoked_at IS NULL);
CREATE UNIQUE INDEX ip_blocks_seq ON paperboat.ip_blocks USING btree (seq DESC);

CREATE TABLE paperboat.machine_exit_offers (
    machine_id text NOT NULL,
    team_id text,
    offered_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT machine_exit_offers_machine_id_team_id_key UNIQUE NULLS NOT DISTINCT (machine_id, team_id)
);
CREATE INDEX machine_exit_offers_team ON paperboat.machine_exit_offers USING btree (team_id);

CREATE TABLE paperboat.machine_lan_discoveries (
    machine_id text NOT NULL,
    requested_at timestamp with time zone NOT NULL,
    requested_by text NOT NULL,
    warm boolean DEFAULT false NOT NULL,
    state text NOT NULL,
    error text DEFAULT ''::text NOT NULL,
    finished_at timestamp with time zone,
    items jsonb DEFAULT '[]'::jsonb NOT NULL,
    CONSTRAINT machine_lan_discoveries_error_check CHECK ((length(error) <= 512)),
    CONSTRAINT machine_lan_discoveries_items_check CHECK (((jsonb_typeof(items) = 'array'::text) AND (jsonb_array_length(items) <= 1024))),
    CONSTRAINT machine_lan_discoveries_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'done'::text, 'failed'::text]))),
    CONSTRAINT machine_lan_discoveries_pkey PRIMARY KEY (machine_id)
);

CREATE TABLE paperboat.machine_lan_wakes (
    service_id text NOT NULL,
    machine_id text NOT NULL,
    requested_by text NOT NULL,
    requested_at timestamp with time zone DEFAULT now() NOT NULL,
    taken boolean DEFAULT false NOT NULL,
    answered boolean,
    error text DEFAULT ''::text NOT NULL,
    CONSTRAINT machine_lan_wakes_pkey PRIMARY KEY (service_id)
);
CREATE INDEX machine_lan_wakes_machine ON paperboat.machine_lan_wakes USING btree (machine_id);

CREATE TABLE paperboat.machine_node_latency (
    machine_id text NOT NULL,
    node_id text NOT NULL,
    role text NOT NULL,
    rtt_ms integer NOT NULL,
    measured_at timestamp with time zone NOT NULL,
    CONSTRAINT machine_node_latency_node_id_check CHECK ((length(node_id) BETWEEN 1 AND 128)),
    CONSTRAINT machine_node_latency_role_check CHECK ((role = ANY (ARRAY['edge'::text, 'relay'::text]))),
    CONSTRAINT machine_node_latency_rtt_ms_check CHECK ((rtt_ms BETWEEN 0 AND 10000)),
    CONSTRAINT machine_node_latency_pkey PRIMARY KEY (machine_id, node_id)
);

CREATE TABLE paperboat.machine_port_names (
    id text DEFAULT ('pn_'::text || replace((gen_random_uuid())::text, '-'::text, ''::text)) NOT NULL,
    scope text NOT NULL,
    name text NOT NULL,
    port integer,
    machine_id text,
    owner_account_id text,
    owner_team_id text,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    kind text DEFAULT 'port'::text NOT NULL,
    target text,
    ports text,
    address inet,
    mac macaddr,
    ports_check_requested_at timestamp with time zone,
    device_id text,
    network_id text,
    gone_at timestamp with time zone,
    ports_kept text,
    ports_removed text,
    ports_missed jsonb,
    ports_more boolean DEFAULT false NOT NULL,
    ports_full_at timestamp with time zone,
    ports_full_requested_at timestamp with time zone,
    network text,
    elsewhere boolean DEFAULT false NOT NULL,
    CONSTRAINT machine_port_names_address_check CHECK ((((kind = 'host'::text) = (address IS NOT NULL)) AND ((address IS NULL) OR ((address << '127.100.128.0/17'::inet) AND (address <> ALL (ARRAY['127.100.128.0'::inet, '127.100.255.255'::inet])))))),
    CONSTRAINT machine_port_names_check2 CHECK (((scope = 'all_machines'::text) = (machine_id IS NULL))),
    CONSTRAINT machine_port_names_kind_check CHECK ((kind = ANY (ARRAY['port'::text, 'host'::text, 'subnet'::text, 'host_port'::text]))),
    CONSTRAINT machine_port_names_kind_fields_check CHECK ((((kind = ANY (ARRAY['port'::text, 'host_port'::text])) = (port IS NOT NULL)) AND ((kind = 'port'::text) = (target IS NULL)) AND ((kind = ANY (ARRAY['host'::text, 'subnet'::text])) OR (ports IS NULL)) AND ((kind = 'host'::text) OR (ports_check_requested_at IS NULL)) AND (num_nonnulls(device_id, network_id) =
CASE
    WHEN (kind = 'host_port'::text) THEN 1
    ELSE 0
END))),
    CONSTRAINT machine_port_names_kind_scope_check CHECK (((kind = 'port'::text) OR (scope = 'machine'::text) OR ((kind = ANY (ARRAY['host'::text, 'host_port'::text])) AND (scope = 'top_level'::text)))),
    CONSTRAINT machine_port_names_mac_check CHECK (((mac IS NULL) OR (kind = 'host'::text))),
    CONSTRAINT machine_port_names_name_check CHECK (((name ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$'::text) AND (name !~ '^[0-9]+$'::text))),
    CONSTRAINT machine_port_names_owner_check CHECK ((num_nonnulls(owner_account_id, owner_team_id) = 1)),
    CONSTRAINT machine_port_names_port_check CHECK ((port BETWEEN 1 AND 65535)),
    CONSTRAINT machine_port_names_ports_check CHECK (((ports IS NULL) OR ((ports ~ '^[0-9]+(-[0-9]+)?(/udp)?(,[0-9]+(-[0-9]+)?(/udp)?)*$'::text) AND (length(ports) <= 1024)))),
    CONSTRAINT machine_port_names_scope_check CHECK ((scope = ANY (ARRAY['machine'::text, 'all_machines'::text, 'top_level'::text]))),
    CONSTRAINT machine_port_names_target_check CHECK (((target IS NULL) OR (length(target) BETWEEN 1 AND 253))),
    CONSTRAINT machine_port_names_pkey PRIMARY KEY (id)
);
CREATE UNIQUE INDEX machine_port_names_workspace ON paperboat.machine_port_names USING btree (scope, COALESCE(owner_team_id, owner_account_id), name) WHERE (scope <> 'machine'::text);
CREATE INDEX machine_port_names_target ON paperboat.machine_port_names USING btree (machine_id) WHERE (machine_id IS NOT NULL);
CREATE INDEX machine_port_names_device ON paperboat.machine_port_names USING btree (device_id) WHERE (device_id IS NOT NULL);
CREATE INDEX machine_port_names_network ON paperboat.machine_port_names USING btree (network_id) WHERE (network_id IS NOT NULL);
CREATE UNIQUE INDEX machine_port_names_own ON paperboat.machine_port_names USING btree (machine_id, COALESCE(owner_team_id, owner_account_id), COALESCE(device_id, ''::text), name) WHERE (machine_id IS NOT NULL);

CREATE TABLE paperboat.machine_relay_silence (
    machine_id text NOT NULL,
    since timestamp with time zone NOT NULL,
    reported_at timestamp with time zone NOT NULL,
    CONSTRAINT machine_relay_silence_pkey PRIMARY KEY (machine_id)
);

CREATE TABLE paperboat.machine_service_discovery_policies (
    machine_id text NOT NULL,
    generation bigint NOT NULL,
    automatic_discovery_enabled boolean NOT NULL,
    explicit_ports jsonb NOT NULL,
    CONSTRAINT machine_service_discovery_policies_explicit_ports_check CHECK (((jsonb_typeof(explicit_ports) = 'array'::text) AND (jsonb_array_length(explicit_ports) <= 64))),
    CONSTRAINT machine_service_discovery_policies_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT machine_service_discovery_policies_pkey PRIMARY KEY (machine_id)
);

CREATE TABLE paperboat.machine_service_former_targets (
    service_id text NOT NULL,
    machine_id text NOT NULL,
    kind text NOT NULL,
    target text NOT NULL,
    port integer,
    mac macaddr NOT NULL,
    CONSTRAINT machine_service_former_targets_pkey PRIMARY KEY (service_id, target)
);
CREATE INDEX machine_service_former_targets_machine ON paperboat.machine_service_former_targets USING btree (machine_id);

CREATE TABLE paperboat.machine_service_snapshots (
    machine_id text NOT NULL,
    installation_generation bigint NOT NULL,
    boot_id text NOT NULL,
    started_at timestamp with time zone NOT NULL,
    generation bigint NOT NULL,
    services jsonb NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    udp_services jsonb DEFAULT '[]'::jsonb NOT NULL,
    CONSTRAINT machine_service_snapshots_boot_id_check CHECK ((length(boot_id) BETWEEN 16 AND 64)),
    CONSTRAINT machine_service_snapshots_generation_check CHECK ((generation BETWEEN 1 AND '9007199254740991'::bigint)),
    CONSTRAINT machine_service_snapshots_installation_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT machine_service_snapshots_services_check CHECK (((jsonb_typeof(services) = 'array'::text) AND (jsonb_array_length(services) <= 64))),
    CONSTRAINT machine_service_snapshots_pkey PRIMARY KEY (machine_id)
)
WITH (autovacuum_analyze_threshold='5000', autovacuum_analyze_scale_factor='1', autovacuum_vacuum_threshold='2000');

CREATE TABLE paperboat.machine_subnet_hosts (
    service_id text NOT NULL,
    ip inet NOT NULL,
    address inet NOT NULL,
    ports text,
    ports_check_requested_at timestamp with time zone,
    name text DEFAULT ''::text NOT NULL,
    last_seen timestamp with time zone DEFAULT now() NOT NULL,
    mac macaddr,
    gone_at timestamp with time zone,
    first_seen timestamp with time zone DEFAULT now() NOT NULL,
    ports_missed jsonb,
    ports_more boolean DEFAULT false NOT NULL,
    ports_full_at timestamp with time zone,
    ports_full_requested_at timestamp with time zone,
    label text DEFAULT 'Network device'::text NOT NULL,
    CONSTRAINT machine_subnet_hosts_address_check CHECK (((address << '127.100.128.0/17'::inet) AND (address <> ALL (ARRAY['127.100.128.0'::inet, '127.100.255.255'::inet])))),
    CONSTRAINT machine_subnet_hosts_ip_check CHECK ((masklen(ip) =
CASE family(ip)
    WHEN 4 THEN 32
    ELSE 128
END)),
    CONSTRAINT machine_subnet_hosts_name_check CHECK ((length(name) <= 253)),
    CONSTRAINT machine_subnet_hosts_ports_check CHECK (((ports IS NULL) OR ((ports ~ '^[0-9]+(-[0-9]+)?(/udp)?(,[0-9]+(-[0-9]+)?(/udp)?)*$'::text) AND (length(ports) <= 1024)))),
    CONSTRAINT machine_subnet_hosts_pkey PRIMARY KEY (service_id, ip)
);

CREATE TABLE paperboat.native_usage_authorities (
    access_session_id text NOT NULL,
    machine_id text NOT NULL,
    installation_generation bigint NOT NULL,
    workspace_id text NOT NULL,
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    resource_name text NOT NULL,
    resource_route_id text DEFAULT ''::text NOT NULL,
    machine_name text NOT NULL,
    capabilities text[] NOT NULL,
    edge_node_id text DEFAULT ''::text NOT NULL,
    admitted_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    retain_until timestamp with time zone NOT NULL,
    actor_account_id text,
    attached_until timestamp with time zone,
    guest_label text,
    CONSTRAINT native_usage_authorities_actor_account_id_check CHECK (((actor_account_id IS NULL) OR (length(actor_account_id) BETWEEN 1 AND 256))),
    CONSTRAINT native_usage_authorities_pkey PRIMARY KEY (access_session_id)
);
CREATE INDEX native_usage_authorities_retention ON paperboat.native_usage_authorities USING btree (retain_until);
CREATE INDEX native_usage_authorities_workspace_kind ON paperboat.native_usage_authorities USING btree (workspace_id, resource_kind, resource_id);

CREATE TABLE paperboat.native_usage_reporting_status (
    machine_id text NOT NULL,
    installation_generation bigint NOT NULL,
    workspace_id text NOT NULL,
    last_seen timestamp with time zone NOT NULL,
    unrecorded_bytes bigint NOT NULL,
    expired_bytes bigint NOT NULL,
    recording_incomplete boolean DEFAULT false NOT NULL,
    rejected_reports bigint DEFAULT 0 NOT NULL,
    CONSTRAINT native_usage_reporting_status_expired_bytes_check CHECK ((expired_bytes >= 0)),
    CONSTRAINT native_usage_reporting_status_rejected_reports_check CHECK ((rejected_reports >= 0)),
    CONSTRAINT native_usage_reporting_status_unrecorded_bytes_check CHECK ((unrecorded_bytes >= 0)),
    CONSTRAINT native_usage_reporting_status_pkey PRIMARY KEY (machine_id)
);

CREATE TABLE paperboat.peer_endpoint_certificate_operations (
    operation_id text NOT NULL,
    user_id text NOT NULL,
    request_hash bytea NOT NULL,
    certificate_fingerprint bytea NOT NULL,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT peer_endpoint_certificate_operations_operation_id_check CHECK ((operation_id ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{15,255}$'::text)),
    CONSTRAINT peer_endpoint_certificate_operations_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT peer_endpoint_certificate_ope_user_id_certificate_fingerpri_key UNIQUE (user_id, certificate_fingerprint)
);
ALTER TABLE paperboat.peer_endpoint_certificate_operations
    ADD CONSTRAINT peer_endpoint_certificate_operations_pkey PRIMARY KEY (operation_id);
CREATE INDEX peer_endpoint_certificate_operations_certificate ON paperboat.peer_endpoint_certificate_operations USING btree (certificate_fingerprint);

CREATE TABLE paperboat.peer_endpoint_certificate_revocations (
    operation_id text NOT NULL,
    user_id text NOT NULL,
    certificate_fingerprint bytea NOT NULL,
    serial bigint NOT NULL,
    reason text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT peer_endpoint_certificate_revocations_operation_id_check CHECK ((operation_id ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{15,255}$'::text)),
    CONSTRAINT peer_endpoint_certificate_revocations_reason_check CHECK ((reason = ANY (ARRAY['endpoint_removed'::text, 'machine_removed'::text, 'account_revoked'::text, 'key_compromise'::text]))),
    CONSTRAINT peer_endpoint_certificate_revocations_serial_check CHECK ((serial > 0)),
    CONSTRAINT peer_endpoint_certificate_rev_user_id_certificate_fingerpri_key UNIQUE (user_id, certificate_fingerprint)
);
ALTER TABLE paperboat.peer_endpoint_certificate_revocations
    ADD CONSTRAINT peer_endpoint_certificate_revocations_pkey PRIMARY KEY (operation_id);
CREATE INDEX peer_endpoint_certificate_revocations_certificate ON paperboat.peer_endpoint_certificate_revocations USING btree (certificate_fingerprint);

CREATE TABLE paperboat.peer_endpoint_certificates (
    fingerprint bytea NOT NULL,
    user_id text NOT NULL,
    endpoint_id text NOT NULL,
    role text NOT NULL,
    generation bigint NOT NULL,
    serial bigint NOT NULL,
    certificate bytea NOT NULL,
    quic_public_key bytea NOT NULL,
    issued_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone,
    revocation_reason text,
    key_id text NOT NULL,
    signer_public_key bytea NOT NULL,
    CONSTRAINT peer_endpoint_certificates_certificate_check CHECK ((octet_length(certificate) BETWEEN 140 AND 394)),
    CONSTRAINT peer_endpoint_certificates_check CHECK ((expires_at > issued_at)),
    CONSTRAINT peer_endpoint_certificates_check1 CHECK (((revoked_at IS NULL) = (revocation_reason IS NULL))),
    CONSTRAINT peer_endpoint_certificates_check2 CHECK (((revoked_at IS NULL) OR (revoked_at >= created_at))),
    CONSTRAINT peer_endpoint_certificates_endpoint_id_check CHECK ((endpoint_id ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$'::text)),
    CONSTRAINT peer_endpoint_certificates_fingerprint_check CHECK ((octet_length(fingerprint) = 32)),
    CONSTRAINT peer_endpoint_certificates_generation_check CHECK ((generation > 0)),
    CONSTRAINT peer_endpoint_certificates_quic_public_key_check CHECK ((octet_length(quic_public_key) = 32)),
    CONSTRAINT peer_endpoint_certificates_revocation_reason_check CHECK (((revocation_reason IS NULL) OR (revocation_reason = ANY (ARRAY['endpoint_replaced'::text, 'endpoint_removed'::text, 'machine_removed'::text, 'account_revoked'::text, 'key_compromise'::text, 'certificate_superseded'::text])))),
    CONSTRAINT peer_endpoint_certificates_role_check CHECK ((role = ANY (ARRAY['cli'::text, 'machine'::text]))),
    CONSTRAINT peer_endpoint_certificates_serial_check CHECK ((serial > 0)),
    CONSTRAINT peer_endpoint_certificates_signer_public_key_check CHECK ((octet_length(signer_public_key) = 32)),
    CONSTRAINT peer_endpoint_certificates_pkey PRIMARY KEY (fingerprint),
    CONSTRAINT peer_endpoint_certificates_user_id_endpoint_id_generation_s_key UNIQUE (user_id, endpoint_id, generation, serial)
);
CREATE UNIQUE INDEX peer_endpoint_certificates_active_generation_idx ON paperboat.peer_endpoint_certificates USING btree (user_id, endpoint_id, generation) WHERE (revoked_at IS NULL);
CREATE INDEX peer_endpoint_certificates_expiry_idx ON paperboat.peer_endpoint_certificates USING btree (expires_at) WHERE (revoked_at IS NULL);
CREATE INDEX peer_endpoint_certificates_key_idx ON paperboat.peer_endpoint_certificates USING btree (key_id);
CREATE INDEX peer_endpoint_certificates_expired ON paperboat.peer_endpoint_certificates USING btree (expires_at);

CREATE TABLE paperboat.peer_endpoint_enrollment_requests (
    id text NOT NULL,
    operation_key text NOT NULL,
    request_hash bytea NOT NULL,
    user_id text NOT NULL,
    endpoint_id text NOT NULL,
    generation bigint NOT NULL,
    role text DEFAULT 'machine'::text NOT NULL,
    quic_public_key bytea NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    certificate_fingerprint bytea,
    created_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    fulfilled_at timestamp with time zone,
    CONSTRAINT peer_endpoint_enrollment_requests_check CHECK ((expires_at > created_at)),
    CONSTRAINT peer_endpoint_enrollment_requests_check1 CHECK (((state = 'fulfilled'::text) = ((certificate_fingerprint IS NOT NULL) AND (fulfilled_at IS NOT NULL)))),
    CONSTRAINT peer_endpoint_enrollment_requests_generation_check CHECK ((generation > 0)),
    CONSTRAINT peer_endpoint_enrollment_requests_id_check CHECK ((id ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$'::text)),
    CONSTRAINT peer_endpoint_enrollment_requests_operation_key_check CHECK ((length(operation_key) BETWEEN 8 AND 128)),
    CONSTRAINT peer_endpoint_enrollment_requests_quic_public_key_check CHECK ((octet_length(quic_public_key) = 32)),
    CONSTRAINT peer_endpoint_enrollment_requests_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT peer_endpoint_enrollment_requests_role_check CHECK ((role = ANY (ARRAY['machine'::text, 'cli'::text]))),
    CONSTRAINT peer_endpoint_enrollment_requests_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'fulfilled'::text, 'expired'::text, 'revoked'::text]))),
    CONSTRAINT peer_endpoint_enrollment_requests_operation_key_key UNIQUE (operation_key)
);
ALTER TABLE paperboat.peer_endpoint_enrollment_requests
    ADD CONSTRAINT peer_endpoint_enrollment_requests_pkey PRIMARY KEY (id);
CREATE INDEX peer_endpoint_enrollment_requests_pending_expiry_idx ON paperboat.peer_endpoint_enrollment_requests USING btree (expires_at) WHERE (state = 'pending'::text);
CREATE UNIQUE INDEX peer_endpoint_enrollment_requests_pending_identity_idx ON paperboat.peer_endpoint_enrollment_requests USING btree (user_id, endpoint_id, generation) WHERE (state = 'pending'::text);

CREATE TABLE paperboat.peer_mesh_accounts (
    account_id text NOT NULL,
    mesh_seq bigint DEFAULT 0 NOT NULL,
    pruned_seq bigint DEFAULT 0 NOT NULL,
    built_signal bigint DEFAULT 0 NOT NULL,
    built_at timestamp with time zone,
    valid_until timestamp with time zone,
    CONSTRAINT peer_mesh_accounts_mesh_seq_check CHECK ((mesh_seq >= 0)),
    CONSTRAINT peer_mesh_accounts_pruned_seq_check CHECK ((pruned_seq >= 0)),
    CONSTRAINT peer_mesh_accounts_pkey PRIMARY KEY (account_id)
);

CREATE TABLE paperboat.peer_mesh_log (
    account_id text NOT NULL,
    mesh_seq bigint NOT NULL,
    endpoint_id text NOT NULL,
    op text NOT NULL,
    entry jsonb,
    recorded_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT peer_mesh_log_check CHECK (((op = 'remove'::text) = (entry IS NULL))),
    CONSTRAINT peer_mesh_log_mesh_seq_check CHECK ((mesh_seq > 0)),
    CONSTRAINT peer_mesh_log_op_check CHECK ((op = ANY (ARRAY['add'::text, 'update'::text, 'remove'::text]))),
    CONSTRAINT peer_mesh_log_pkey PRIMARY KEY (account_id, mesh_seq)
);
CREATE INDEX peer_mesh_log_endpoint ON paperboat.peer_mesh_log USING btree (account_id, endpoint_id, mesh_seq);
CREATE INDEX peer_mesh_log_recorded ON paperboat.peer_mesh_log USING btree (recorded_at);

CREATE TABLE paperboat.peer_network_identities (
    user_id text NOT NULL,
    endpoint_id text NOT NULL,
    role text NOT NULL,
    machine_id text,
    endpoint_generation bigint NOT NULL,
    machine_generation bigint NOT NULL,
    key_generation bigint NOT NULL,
    wireguard_public_key bytea NOT NULL,
    quic_certificate_fingerprint bytea NOT NULL,
    virtual_address inet NOT NULL,
    config_generation bigint DEFAULT 0 NOT NULL,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone NOT NULL,
    disco_public_key bytea,
    relay_revocation_generation bigint DEFAULT 0 NOT NULL,
    endpoints text[],
    published_endpoints text[],
    endpoints_published_at timestamp with time zone,
    endpoints_due_at timestamp with time zone,
    home_relay text,
    relay_teams text[] DEFAULT '{}'::text[] NOT NULL,
    CONSTRAINT peer_network_identities_check CHECK ((((role = 'cli'::text) AND (machine_id IS NULL) AND (machine_generation = 0)) OR ((role = 'machine'::text) AND (machine_id = endpoint_id) AND (machine_generation > 0)))),
    CONSTRAINT peer_network_identities_config_generation_check CHECK ((config_generation >= 0)),
    CONSTRAINT peer_network_identities_disco_public_key_check CHECK (((disco_public_key IS NULL) OR (octet_length(disco_public_key) = 32))),
    CONSTRAINT peer_network_identities_endpoint_generation_check CHECK ((endpoint_generation > 0)),
    CONSTRAINT peer_network_identities_endpoints_check CHECK (((endpoints IS NULL) OR (cardinality(endpoints) <= 8))),
    CONSTRAINT peer_network_identities_key_generation_check CHECK ((key_generation > 0)),
    CONSTRAINT peer_network_identities_machine_generation_check CHECK ((machine_generation >= 0)),
    CONSTRAINT peer_network_identities_published_endpoints_check CHECK (((published_endpoints IS NULL) OR (cardinality(published_endpoints) <= 8))),
    CONSTRAINT peer_network_identities_relay_revocation_generation_check CHECK ((relay_revocation_generation >= 0)),
    CONSTRAINT peer_network_identities_role_check CHECK ((role = ANY (ARRAY['cli'::text, 'machine'::text]))),
    CONSTRAINT peer_network_identities_wireguard_public_key_check CHECK ((octet_length(wireguard_public_key) = 32)),
    CONSTRAINT peer_network_identities_pkey PRIMARY KEY (user_id, endpoint_id),
    CONSTRAINT peer_network_identities_virtual_address_key UNIQUE (virtual_address),
    CONSTRAINT peer_network_identities_wireguard_public_key_key UNIQUE (wireguard_public_key)
)
WITH (autovacuum_analyze_threshold='5000', autovacuum_analyze_scale_factor='1', autovacuum_vacuum_threshold='2000');
CREATE INDEX peer_network_identity_active_endpoint_idx ON paperboat.peer_network_identities USING btree (endpoint_id) WHERE (revoked_at IS NULL);
CREATE UNIQUE INDEX peer_network_identity_disco_public_key ON paperboat.peer_network_identities USING btree (disco_public_key) WHERE (disco_public_key IS NOT NULL);
CREATE INDEX peer_network_identities_user_relay_generation ON paperboat.peer_network_identities USING btree (user_id) INCLUDE (relay_revocation_generation);
CREATE INDEX peer_network_identities_endpoints_due ON paperboat.peer_network_identities USING btree (endpoints_due_at) WHERE (endpoints_due_at IS NOT NULL);
CREATE INDEX peer_network_identities_active_machine ON paperboat.peer_network_identities USING btree (machine_id) WHERE (revoked_at IS NULL);

CREATE TABLE paperboat.peer_network_registration_operations (
    operation_id text NOT NULL,
    user_id text NOT NULL,
    endpoint_id text NOT NULL,
    request_hash bytea NOT NULL,
    key_generation bigint NOT NULL,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT peer_network_registration_operations_key_generation_check CHECK ((key_generation > 0)),
    CONSTRAINT peer_network_registration_operations_operation_id_check CHECK ((length(operation_id) BETWEEN 8 AND 128)),
    CONSTRAINT peer_network_registration_operations_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT peer_network_registration_operations_pkey PRIMARY KEY (operation_id)
);

CREATE TABLE paperboat.private_access_idempotency (
    account_id text NOT NULL,
    session_id text NOT NULL,
    idempotency_key text NOT NULL,
    fingerprint text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT private_access_idempotency_account_id_check CHECK ((octet_length(account_id) BETWEEN 1 AND 256)),
    CONSTRAINT private_access_idempotency_fingerprint_check CHECK ((octet_length(fingerprint) BETWEEN 1 AND 128)),
    CONSTRAINT private_access_idempotency_idempotency_key_check CHECK ((octet_length(idempotency_key) BETWEEN 1 AND 256)),
    CONSTRAINT private_access_idempotency_session_id_check CHECK ((octet_length(session_id) BETWEEN 1 AND 256)),
    CONSTRAINT private_access_idempotency_pkey PRIMARY KEY (account_id, session_id, idempotency_key)
);
CREATE INDEX private_access_idempotency_expires ON paperboat.private_access_idempotency USING btree (expires_at);

CREATE UNLOGGED TABLE paperboat.proof_nonces (
    signer text NOT NULL,
    nonce text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT proof_nonces_pkey PRIMARY KEY (signer, nonce)
);
CREATE INDEX proof_nonces_expires ON paperboat.proof_nonces USING btree (expires_at);

CREATE UNLOGGED TABLE paperboat.proof_nonces_since (
    only_row boolean NOT NULL,
    since timestamp with time zone,
    CONSTRAINT proof_nonces_since_pkey PRIMARY KEY (only_row)
);

CREATE TABLE paperboat.relay_pool_handovers (
    node_id text NOT NULL,
    account_id text NOT NULL,
    close_at timestamp with time zone NOT NULL,
    CONSTRAINT relay_pool_handovers_pkey PRIMARY KEY (node_id, account_id)
);

CREATE TABLE paperboat.relay_subject_sets (
    node_id text NOT NULL,
    process_epoch text NOT NULL,
    node_generation bigint NOT NULL,
    digest text NOT NULL,
    subjects jsonb NOT NULL,
    stored_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT relay_subject_sets_digest_check CHECK ((digest ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT relay_subject_sets_node_generation_check CHECK ((node_generation > 0)),
    CONSTRAINT relay_subject_sets_subjects_check CHECK ((jsonb_typeof(subjects) = 'array'::text)),
    CONSTRAINT relay_subject_sets_pkey PRIMARY KEY (node_id, process_epoch, node_generation)
);

CREATE TABLE paperboat.service_address_counters (
    workspace text NOT NULL,
    last integer NOT NULL,
    CONSTRAINT service_address_counters_last_check CHECK ((last BETWEEN 0 AND 32766)),
    CONSTRAINT service_address_counters_pkey PRIMARY KEY (workspace)
);

-- Functions

CREATE FUNCTION paperboat.add_subnet_hosts(service text, hosts jsonb, max_hosts integer, evict boolean) RETURNS integer
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 machine text;
 team text;
 account text;
 range_ inet;
 own_network text;
 fresh jsonb;
 room integer;
 addresses inet[];
BEGIN
 SELECT p.machine_id, p.target::inet, p.network, p.owner_team_id, p.owner_account_id INTO machine, range_, own_network, team, account FROM machine_port_names p WHERE p.id = service AND p.kind = 'subnet' FOR NO KEY UPDATE;
 IF machine IS NULL THEN RETURN 0; END IF;
 UPDATE machine_subnet_hosts h SET last_seen = now(), name = coalesce(nullif(i ->> 'name', ''), h.name)
  FROM jsonb_array_elements(hosts) i WHERE h.service_id = service AND h.ip = (i ->> 'ip')::inet;
 SELECT CASE WHEN evict THEN max_hosts ELSE max_hosts - count(*) END INTO room FROM machine_subnet_hosts h WHERE h.service_id = service;
 SELECT coalesce(jsonb_agg(x.i), '[]'::jsonb) INTO fresh FROM (SELECT DISTINCT ON ((i ->> 'ip')::inet) i FROM jsonb_array_elements(hosts) i
  WHERE (i ->> 'ip')::inet <<= range_
   AND NOT EXISTS (SELECT 1 FROM machine_subnet_hosts h WHERE h.service_id = service AND h.ip = (i ->> 'ip')::inet)
   AND NOT EXISTS (SELECT 1 FROM machine_port_names p WHERE p.machine_id = machine AND coalesce(p.owner_team_id, p.owner_account_id) = coalesce(team, account) AND p.kind = 'host' AND p.target = i ->> 'ip'
    AND coalesce(p.network = own_network, true))
  ORDER BY (i ->> 'ip')::inet LIMIT greatest(room, 0)) x;
 addresses := ARRAY(SELECT a.address FROM take_service_addresses(team, account, jsonb_array_length(fresh)) a ORDER BY a.n);
 IF cardinality(addresses) = 0 THEN RETURN 0; END IF;
 DELETE FROM machine_subnet_hosts h WHERE h.service_id = service AND h.ip IN (SELECT o.ip FROM machine_subnet_hosts o WHERE o.service_id = service
  ORDER BY o.last_seen DESC, o.ip OFFSET max_hosts - cardinality(addresses));
 INSERT INTO machine_subnet_hosts(service_id, ip, address, ports, name, ports_check_requested_at)
  SELECT service, (f.i ->> 'ip')::inet, addresses[f.n], nullif(f.i ->> 'ports', ''), coalesce(f.i ->> 'name', ''), now()
  FROM jsonb_array_elements(fresh) WITH ORDINALITY f(i, n) WHERE f.n <= cardinality(addresses);
 RETURN cardinality(addresses);
END $$;

CREATE FUNCTION paperboat.advance_peer_network_for_access_session() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 UPDATE peer_network_identities n SET
  relay_revocation_generation=CASE WHEN TG_OP='INSERT' THEN relay_revocation_generation ELSE config_generation+1 END,
  config_generation=config_generation+1,updated_at=now()
 WHERE (n.user_id=NEW.user_id AND n.endpoint_id=NEW.cli_client_session_id)
 OR (n.endpoint_id=NEW.user_machine_id AND n.user_id=(SELECT user_id FROM user_machines WHERE id=NEW.user_machine_id));
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.advance_peer_network_for_certificates() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
  users text[];
  ids text[];
BEGIN
  SELECT array_agg(c.user_id), array_agg(c.endpoint_id) INTO users, ids FROM (
    SELECT fingerprint, user_id, endpoint_id, revoked_at, expires_at FROM new_rows
    EXCEPT SELECT fingerprint, user_id, endpoint_id, revoked_at, expires_at FROM old_rows) c;
  IF ids IS NOT NULL THEN
    PERFORM paperboat.advance_peer_network_identities(users, ids, true);
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.advance_peer_network_for_identities() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
  users text[];
  ids text[];
  machines text[];
BEGIN
  SELECT array_agg(c.user_id), array_agg(c.endpoint_id), array_agg(c.machine_id) FILTER (WHERE c.machine_id IS NOT NULL)
  INTO users, ids, machines FROM (
    SELECT user_id, endpoint_id, machine_id, wireguard_public_key, disco_public_key, key_generation, quic_certificate_fingerprint, virtual_address, revoked_at FROM new_rows
    EXCEPT SELECT user_id, endpoint_id, machine_id, wireguard_public_key, disco_public_key, key_generation, quic_certificate_fingerprint, virtual_address, revoked_at FROM old_rows) c;
  IF ids IS NULL THEN RETURN NULL; END IF;
  PERFORM paperboat.advance_peer_network_identities(users, ids, false);
  PERFORM paperboat.publish_machines_audience(machines, 'peer_network');
  PERFORM paperboat.publish_account_topic(ARRAY(SELECT DISTINCT user_id FROM new_rows WHERE machine_id IS NULL AND endpoint_id = ANY (ids)), 'peer_network');
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.advance_peer_network_identities(users text[], ids text[], fence boolean) RETURNS void
    LANGUAGE plpgsql
    SET enable_seqscan TO 'off'
    SET plan_cache_mode TO 'force_custom_plan'
    AS $$
DECLARE
  target_users text[];
  target_ids text[];
  own boolean[];
BEGIN
  SELECT array_agg(t.u), array_agg(t.i), array_agg(t.own) INTO target_users, target_ids, own FROM (
    SELECT p.u, p.i, bool_or(p.own) AS own FROM (
      SELECT c.u, c.i, true AS own FROM unnest(users, ids) c(u, i) WHERE fence
      UNION ALL
      SELECT a.user_id, a.user_machine_id, false FROM unnest(users, ids) c(u, i)
        JOIN paperboat.user_machine_access_sessions a ON a.user_id = c.u AND a.cli_client_session_id = c.i
      UNION ALL
      SELECT a.user_id, a.cli_client_session_id, false FROM unnest(users, ids) c(u, i)
        JOIN paperboat.user_machine_access_sessions a ON a.user_id = c.u AND a.user_machine_id = c.i) p
    GROUP BY p.u, p.i) t;
  IF target_ids IS NULL THEN RETURN; END IF;
  WITH locked AS (
    SELECT n.user_id, n.endpoint_id, t.own FROM unnest(target_users, target_ids, own) t(u, i, own)
      JOIN paperboat.peer_network_identities n ON n.user_id = t.u AND n.endpoint_id = t.i
      ORDER BY n.user_id, n.endpoint_id FOR NO KEY UPDATE OF n)
  UPDATE paperboat.peer_network_identities n
  SET relay_revocation_generation = CASE WHEN l.own THEN n.config_generation + 1 ELSE n.relay_revocation_generation END,
      config_generation = n.config_generation + 1, updated_at = now()
  FROM locked l WHERE n.user_id = l.user_id AND n.endpoint_id = l.endpoint_id;
END $$;

CREATE FUNCTION paperboat.api_token_scope_allows_service(token text, service text, port integer, lan_address text DEFAULT NULL::text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM api_tokens t
  WHERE t.id = token AND t.revoked_at IS NULL AND t.expires_at > now()
   AND (t.scope IS NULL OR EXISTS (
    SELECT 1 FROM api_token_scope_rules r JOIN machine_port_names n ON n.id = service AND n.owner_team_id IS NOT DISTINCT FROM t.team_id AND coalesce(n.owner_account_id, t.account_id) = t.account_id
    WHERE r.token_id = t.id AND r.action = 'private_access'
     AND (api_token_scope_allows_service.port IS NULL OR r.ports @> api_token_scope_allows_service.port)
     AND ((r.target_kind = 'service' AND r.target_id = n.id
       AND (lan_address IS NULL OR r.service_range IS NULL OR lan_address::inet <<= r.service_range::inet)) OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id)
       OR r.target_kind = 'all_services'))));
$$;

CREATE FUNCTION paperboat.ensure_machine_address_leases(account text, machine_ids text[]) RETURNS TABLE(leased_machine text, leased_slot integer)
    LANGUAGE plpgsql
    AS $$
DECLARE
 missing text[];
 free integer[];
BEGIN
 PERFORM pg_advisory_xact_lock(hashtextextended('machine_address:' || account, 0));
 missing := ARRAY(SELECT m.id FROM paperboat.user_machines m WHERE m.id = ANY (machine_ids)
   AND NOT EXISTS (SELECT 1 FROM paperboat.control_sync_leases l WHERE l.account_id = account AND l.machine_id = m.id) ORDER BY m.id);
 IF cardinality(missing) > 0 THEN
  -- The lowest free slots lie below the highest one in use plus what is needed (two numbers per 256 are never
  -- leased); scanning the whole block for every pairing cost 24 ms under the account's lock.
  free := ARRAY(SELECT s FROM generate_series(257, least(32766, (SELECT coalesce(max(l.address_slot), 256) FROM paperboat.control_sync_leases l
      WHERE l.account_id = account) + 2 * cardinality(missing) + 4)) s WHERE s % 256 BETWEEN 1 AND 254
    AND NOT EXISTS (SELECT 1 FROM paperboat.control_sync_leases l WHERE l.account_id = account AND l.address_slot = s)
    ORDER BY s LIMIT cardinality(missing));
  IF cardinality(free) < cardinality(missing) THEN
   RAISE EXCEPTION 'machine address pool of the account is exhausted' USING ERRCODE = '54000';
  END IF;
  INSERT INTO paperboat.control_sync_leases(account_id, machine_id, address_slot)
   SELECT account, missing[i], free[i] FROM generate_subscripts(missing, 1) i;
 END IF;
 RETURN QUERY SELECT l.machine_id, l.address_slot FROM paperboat.control_sync_leases l
  WHERE l.account_id = account AND l.machine_id = ANY (machine_ids);
END $$;

CREATE FUNCTION paperboat.fence_peer_network_local_identity() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF ROW(NEW.wireguard_public_key,NEW.disco_public_key,NEW.quic_certificate_fingerprint,NEW.key_generation,NEW.revoked_at,NEW.endpoint_generation,NEW.machine_generation)
 IS DISTINCT FROM ROW(OLD.wireguard_public_key,OLD.disco_public_key,OLD.quic_certificate_fingerprint,OLD.key_generation,OLD.revoked_at,OLD.endpoint_generation,OLD.machine_generation) THEN
  NEW.config_generation := GREATEST(NEW.config_generation, OLD.config_generation + 1);
  NEW.relay_revocation_generation := NEW.config_generation;
 END IF;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.keep_service_name() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 space text := coalesce('team:' || NEW.owner_team_id, NEW.owner_account_id);
BEGIN
 IF TG_OP = 'UPDATE' THEN
  IF NEW.name = OLD.name AND NEW.scope = OLD.scope AND NEW.owner_team_id IS NOT DISTINCT FROM OLD.owner_team_id
   AND NEW.owner_account_id IS NOT DISTINCT FROM OLD.owner_account_id THEN RETURN NULL; END IF;
  DELETE FROM workspace_names WHERE service_id = NEW.id;
 END IF;
 IF NEW.scope <> 'top_level' THEN RETURN NULL; END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended(space, 0));
 INSERT INTO workspace_names(workspace, name, service_id) VALUES (space, NEW.name, NEW.id) ON CONFLICT DO NOTHING;
 IF NOT FOUND THEN
  RAISE EXCEPTION 'this name is already used in the workspace' USING ERRCODE = '23505', CONSTRAINT = 'workspace_names_service';
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.lan_reached(target text) RETURNS inet
    LANGUAGE sql IMMUTABLE
    AS $$
 SELECT CASE WHEN strpos(target, '/') > 0 OR b.start IS NULL THEN target::inet
  ELSE concat_ws('.', get_byte(b.raw, b.start), get_byte(b.raw, b.start + 1), get_byte(b.raw, b.start + 2), get_byte(b.raw, b.start + 3))::inet END
 FROM (SELECT inet_send(target::inet) AS raw, -- four bytes of header, then the address
  CASE WHEN target::inet <<= '64:ff9b::/96' OR target::inet <<= '::ffff:0:0/96' THEN 16 WHEN target::inet <<= '2002::/16' THEN 6 END AS start) b;
$$;

CREATE FUNCTION paperboat.machine_exit_authorities(actor text, machine text) RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.id, m.user_id, m.owner_team_id, o.team_id AS offered_in FROM machine_exit_offers o JOIN user_machines m ON m.id = o.machine_id
 JOIN users owner ON owner.id = m.user_id AND (owner.status = 'active' OR m.owner_team_id IS NOT NULL)
 WHERE o.machine_id = machine
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('pending', 'revoked', 'deleted') AND m.seat_state = 'occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id = actor AND u.status = 'active')
 )
 SELECT 'exit'::text, h.id, 1::bigint, NULL::text FROM host h WHERE h.offered_in IS NULL AND h.owner_team_id IS NULL AND h.user_id = actor
 UNION ALL
 SELECT 'exit', h.id, 1, h.offered_in FROM host h WHERE h.offered_in IS NOT NULL AND team_exit_node_allowed(actor, h.offered_in, h.id);
$$;

CREATE FUNCTION paperboat.machine_lan_service_authorities(actor text, machine text, service text, port integer, lan_address text DEFAULT NULL::text) RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.id, m.user_id, m.owner_team_id, n.id AS service_id, n.owner_team_id AS service_team FROM machine_port_names n
 JOIN user_machines m ON m.id = n.machine_id JOIN users owner ON owner.id = m.user_id AND (owner.status = 'active' OR m.owner_team_id IS NOT NULL)
 WHERE n.id = service AND m.id = machine AND n.kind <> 'port'
 AND machine_lan_service_authorities.port BETWEEN 1 AND 65535
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('pending', 'revoked', 'deleted') AND m.seat_state = 'occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id = actor AND u.status = 'active')
 )
 SELECT 'lan_service'::text, h.service_id, 1::bigint, h.service_team FROM host h
 WHERE service_reach_allowed(actor, h.service_team, h.service_id, machine_lan_service_authorities.port, lan_address);
$$;

CREATE FUNCTION paperboat.machine_observed_capabilities(reported text[]) RETURNS text[]
    LANGUAGE sql IMMUTABLE
    AS $$
 SELECT coalesce(array_agg(DISTINCT c ORDER BY c), '{}'::text[]) FROM unnest(coalesce(reported, '{}'::text[])) AS c;
$$;

CREATE FUNCTION paperboat.machine_observed_capabilities(reported text[], applied text[]) RETURNS text[]
    LANGUAGE sql IMMUTABLE
    AS $$
  SELECT coalesce(array_agg(DISTINCT c ORDER BY c), '{}'::text[])
  FROM unnest(array_remove(coalesce(reported, '{}'::text[]), 'ssh_host')
    || CASE WHEN 'ssh_host' = ANY(applied) THEN ARRAY['ssh_host'] ELSE '{}'::text[] END) AS c
$$;

CREATE FUNCTION paperboat.machine_publish_service_denied(actor text, team text, machine text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN machine_publish_service_denied.team IS NULL THEN machine_policy_denies(actor, machine, 'publish_service') ELSE EXISTS(
  SELECT 1 FROM user_machines m
  JOIN teams t ON t.team_id = machine_publish_service_denied.team
  JOIN workspace_policies w ON w.team_id = t.team_id
  JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = 'publish_service' AND r.deny
  LEFT JOIN team_members member ON member.team_id = t.team_id AND member.account_id = actor AND member.active
  CROSS JOIN LATERAL (SELECT CASE WHEN t.owner_account = actor THEN 'owner' ELSE member.role END AS role) a
  WHERE m.id = machine
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND a.role IS NOT NULL AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = w.id AND g.group_name = r.subject_id
      AND g.account_id = actor)))
   AND (r.target_kind = 'all_machines' OR (r.target_kind = 'machine' AND r.target_id = m.id)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = w.id AND tg.tag = r.target_id AND tg.machine_id = m.id)))) END;
$$;

CREATE FUNCTION paperboat.machine_service_authorities(actor text, machine text, port integer) RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.* FROM user_machines m JOIN users owner ON owner.id=m.user_id AND (owner.status='active' OR m.owner_team_id IS NOT NULL)
 WHERE m.id=machine AND port BETWEEN 1 AND 65535 AND m.revoked_at IS NULL AND m.deleted_at IS NULL
 AND m.state NOT IN ('pending','revoked','deleted') AND m.seat_state='occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id=actor AND u.status='active')
 AND NOT machine_policy_denies_port(actor, m.id, 'private_access', port)
 ), explicit AS (
 SELECT 'lazy_policy'::text kind,p.id,p.generation,p.account_id,p.access_mode,NULL::text owner_team_id FROM host m JOIN lazy_access_policies p ON p.machine_id=m.id
 WHERE p.authorization_source='explicit' AND p.installation_generation=m.installation_generation AND p.deleted_at IS NULL AND p.expires_at>now()
 AND p.target_address IN ('127.0.0.1:'||port,'[::1]:'||port)
 UNION ALL
 SELECT 'tunnel',t.id,r.generation,t.account_id,t.access_mode,t.owner_team_id FROM host m JOIN tunnels t ON t.created_by_host_id=m.id JOIN tunnel_routes r ON r.tunnel_id=t.id
 WHERE t.account_id=m.user_id AND t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>now())
 AND r.protocol='private_tcp' AND r.desired_state='active' AND r.deleted_at IS NULL AND r.origin_address IN ('127.0.0.1:'||port,'[::1]:'||port)
 ), named AS (
 SELECT n.id FROM host m JOIN machine_port_names n ON n.machine_id=m.id AND n.scope='machine' AND n.kind='port' AND n.port=machine_service_authorities.port
 )
 SELECT e.kind,e.id,e.generation,NULL::text FROM explicit e CROSS JOIN host m
 WHERE m.owner_team_id IS NULL AND m.user_id=actor AND e.account_id=m.user_id AND e.access_mode='private' AND e.owner_team_id IS NULL
 AND NOT EXISTS(SELECT 1 FROM service_denies(actor,NULL,m.id,machine_service_authorities.port) d WHERE d.kind='port')
 UNION ALL
 SELECT e.kind,e.id,e.generation,b.team_id FROM explicit e CROSS JOIN host m
 JOIN team_resource_bindings b ON b.resource_kind=e.kind AND b.resource_id=e.id AND b.owner_account=m.user_id AND b.active
 JOIN teams t ON t.team_id=b.team_id AND t.deleted_at IS NULL
 JOIN team_members member ON member.team_id=b.team_id AND member.account_id=actor AND member.active
 WHERE (EXISTS(SELECT 1 FROM team_resource_grants g WHERE g.team_id=b.team_id AND g.account_id=actor AND g.resource_kind=e.kind AND g.resource_id=e.id AND g.active AND g.permission IN ('use','manage') AND grant_counts(g))
  OR (e.kind='tunnel' AND machine_made_tunnel_open(actor,b.team_id,e.id)))
 AND team_paid_entitled(b.team_id) AND team_member_sso_ok(b.team_id,actor) AND (e.owner_team_id IS NULL OR e.owner_team_id=b.team_id) AND (e.owner_team_id=b.team_id OR (m.owner_team_id IS NULL AND e.access_mode='team') OR m.owner_team_id=b.team_id)
 AND NOT EXISTS(SELECT 1 FROM service_denies(actor,b.team_id,m.id,machine_service_authorities.port) d WHERE d.kind='port')
 UNION ALL
 SELECT 'automatic',m.id,m.machine_service_policy_generation,NULL::text FROM host m
 WHERE m.owner_team_id IS NULL AND m.user_id=actor AND NOT EXISTS(SELECT 1 FROM service_denies(actor,NULL,m.id,machine_service_authorities.port) d WHERE d.kind='port')
  AND (((port IN (80,443) OR port>=1024) AND m.personal_auto_enabled)
  OR EXISTS(SELECT 1 FROM named n WHERE service_reach_allowed(actor,NULL,n.id,port)))
 UNION ALL
 SELECT 'automatic',m.id,m.machine_service_policy_generation,b.team_id FROM host m
 JOIN team_resource_bindings b ON b.resource_kind='machine' AND b.resource_id=m.id AND b.active
 WHERE NOT EXISTS(SELECT 1 FROM service_denies(actor,b.team_id,m.id,machine_service_authorities.port) d WHERE d.kind='port')
  AND (team_machine_port_allowed(actor,b.team_id,m.id,port) OR EXISTS(SELECT 1 FROM named n WHERE service_reach_allowed(actor,b.team_id,n.id,port)))
 ;
$$;

CREATE FUNCTION paperboat.machine_service_session_allowed(session text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
DECLARE asked text := coalesce(current_setting('paperboat.credential', true), ''); allowed boolean;
 opened text := coalesce((SELECT login_credential(a.cli_client_session_id) FROM user_machine_access_sessions a WHERE a.id=session), '');
BEGIN
 IF opened=asked THEN RETURN machine_service_session_stands(session); END IF;
 PERFORM set_config('paperboat.credential', opened, true);
 allowed := machine_service_session_stands(session);
 PERFORM set_config('paperboat.credential', asked, true);
 RETURN allowed;
END $$;

CREATE FUNCTION paperboat.machine_service_session_renewed(session text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
DECLARE asked text := coalesce(current_setting('paperboat.credential', true), ''); renewed boolean;
BEGIN
 PERFORM set_config('paperboat.credential', coalesce((SELECT login_credential(a.cli_client_session_id) FROM user_machine_access_sessions a WHERE a.id=session), ''), true);
 renewed := EXISTS(SELECT 1 FROM user_machine_access_sessions a
  JOIN cli_client_sessions c ON c.id=a.cli_client_session_id AND c.user_id=a.user_id AND c.state='active' AND c.revoked_at IS NULL
  CROSS JOIN LATERAL (
   SELECT * FROM machine_service_authorities(a.user_id,a.user_machine_id,a.machine_service_port) WHERE a.machine_service_source_kind='automatic'
   UNION ALL
   SELECT * FROM machine_lan_service_authorities(a.user_id,a.user_machine_id,a.machine_service_source_id,a.machine_service_port) WHERE a.machine_service_source_kind='lan_service'
    AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id=a.machine_service_source_id AND n.kind<>'subnet')
   UNION ALL
   SELECT * FROM machine_exit_authorities(a.user_id,a.user_machine_id) WHERE a.machine_service_source_kind='exit'
  ) authority
  WHERE a.id=session AND a.state='active' AND a.revoked_at IS NULL
   AND authority.source_kind=a.machine_service_source_kind AND authority.source_id=a.machine_service_source_id
   AND authority.source_generation=a.machine_service_source_generation AND authority.team_id=a.team_id
   -- [team, membership, binding, policy version]; without a team it is the word personal
   AND CASE WHEN a.team_id IS NOT NULL THEN a.machine_service_team_fence::jsonb - 3
    = machine_service_team_fence(a.user_id,a.user_machine_id,a.machine_service_source_kind,a.machine_service_source_id,a.team_id)::jsonb - 3 END);
 PERFORM set_config('paperboat.credential', asked, true);
 RETURN renewed;
END $$;

CREATE FUNCTION paperboat.machine_service_session_stands(session text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS(SELECT 1 FROM user_machine_access_sessions a
 JOIN cli_client_sessions c ON c.id=a.cli_client_session_id AND c.user_id=a.user_id AND c.state='active' AND c.revoked_at IS NULL
 CROSS JOIN LATERAL (
  SELECT * FROM machine_service_authorities(a.user_id,a.user_machine_id,a.machine_service_port) WHERE a.machine_service_source_kind NOT IN ('lan_service','exit')
  UNION ALL
  SELECT * FROM machine_lan_service_authorities(a.user_id,a.user_machine_id,a.machine_service_source_id,a.machine_service_port) WHERE a.machine_service_source_kind='lan_service'
  UNION ALL
  SELECT * FROM machine_exit_authorities(a.user_id,a.user_machine_id) WHERE a.machine_service_source_kind='exit'
 ) authority
 WHERE a.id=session AND a.state='active' AND a.revoked_at IS NULL
 AND authority.source_kind=a.machine_service_source_kind AND authority.source_id=a.machine_service_source_id
 AND authority.source_generation=a.machine_service_source_generation AND authority.team_id IS NOT DISTINCT FROM a.team_id
 AND a.machine_service_team_fence=machine_service_team_fence(a.user_id,a.user_machine_id,a.machine_service_source_kind,a.machine_service_source_id,a.team_id));
$$;

CREATE FUNCTION paperboat.machine_service_team_fence(actor text, machine text, kind text, source text, team text) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN team IS NULL THEN 'personal' ELSE (
 SELECT jsonb_build_array(t.generation,member.membership_generation,b.generation,
 CASE WHEN kind IN ('automatic','lan_service','exit') THEN (SELECT p.version FROM workspace_policies p WHERE p.team_id=t.team_id)
 ELSE (SELECT max(g.generation) FROM team_resource_grants g WHERE g.team_id=t.team_id AND g.account_id=actor AND g.resource_kind=kind AND g.resource_id=source AND g.active AND g.permission IN ('use','manage')) END)::text
 FROM teams t JOIN team_members member ON member.team_id=t.team_id AND member.account_id=actor AND member.active
 JOIN team_resource_bindings b ON b.team_id=t.team_id AND b.resource_kind=CASE WHEN kind IN ('automatic','lan_service','exit') THEN 'machine' ELSE kind END
  AND b.resource_id=CASE WHEN kind IN ('automatic','lan_service','exit') THEN machine ELSE source END AND b.active
 WHERE t.team_id=team AND t.deleted_at IS NULL
 ) END;
$$;

CREATE FUNCTION paperboat.peer_mesh_signal(accounts text[]) RETURNS bigint
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
  RETURN hashtextextended(
   coalesce((SELECT string_agg(g.account_id || ' ' || g.topic || ' ' || g.generation, ',' ORDER BY g.account_id, g.topic)
     FROM paperboat.account_topic_generations g WHERE g.account_id = ANY (accounts) AND g.topic IN ('peer_network', 'inventory')), '')
   || '|' || coalesce((SELECT string_agg(n.endpoint_id || ' ' || n.relay_revocation_generation, ',' ORDER BY n.user_id, n.endpoint_id)
     FROM paperboat.peer_network_identities n WHERE n.user_id = ANY (accounts)), ''), 0);
END $$;

CREATE FUNCTION paperboat.peer_network_access_sessions(wanted_account text, wanted_endpoint text, at_time timestamp with time zone, admitted text[]) RETURNS TABLE(id text, cli text, machine text, cli_account text, machine_account text, expiry timestamp with time zone, granted json, terminal_session text, session_role text)
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN RETURN QUERY
 SELECT a.id,a.cli_client_session_id,a.user_machine_id,a.user_id,m.user_id,a.expires_at,array_to_json(a.capabilities),coalesce(a.terminal_session_id,''),coalesce(a.terminal_role,'')
  FROM paperboat.user_machine_access_sessions a
  JOIN paperboat.cli_client_sessions c ON c.id=a.cli_client_session_id AND c.user_id=a.user_id AND c.state='active' AND c.revoked_at IS NULL
  JOIN paperboat.user_machines m ON m.id=a.user_machine_id AND m.environment_id=a.environment_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL
  JOIN paperboat.control_environments e ON e.id=a.environment_id AND e.owner_user_id=m.user_id AND e.desired_state='active' AND e.revoked_at IS NULL
  JOIN paperboat.users actor ON actor.id=a.user_id AND actor.status='active'
  JOIN paperboat.users owner ON owner.id=m.user_id AND (owner.status='active' OR m.owner_team_id IS NOT NULL)
  WHERE a.state='active' AND a.revoked_at IS NULL
 AND (a.expires_at>at_time OR a.id=ANY(admitted))
  AND ((a.cli_client_session_id=wanted_endpoint AND a.user_id=wanted_account) OR (a.user_machine_id=wanted_endpoint AND m.user_id=wanted_account))
  AND ((a.machine_service_source_kind IS NOT NULL AND paperboat.machine_service_session_allowed(a.id))
   OR (a.terminal_role IN ('viewer','interactive') AND a.team_id IS NOT NULL AND m.state='online' AND m.online AND m.configured_capabilities @> ARRAY['terminal_host'] AND m.observed_capabilities @> ARRAY['terminal_host']
   AND paperboat.login_terminal_session_role(a.cli_client_session_id,a.user_id,a.terminal_session_id)=a.terminal_role
   AND EXISTS(SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members tm ON tm.team_id=t.team_id AND tm.account_id=a.user_id JOIN paperboat.team_resource_bindings b ON b.team_id=t.team_id AND b.resource_kind='terminal_session' AND b.resource_id=a.terminal_session_id AND b.active LEFT JOIN paperboat.team_terminal_session_grants sg ON sg.team_id=t.team_id AND sg.terminal_session_id=a.terminal_session_id AND sg.audience='selected_member' AND sg.account_id=a.user_id LEFT JOIN paperboat.team_terminal_session_grants ag ON ag.team_id=t.team_id AND ag.terminal_session_id=a.terminal_session_id AND ag.audience='all_members' WHERE t.team_id=a.team_id AND t.deleted_at IS NULL AND paperboat.team_paid_entitled(t.team_id) AND tm.active AND tm.membership_generation=a.terminal_membership_generation AND b.generation=a.terminal_binding_generation AND CASE WHEN sg.account_id IS NOT NULL THEN sg.generation ELSE ag.generation END=a.terminal_grant_generation))
   OR (a.machine_service_source_kind IS NULL AND coalesce(a.terminal_role,'owner')='owner' AND a.team_id IS NULL AND a.user_id=m.user_id AND m.owner_team_id IS NULL)
   OR (coalesce(a.terminal_role,'owner')='owner' AND a.team_id IS NOT NULL AND NOT ('private_access'=ANY(a.capabilities)) AND NOT EXISTS(
    SELECT 1 FROM unnest(a.capabilities) capability
    WHERE NOT paperboat.login_team_machine_capability_allowed(a.cli_client_session_id,a.user_id,a.team_id,a.user_machine_id,capability))))
  -- Within the bound every client's newest session comes first, so one client's many cannot push out another's.
  ORDER BY (a.id=ANY(admitted)) DESC, (a.expires_at>at_time) DESC, row_number() OVER (PARTITION BY a.cli_client_session_id ORDER BY a.expires_at DESC, a.id), a.expires_at DESC, a.id LIMIT 257;
END $$;

CREATE FUNCTION paperboat.peer_network_inspector_admissions(wanted_endpoint text, wanted_account text, at_time timestamp with time zone, admitted text[]) RETURNS TABLE(credential_id text, native_cli_session_id text, native_machine_id text, account_id text, owner_account_id text, expires_at timestamp with time zone)
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    SET join_collapse_limit TO '1'
    AS $$
BEGIN
 RETURN QUERY
 SELECT i.credential_id,i.native_cli_session_id,i.native_machine_id,
        i.account_id,i.owner_account_id,
        least(i.expires_at,
          (SELECT l.lease_deadline FROM paperboat.tunnel_leases l WHERE l.tunnel_id=c.resource_id),
          (SELECT t.expires_at FROM paperboat.tunnels t WHERE t.id=c.resource_id))
 FROM paperboat.inspector_native_admissions i
 JOIN paperboat.inspector_credentials c ON c.credential_id=i.credential_id
 WHERE ((i.native_cli_session_id=wanted_endpoint AND i.account_id=wanted_account)
     OR (i.native_machine_id=wanted_endpoint AND i.owner_account_id=wanted_account))
 AND (i.expires_at>at_time OR i.credential_id=ANY(admitted))
 ORDER BY (i.credential_id=ANY(admitted)) DESC,i.credential_id LIMIT 257;
END
$$;

CREATE FUNCTION paperboat.peer_policy_machine_keys(machines text[]) RETURNS text[]
    LANGUAGE sql STABLE
    AS $$
 SELECT machines || ARRAY(SELECT DISTINCT 'account:' || m.user_id FROM paperboat.user_machines m WHERE m.id = ANY (machines))
$$;

CREATE FUNCTION paperboat.peer_policy_team_keys(teams text[]) RETURNS text[]
    LANGUAGE sql IMMUTABLE
    AS $$
 SELECT coalesce(array_agg(DISTINCT 'team:' || t), '{}'::text[]) FROM unnest(teams) t WHERE t IS NOT NULL
$$;

CREATE FUNCTION paperboat.peer_policy_workspace_keys(policies bigint[]) RETURNS text[]
    LANGUAGE sql STABLE
    AS $$
 SELECT paperboat.peer_policy_team_keys(ARRAY(SELECT p.team_id FROM paperboat.workspace_policies p WHERE p.id = ANY (policies) AND p.team_id IS NOT NULL))
  || ARRAY(SELECT 'account:' || p.owner_account FROM paperboat.workspace_policies p WHERE p.id = ANY (policies) AND p.owner_account IS NOT NULL)
$$;

CREATE FUNCTION paperboat.publish_machine_services() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_account_topic(paperboat.machine_audience_accounts(NEW.machine_id), 'machine_services');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_machine_services_changed() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
  changed_machines text[];
BEGIN
  IF TG_OP = 'INSERT' THEN
    changed_machines := ARRAY(SELECT DISTINCT machine_id FROM new_snapshots);
  ELSE
    changed_machines := ARRAY(SELECT DISTINCT c.machine_id FROM (
      SELECT machine_id, services, udp_services FROM new_snapshots EXCEPT SELECT machine_id, services, udp_services FROM old_snapshots) c);
  END IF;
  IF cardinality(changed_machines) > 0 THEN
    PERFORM paperboat.publish_machines_audience(changed_machines, 'machine_services');
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_peer_certificate_revocation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_account_topic(ARRAY[NEW.user_id], 'peer_network');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_peer_certificate_revocations() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_account_topic(ARRAY(SELECT DISTINCT user_id FROM new_revocations), 'peer_network');
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_peer_identity() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.machine_id IS NOT NULL THEN
    PERFORM paperboat.publish_machines_audience(ARRAY[NEW.machine_id], 'peer_network');
  ELSE
    PERFORM paperboat.publish_account_topic(ARRAY[NEW.user_id], 'peer_network');
  END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_peer_policy(keys text[]) RETURNS void
    LANGUAGE sql
    AS $$
 SELECT pg_notify('machine_events', 'policy:' || k) FROM (SELECT DISTINCT unnest(keys) AS k) x WHERE k IS NOT NULL AND k NOT IN ('', 'account:');
$$;

CREATE FUNCTION paperboat.publish_scoped_service_change() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
 service paperboat.machine_port_names := CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
BEGIN
 PERFORM paperboat.publish_account_topic(ARRAY[m.user_id], 'peer_network') FROM paperboat.user_machines m
 WHERE m.id = service.machine_id AND (service.scope = 'machine' OR service.kind <> 'port') AND EXISTS(
  SELECT 1 FROM paperboat.api_tokens t JOIN paperboat.api_token_scope_rules r ON r.token_id = t.id
  WHERE t.account_id = m.user_id AND t.revoked_at IS NULL AND t.expires_at > now()
   AND (r.target_kind = 'all_services' OR r.target_kind = 'service' AND r.target_id = service.id));
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_team_hosts_peer_network(wanted_team text) RETURNS void
    LANGUAGE plpgsql
    AS $$
DECLARE hosts text[];
BEGIN
  hosts := coalesce((SELECT array_agg(b.resource_id) FROM paperboat.team_resource_bindings b
   WHERE b.team_id = wanted_team AND b.resource_kind = 'machine' AND b.active), '{}'::text[]);
  PERFORM paperboat.publish_machine_topic(hosts, 'peer_network');
  PERFORM paperboat.publish_machine_topic(hosts, 'machine_access');
END $$;

CREATE FUNCTION paperboat.publish_team_member_peer_network() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_team_hosts_peer_network(CASE WHEN TG_OP = 'DELETE' THEN OLD.team_id ELSE NEW.team_id END);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.recipe_reach_allows_service(recipe text, service text, port integer, lan_address text DEFAULT NULL::text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM recipes t
  JOIN recipe_reach_rules r ON r.recipe_id = t.id
  JOIN machine_port_names n ON n.id = service AND n.owner_team_id IS NOT DISTINCT FROM t.team_id AND coalesce(n.owner_account_id, t.account_id) = t.account_id
  WHERE t.id = recipe AND t.revoked_at IS NULL AND r.action = 'private_access'
   AND (recipe_reach_allows_service.port IS NULL OR r.ports @> recipe_reach_allows_service.port)
   AND ((r.target_kind = 'service' AND r.target_id = n.id
       AND (lan_address IS NULL OR r.service_range IS NULL OR lan_address::inet <<= r.service_range::inet)) OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id)
     OR r.target_kind = 'all_services'));
$$;

CREATE FUNCTION paperboat.revoke_cli_peer_endpoint_for_session(session_id text, session_user_id text, session_revoked_at timestamp with time zone, session_revocation_reason text) RETURNS void
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_temp'
    AS $$
DECLARE
  endpoint_reason text := CASE
    WHEN coalesce(session_revocation_reason, '') LIKE 'account_%' THEN 'account_revoked'
    WHEN session_revocation_reason IN ('machine_removed', 'key_compromise') THEN session_revocation_reason
    ELSE 'endpoint_removed'
  END;
  effective_revoked_at timestamptz := coalesce(session_revoked_at, now());
BEGIN
  INSERT INTO peer_endpoint_certificate_revocations
    (operation_id, user_id, certificate_fingerprint, serial, reason, created_at)
  SELECT
    'auth.cli_session_revocation:' || encode(certificate.fingerprint, 'hex'),
    certificate.user_id,
    certificate.fingerprint,
    certificate.serial,
    endpoint_reason,
    effective_revoked_at
  FROM peer_endpoint_certificates certificate
  WHERE certificate.user_id = session_user_id
    AND certificate.endpoint_id = session_id
    AND certificate.role = 'cli'
    AND certificate.revoked_at IS NULL
  ON CONFLICT (user_id, certificate_fingerprint) DO NOTHING;

  UPDATE peer_endpoint_enrollment_requests
  SET state = 'revoked', certificate_fingerprint = NULL, fulfilled_at = NULL
  WHERE user_id = session_user_id
    AND endpoint_id = session_id
    AND role = 'cli'
    AND state IN ('pending', 'fulfilled');

  UPDATE peer_endpoint_certificates
  SET revoked_at = effective_revoked_at,
      revocation_reason = endpoint_reason
  WHERE user_id = session_user_id
    AND endpoint_id = session_id
    AND role = 'cli'
    AND revoked_at IS NULL;
END;
$$;

CREATE FUNCTION paperboat.revoke_ended_network_access() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
 source text := 'exit';
 service text;
 offered_in text;
BEGIN
 -- One table's columns are only read in its own branch: the other row type has no such field.
 IF TG_TABLE_NAME = 'machine_port_names' THEN
  source := 'lan_service'; service := OLD.id;
 ELSE
  offered_in := OLD.team_id;
 END IF;
 UPDATE paperboat.user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='machine_permission_revoked',
  helper_revoked_at=CASE WHEN a.credential_kind='control_plane_signed' THEN now() ELSE a.helper_revoked_at END
 WHERE a.state='active' AND a.user_machine_id=OLD.machine_id AND a.machine_service_source_kind=source
  AND CASE WHEN service IS NULL THEN a.team_id IS NOT DISTINCT FROM offered_in ELSE a.machine_service_source_id=service END;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.service_denies(actor text, team text, machine text, port integer) RETURNS TABLE(kind text, target text)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY WITH p AS (
  SELECT w.id, 'owner'::text AS role FROM workspace_policies w JOIN user_machines m ON m.user_id = w.owner_account AND m.owner_team_id IS NULL
   WHERE service_denies.team IS NULL AND w.owner_account = service_denies.actor AND m.id = service_denies.machine
  UNION ALL
  SELECT w.id, CASE WHEN t.owner_account = service_denies.actor THEN 'owner' ELSE member.role END FROM workspace_policies w
   JOIN teams t ON t.team_id = w.team_id
   JOIN team_members member ON member.team_id = t.team_id AND member.account_id = service_denies.actor AND member.active
   WHERE w.team_id = service_denies.team
 ), r AS (
  SELECT r.* FROM p JOIN workspace_policy_rules r ON r.policy_id = p.id
  WHERE r.action = 'private_access' AND r.deny AND r.ports @> service_denies.port
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = service_denies.actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = p.role OR (r.subject_id = 'admin' AND p.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id
      AND g.account_id = service_denies.actor)))
 )
 SELECT 'port'::text, NULL::text FROM r WHERE r.target_kind = 'all_machines' OR (r.target_kind = 'machine' AND r.target_id = service_denies.machine)
   OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = r.policy_id AND tg.tag = r.target_id
    AND tg.machine_id = service_denies.machine))
 UNION ALL
 SELECT service_range_kind(r.service_range, coalesce(n.kind, r.service_kind)), coalesce(r.service_range, n.target, r.service_target) FROM r LEFT JOIN machine_port_names n ON n.id = r.target_id
  WHERE r.target_kind = 'service' AND r.service_machine = service_denies.machine
   AND coalesce(coalesce(n.port, r.service_port) = service_denies.port, true)
 UNION ALL
 SELECT n.kind, n.target FROM r JOIN machine_port_names n ON n.machine_id = service_denies.machine AND n.owner_team_id IS NOT DISTINCT FROM service_denies.team AND (n.scope = 'machine' OR n.kind <> 'port')
  WHERE (r.target_kind = 'all_services' OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id))
   AND coalesce(n.port = service_denies.port, true)
 UNION ALL
 SELECT f.kind, f.target FROM r JOIN machine_service_former_targets f ON f.machine_id = service_denies.machine
  WHERE coalesce(f.port = service_denies.port, true) AND CASE r.target_kind WHEN 'service' THEN r.target_id = f.service_id AND r.service_range IS NULL
    WHEN 'all_services' THEN EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = f.service_id AND n.owner_team_id IS NOT DISTINCT FROM service_denies.team)
    WHEN 'machine_services' THEN r.target_id = f.machine_id AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = f.service_id AND n.owner_team_id IS NOT DISTINCT FROM service_denies.team) ELSE false END;
END
$$;

CREATE FUNCTION paperboat.service_open_addresses(actor text, team text, service text, port integer, addresses inet[]) RETURNS SETOF inet
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY WITH s AS MATERIALIZED (
  SELECT n.id, n.kind, n.created_by, p.policy, p.open, p.role, CASE WHEN n.kind = 'host_port' THEN n.port ELSE service_open_addresses.port END AS asked
  FROM machine_port_names n
  JOIN user_machines m ON m.id = n.machine_id
  CROSS JOIN LATERAL (
   SELECT (SELECT w.id FROM workspace_policies w WHERE w.owner_account = service_open_addresses.actor) AS policy, true AS open, 'owner'::text AS role
    WHERE service_open_addresses.team IS NULL AND m.owner_team_id IS NULL AND m.user_id = service_open_addresses.actor
   UNION ALL
   -- A team that never saved a policy has none: its publishers still reach what they publish.
   SELECT w.id, coalesce(w.allow_private_access, false), CASE WHEN t.owner_account = service_open_addresses.actor THEN 'owner' ELSE member.role END
    FROM teams t LEFT JOIN workspace_policies w ON w.team_id = t.team_id
    JOIN team_members member ON member.team_id = t.team_id AND member.account_id = service_open_addresses.actor AND member.active
    WHERE t.team_id = service_open_addresses.team AND team_machine_bound_for(service_open_addresses.actor, service_open_addresses.team, m.id)
  ) p
  WHERE n.id = service_open_addresses.service AND n.owner_team_id IS NOT DISTINCT FROM service_open_addresses.team
   AND (n.owner_team_id IS NOT NULL OR n.owner_account_id = service_open_addresses.actor) AND (n.scope = 'machine' OR n.kind <> 'port')
   AND coalesce(service_open_addresses.port BETWEEN 1 AND 65535, true)
   AND (n.kind <> 'host_port' OR coalesce(service_open_addresses.port = n.port, true))
   AND (n.kind <> 'port' OR NOT EXISTS(SELECT 1 FROM service_denies(service_open_addresses.actor, service_open_addresses.team, m.id, n.port) d WHERE d.kind = 'port'))
 ), r AS MATERIALIZED (
  SELECT r.deny, r.ports, r.part FROM s CROSS JOIN LATERAL service_policy_rules(service_open_addresses.actor, s.policy, s.role, s.id) r
 ), a AS (
  SELECT u.ip FROM unnest(service_open_addresses.addresses) u(ip)
  UNION ALL SELECT NULL WHERE service_open_addresses.addresses IS NULL
  UNION ALL SELECT DISTINCT r.part FROM r WHERE service_open_addresses.addresses IS NULL AND NOT r.deny AND r.part IS NOT NULL
 )
 SELECT a.ip FROM s CROSS JOIN a CROSS JOIN LATERAL (
  SELECT coalesce(range_agg(r.ports) FILTER (WHERE r.deny), '{}'::int4multirange) AS denied,
   coalesce(range_agg(r.ports) FILTER (WHERE NOT r.deny), '{}'::int4multirange) AS allowed
  FROM r WHERE r.part IS NULL OR a.ip <<= r.part) x
 WHERE NOT x.denied @> CASE WHEN s.asked IS NULL THEN int4range(1, 65536) ELSE int4range(s.asked, s.asked, '[]') END
  AND ((s.kind <> 'port' AND s.created_by = service_open_addresses.actor)
   OR (s.open AND CASE WHEN s.asked IS NULL THEN NOT isempty(x.allowed - x.denied) ELSE x.allowed @> s.asked END));
END
$$;

CREATE FUNCTION paperboat.service_policy_ports(actor text, policy bigint, actor_role text, service text, machine text, want_deny boolean, lan_address text DEFAULT NULL::text) RETURNS int4multirange
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce(range_agg(r.ports), '{}'::int4multirange) FROM service_policy_rules(actor, policy, actor_role, service) r
  WHERE r.deny = want_deny AND (r.part IS NULL OR lan_address::inet <<= r.part));
END
$$;

CREATE FUNCTION paperboat.service_policy_rules(actor text, policy bigint, actor_role text, service text) RETURNS TABLE(deny boolean, ports int4range, part inet)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 IF NOT EXISTS(SELECT 1 FROM machine_port_names n JOIN workspace_policies w ON w.id = service_policy_rules.policy
  AND (w.team_id = n.owner_team_id OR w.owner_account = n.owner_account_id) WHERE n.id = service_policy_rules.service) THEN RETURN; END IF;
 RETURN QUERY WITH r AS MATERIALIZED (
  SELECT r.* FROM workspace_policy_rules r WHERE r.policy_id = service_policy_rules.policy AND r.action = 'private_access'
   AND r.target_kind IN ('service', 'machine_services', 'all_services')
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = service_policy_rules.actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = actor_role OR (r.subject_id = 'admin' AND actor_role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id
      AND g.account_id = service_policy_rules.actor)))
 )
 -- a rule on an app of a device is about its port alone
 SELECT r.deny, CASE WHEN r.service_kind = 'host_port' THEN r.ports * int4range(r.service_port, r.service_port, '[]') ELSE r.ports END,
  CASE WHEN NOT c.whole THEN lan_reached(d.target) END
 FROM r CROSS JOIN machine_port_names n
 LEFT JOIN machine_port_names named ON r.deny AND r.target_kind = 'service' AND named.id = r.target_id -- where the service is now, else what it was
 CROSS JOIN LATERAL (SELECT service_range_kind(r.service_range, coalesce(named.kind, r.service_kind)) AS kind,
  coalesce(r.service_range, named.target, r.service_target) AS target, coalesce(named.port, r.service_port) AS port,
  r.deny AND r.target_kind = 'service' AND r.service_machine = n.machine_id AS closing) d
 CROSS JOIN LATERAL (SELECT CASE
  WHEN r.target_kind = 'all_services' OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id)
   OR (r.target_kind = 'service' AND r.target_id = n.id AND r.service_range IS NULL) THEN true
  WHEN d.closing AND service_target_closes(d.kind, d.target, d.port, n.kind, n.target, n.port) THEN true
  WHEN r.target_kind = 'service' AND r.target_id = n.id THEN false
  WHEN d.closing AND n.kind = 'subnet' AND service_target_closes(n.kind, n.target, NULL, d.kind, d.target, d.port) THEN false END AS whole) c
 WHERE n.id = service_policy_rules.service AND c.whole IS NOT NULL
 UNION ALL
 -- the addresses a followed device left (1152)
 SELECT true, CASE WHEN r.service_kind = 'host_port' THEN r.ports * int4range(r.service_port, r.service_port, '[]') ELSE r.ports END,
  CASE WHEN NOT c.whole THEN lan_reached(f.target) END
 FROM r JOIN machine_service_former_targets f ON f.service_id = r.target_id CROSS JOIN machine_port_names n
 CROSS JOIN LATERAL (SELECT CASE WHEN service_target_closes(f.kind, f.target, f.port, n.kind, n.target, n.port) THEN true
  WHEN n.kind = 'subnet' AND service_target_closes(n.kind, n.target, NULL, f.kind, f.target, f.port) THEN false END AS whole) c
 WHERE n.id = service_policy_rules.service AND r.deny AND r.target_kind = 'service' AND r.service_range IS NULL
  AND r.service_machine = n.machine_id AND c.whole IS NOT NULL;
END
$$;

CREATE FUNCTION paperboat.service_range_kind(service_range text, otherwise text) RETURNS text
    LANGUAGE sql IMMUTABLE
    AS $$
 SELECT CASE WHEN service_range IS NULL THEN otherwise WHEN strpos(service_range, '/') > 0 THEN 'subnet' ELSE 'host' END;
$$;

CREATE FUNCTION paperboat.service_reach_allowed(actor text, team text, service text, port integer, lan_address text DEFAULT NULL::text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM service_open_addresses(actor, team, service, port, CASE WHEN lan_address IS NOT NULL THEN ARRAY[lan_address::inet] END)));
END
$$;

CREATE FUNCTION paperboat.service_target_closes(deny_kind text, deny_target text, deny_port integer, kind text, target text, port integer) RETURNS boolean
    LANGUAGE sql IMMUTABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $_$
 SELECT coalesce(CASE WHEN deny_kind = 'port' OR kind = 'port' THEN deny_kind = kind AND deny_port = service_target_closes.port
  WHEN lower(deny_target) = lower(target) THEN true
  WHEN deny_target !~ '^[0-9.]+$|:|/' OR target !~ '^[0-9.]+$|:|/' OR deny_kind <> 'subnet' AND kind = 'subnet' THEN false
  ELSE lan_reached(target) <<= lan_reached(deny_target) END, false);
$_$;

CREATE FUNCTION paperboat.subnet_devices(service text, actor text, in_team boolean, admin boolean, token text) RETURNS TABLE(ip inet, address inet, ports text, name text, checked_at timestamp with time zone, last_seen timestamp with time zone, service_id text, ports_more boolean)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $_$
 SELECT h.ip, h.address, coalesce(h.ports, ''), coalesce(nullif(h.name, ''), h.label), h.ports_check_requested_at, h.gone_at, '', h.ports_more
  FROM machine_port_names s JOIN machine_subnet_hosts h ON h.service_id = s.id
  WHERE s.id = service AND NOT EXISTS (SELECT 1 FROM machine_port_names p WHERE p.machine_id = s.machine_id AND coalesce(p.owner_team_id, p.owner_account_id) = coalesce(s.owner_team_id, s.owner_account_id) AND p.kind = 'host' AND p.target = host(h.ip)
    AND coalesce(p.network = s.network, true))
   AND (NOT in_team OR admin OR machine_management_allowed(actor, s.machine_id) OR h.ip IN (SELECT v.found FROM viewer_subnet_hosts(actor, service) v))
   AND (token IS NULL OR api_token_scope_allows_service(token, s.id, NULL, host(h.ip)))
 UNION ALL
 SELECT p.target::inet, p.address, coalesce(p.ports, ''), p.name, p.ports_check_requested_at, p.gone_at, p.id, p.ports_more
  FROM machine_port_names s JOIN machine_port_names p ON p.machine_id = s.machine_id AND coalesce(p.owner_team_id, p.owner_account_id) = coalesce(s.owner_team_id, s.owner_account_id) AND p.kind = 'host'
  WHERE s.id = service AND s.kind = 'subnet' AND p.address IS NOT NULL AND coalesce(p.network = s.network, true)
   AND CASE WHEN p.target ~ '^[0-9.]+$|:' THEN p.target::inet <<= s.target::inet ELSE false END
   AND (NOT in_team OR admin OR machine_management_allowed(actor, p.machine_id) OR viewer_reaches_service(actor, p.id))
   AND (token IS NULL OR api_token_scope_sees_item(token, 'service', p.id))
$_$;

CREATE FUNCTION paperboat.take_service_addresses(team text, account text, wanted integer) RETURNS TABLE(n bigint, address inet)
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 ws text := coalesce(team, account);
 low integer;
 size CONSTANT integer := 16383;
 start integer;
 taken integer[];
BEGIN
 IF ws IS NULL OR wanted < 1 THEN RETURN; END IF;
 low := CASE WHEN team IS NULL THEN 1 ELSE 16384 END;
 INSERT INTO service_address_counters AS c(workspace, last)
  VALUES (CASE WHEN team IS NULL THEN 'user:' ELSE 'team:' END || ws,
   CASE WHEN team IS NULL THEN 0 ELSE low + (hashtextextended(ws, 0) & 2147483647)::integer % size END)
  ON CONFLICT (workspace) DO UPDATE SET last = c.last RETURNING c.last INTO start;
 taken := ARRAY(SELECT g.i FROM generate_series(low, low + size - 1) g(i)
  WHERE NOT EXISTS (SELECT 1 FROM machine_port_names p
    WHERE p.address = inet '127.100.128.0' + g.i AND coalesce(p.owner_team_id, p.owner_account_id) = ws)
   AND NOT EXISTS (SELECT 1 FROM machine_subnet_hosts h JOIN machine_port_names p ON p.id = h.service_id
    WHERE h.address = inet '127.100.128.0' + g.i AND coalesce(p.owner_team_id, p.owner_account_id) = ws)
  ORDER BY (g.i - start - 1 + size) % size LIMIT wanted);
 IF cardinality(taken) = 0 THEN RETURN; END IF;
 UPDATE service_address_counters c SET last = taken[cardinality(taken)] WHERE c.workspace = CASE WHEN team IS NULL THEN 'user:' ELSE 'team:' END || ws;
 RETURN QUERY SELECT u.n, inet '127.100.128.0' + u.i FROM unnest(taken) WITH ORDINALITY u(i, n);
END $$;

CREATE FUNCTION paperboat.team_exit_node_allowed(actor text, team text, machine text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT team_machine_bound_for(actor, team, machine) AND (
  EXISTS(SELECT 1 FROM user_machines m WHERE m.id = machine AND m.owner_team_id IS NULL AND m.user_id = actor)
  OR NOT isempty(workspace_policy_rule_ports(actor, team, machine, 'exit_node')));
$$;

CREATE FUNCTION paperboat.topic_invalidates_peer_policy(topic text) RETURNS boolean
    LANGUAGE sql IMMUTABLE
    AS $$
 SELECT topic NOT IN ('private_routes', 'tunnels', 'machine_services', 'lan_requests', 'presence', 'machine_updates');
$$;

CREATE FUNCTION paperboat.viewer_blocked_services(viewer text, machines text[]) RETURNS TABLE(machine text, name text, workspace text)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY SELECT DISTINCT n.machine_id, n.name || coalesce((SELECT '.' || d.name FROM machine_port_names d WHERE d.id = n.device_id), ''), coalesce(n.owner_team_id, 'personal') FROM (
   SELECT m.id AS machine_id, w.id AS policy, true AS open, 'owner'::text AS role FROM user_machines m JOIN workspace_policies w ON w.owner_account = viewer
    WHERE m.id = ANY(machines) AND m.owner_team_id IS NULL AND m.user_id = viewer
   UNION ALL
   SELECT b.resource_id, w.id, w.allow_private_access, CASE WHEN t.owner_account = viewer THEN 'owner' ELSE member.role END FROM team_resource_bindings b
    JOIN team_members member ON member.team_id = b.team_id AND member.account_id = viewer AND member.active
    JOIN teams t ON t.team_id = b.team_id JOIN workspace_policies w ON w.team_id = b.team_id
    WHERE b.resource_kind = 'machine' AND b.active AND b.resource_id = ANY(machines) AND team_machine_bound_for(viewer, b.team_id, b.resource_id)
  ) p JOIN machine_port_names n ON n.machine_id = p.machine_id AND n.kind <> 'port'
  WHERE EXISTS(SELECT 1 FROM workspace_policy_rules r WHERE r.policy_id = p.policy AND r.action = 'private_access' AND r.deny)
   AND NOT isempty(service_policy_ports(viewer, p.policy, p.role, n.id, n.machine_id, true))
   AND (n.created_by = viewer OR (p.open AND machine_management_allowed(viewer, n.machine_id)
    AND NOT isempty(service_policy_ports(viewer, p.policy, p.role, n.id, n.machine_id, false)))) AND NOT viewer_reaches_service(viewer, n.id);
END
$$;

CREATE FUNCTION paperboat.viewer_reaches_service(viewer text, service text, lan_address text DEFAULT NULL::text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = service AND n.kind <> 'port' AND service_reach_allowed(viewer, n.owner_team_id, n.id, NULL, lan_address)));
END
$$;

CREATE FUNCTION paperboat.viewer_subnet_hosts(viewer text, service text) RETURNS TABLE(found inet)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY SELECT DISTINCT a.ip FROM machine_port_names n
 CROSS JOIN LATERAL service_open_addresses(viewer, n.owner_team_id, n.id, NULL, ARRAY(SELECT h.ip FROM machine_subnet_hosts h WHERE h.service_id = n.id)) a(ip)
 WHERE n.id = service AND n.kind = 'subnet';
END
$$;

-- Triggers

CREATE TRIGGER ip_rules_end_preview_handover AFTER INSERT OR DELETE OR UPDATE ON paperboat.access_ip_rules FOR EACH ROW EXECUTE FUNCTION paperboat.end_preview_handover();
CREATE TRIGGER machine_exit_offers_revoke AFTER DELETE ON paperboat.machine_exit_offers FOR EACH ROW EXECUTE FUNCTION paperboat.revoke_ended_network_access();
CREATE TRIGGER machine_port_names_moved_revoke_lan_access AFTER UPDATE OF target ON paperboat.machine_port_names FOR EACH ROW WHEN (((old.kind <> 'port'::text) AND (old.target IS DISTINCT FROM new.target))) EXECUTE FUNCTION paperboat.revoke_ended_network_access();
CREATE TRIGGER machine_port_names_revoke_lan_access AFTER DELETE ON paperboat.machine_port_names FOR EACH ROW WHEN ((old.kind <> 'port'::text)) EXECUTE FUNCTION paperboat.revoke_ended_network_access();
CREATE TRIGGER machine_port_names_scoped_tokens AFTER INSERT OR DELETE ON paperboat.machine_port_names FOR EACH ROW EXECUTE FUNCTION paperboat.publish_scoped_service_change();
CREATE TRIGGER machine_port_names_workspace_name AFTER INSERT OR UPDATE OF name, scope, owner_team_id, owner_account_id ON paperboat.machine_port_names FOR EACH ROW EXECUTE FUNCTION paperboat.keep_service_name();
CREATE TRIGGER machine_service_snapshots_publish_insert AFTER INSERT ON paperboat.machine_service_snapshots REFERENCING NEW TABLE AS new_snapshots FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_machine_services_changed();
CREATE TRIGGER machine_service_snapshots_publish_update AFTER UPDATE ON paperboat.machine_service_snapshots REFERENCING OLD TABLE AS old_snapshots NEW TABLE AS new_snapshots FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_machine_services_changed();
CREATE TRIGGER peer_endpoint_certificate_revocations_publish AFTER INSERT ON paperboat.peer_endpoint_certificate_revocations REFERENCING NEW TABLE AS new_revocations FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_certificate_revocations();
CREATE TRIGGER certificate_peer_network_generation AFTER UPDATE ON paperboat.peer_endpoint_certificates REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.advance_peer_network_for_certificates();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE OR UPDATE ON paperboat.peer_endpoint_certificates FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER identity_peer_network_generation AFTER UPDATE ON paperboat.peer_network_identities REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.advance_peer_network_for_identities();
CREATE TRIGGER peer_network_identities_publish_endpoints AFTER UPDATE OF published_endpoints ON paperboat.peer_network_identities FOR EACH ROW WHEN ((old.published_endpoints IS DISTINCT FROM new.published_endpoints)) EXECUTE FUNCTION paperboat.publish_peer_identity();
CREATE TRIGGER peer_network_identities_publish_home_relay AFTER UPDATE OF home_relay ON paperboat.peer_network_identities FOR EACH ROW WHEN ((old.home_relay IS DISTINCT FROM new.home_relay)) EXECUTE FUNCTION paperboat.publish_peer_identity();
CREATE TRIGGER peer_network_identities_publish_insert AFTER INSERT ON paperboat.peer_network_identities FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_identity();
CREATE TRIGGER peer_network_local_identity_fence BEFORE UPDATE ON paperboat.peer_network_identities FOR EACH ROW EXECUTE FUNCTION paperboat.fence_peer_network_local_identity();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE ON paperboat.peer_network_identities FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.peer_network_identities FOR EACH ROW WHEN (((old.role, old.machine_id, old.endpoint_generation, old.machine_generation, old.key_generation, old.wireguard_public_key, old.disco_public_key, old.quic_certificate_fingerprint, old.virtual_address, old.published_endpoints, old.home_relay, old.revoked_at) IS DISTINCT FROM (new.role, new.machine_id, new.endpoint_generation, new.machine_generation, new.key_generation, new.wireguard_public_key, new.disco_public_key, new.quic_certificate_fingerprint, new.virtual_address, new.published_endpoints, new.home_relay, new.revoked_at))) EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();

-- Rows a new database starts with

INSERT INTO paperboat.proof_nonces_since (only_row, since) VALUES (true, '-infinity');

-- +goose StatementEnd
