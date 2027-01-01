-- Tunnels, domains and certificates.

-- +goose Up
-- +goose StatementBegin

SET LOCAL check_function_bodies = false; -- a function may name tables and functions that come later

-- Tables

CREATE TABLE paperboat.abuse_reports (
    id text NOT NULL,
    hostname text NOT NULL,
    url text NOT NULL,
    reason text NOT NULL,
    details text DEFAULT ''::text NOT NULL,
    reporter_email text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    status text DEFAULT 'open'::text NOT NULL,
    triaged_by text,
    triaged_at timestamp with time zone,
    triage_note text DEFAULT ''::text NOT NULL,
    CONSTRAINT abuse_reports_details_check CHECK ((char_length(details) <= 4000)),
    CONSTRAINT abuse_reports_hostname_check CHECK ((char_length(hostname) BETWEEN 1 AND 253)),
    CONSTRAINT abuse_reports_id_check CHECK ((id ~ '^abuse_[0-9a-f-]{36}$'::text)),
    CONSTRAINT abuse_reports_reason_check CHECK ((reason = ANY (ARRAY['phishing'::text, 'malware'::text, 'spam'::text, 'illegal'::text, 'other'::text]))),
    CONSTRAINT abuse_reports_reporter_email_check CHECK ((char_length(reporter_email) <= 320)),
    CONSTRAINT abuse_reports_status_check CHECK ((status = ANY (ARRAY['open'::text, 'actioned'::text, 'dismissed'::text]))),
    CONSTRAINT abuse_reports_triage_note_check CHECK ((char_length(triage_note) <= 1000)),
    CONSTRAINT abuse_reports_url_check CHECK ((char_length(url) BETWEEN 1 AND 2048)),
    CONSTRAINT abuse_reports_pkey PRIMARY KEY (id)
);
CREATE INDEX abuse_reports_created ON paperboat.abuse_reports USING btree (created_at);
CREATE INDEX abuse_reports_hostname ON paperboat.abuse_reports USING btree (hostname, created_at DESC);
CREATE INDEX abuse_reports_status_page ON paperboat.abuse_reports USING btree (status, created_at DESC, id DESC);

CREATE TABLE paperboat.browser_access_sessions (
    grant_id text NOT NULL,
    token_hash bytea NOT NULL,
    account_id text NOT NULL,
    hostname text NOT NULL,
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    resource_generation bigint NOT NULL,
    preview_owner_session_id text,
    owner_account_id text NOT NULL,
    access_mode text NOT NULL,
    team_id text,
    team_generation bigint,
    membership_generation bigint,
    binding_generation bigint,
    grant_generation bigint,
    trusted_session_id text NOT NULL,
    trusted_session_version bigint NOT NULL,
    trusted_session_expires_at timestamp with time zone NOT NULL,
    issued_at timestamp with time zone NOT NULL,
    last_seen_at timestamp with time zone NOT NULL,
    absolute_expires_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    route_id text,
    viewer_policy_generation bigint,
    viewer_policy_team_id text,
    viewer_policy_team_generation bigint,
    viewer_policy_membership_generation bigint,
    viewer_policy_binding_generation bigint,
    owner_fingerprint text,
    CONSTRAINT browser_access_sessions_access_mode_check CHECK ((access_mode = ANY (ARRAY['private'::text, 'team'::text]))),
    CONSTRAINT browser_access_sessions_binding_generation_check CHECK ((binding_generation > 0)),
    CONSTRAINT browser_access_sessions_grant_generation_check CHECK ((grant_generation > 0)),
    CONSTRAINT browser_access_sessions_membership_generation_check CHECK ((membership_generation > 0)),
    CONSTRAINT browser_access_sessions_resource_generation_check CHECK ((resource_generation > 0)),
    CONSTRAINT browser_access_sessions_resource_kind_check CHECK ((resource_kind = ANY (ARRAY['preview'::text, 'tunnel'::text, 'lazy_policy'::text]))),
    CONSTRAINT browser_access_sessions_team_authority_check CHECK ((((team_id IS NULL) AND (team_generation IS NULL) AND (membership_generation IS NULL) AND (binding_generation IS NULL) AND (grant_generation IS NULL)) OR ((team_id IS NOT NULL) AND (team_generation IS NOT NULL) AND (membership_generation IS NOT NULL) AND (binding_generation IS NOT NULL) AND (grant_generation IS NOT NULL)))),
    CONSTRAINT browser_access_sessions_team_generation_check CHECK ((team_generation > 0)),
    CONSTRAINT browser_access_sessions_team_mode_check CHECK (((access_mode <> 'team'::text) OR (team_id IS NOT NULL))),
    CONSTRAINT browser_access_sessions_token_hash_check CHECK ((octet_length(token_hash) = 32)),
    CONSTRAINT browser_access_sessions_trusted_session_version_check CHECK ((trusted_session_version > 0)),
    CONSTRAINT browser_access_sessions_viewer_policy_generation_check CHECK (((viewer_policy_generation IS NULL) OR (viewer_policy_generation >= 0))),
    CONSTRAINT browser_access_sessions_viewer_policy_team_authority_check CHECK ((((viewer_policy_team_id IS NULL) AND (viewer_policy_team_generation IS NULL) AND (viewer_policy_membership_generation IS NULL) AND (viewer_policy_binding_generation IS NULL)) OR ((viewer_policy_team_id IS NOT NULL) AND (viewer_policy_team_generation IS NOT NULL) AND (viewer_policy_team_generation > 0) AND (viewer_policy_membership_generation IS NOT NULL) AND (viewer_policy_membership_generation > 0) AND (viewer_policy_binding_generation IS NOT NULL) AND (viewer_policy_binding_generation > 0)))),
    CONSTRAINT browser_access_sessions_pkey PRIMARY KEY (grant_id),
    CONSTRAINT browser_access_sessions_token_hash_key UNIQUE (token_hash)
);
CREATE INDEX browser_access_sessions_expiry ON paperboat.browser_access_sessions USING btree (expires_at, grant_id) WHERE (revoked_at IS NULL);
CREATE INDEX browser_access_sessions_resource ON paperboat.browser_access_sessions USING btree (resource_kind, resource_id, hostname) WHERE (revoked_at IS NULL);

CREATE TABLE paperboat.browser_access_transactions (
    transaction_id text NOT NULL,
    state_hash bytea NOT NULL,
    hostname text NOT NULL,
    return_path text NOT NULL,
    account_id text,
    resource_kind text,
    resource_id text,
    resource_generation bigint,
    preview_owner_session_id text,
    owner_account_id text,
    access_mode text,
    team_id text,
    team_generation bigint,
    membership_generation bigint,
    binding_generation bigint,
    grant_generation bigint,
    trusted_session_id text,
    trusted_session_version bigint,
    trusted_session_expires_at timestamp with time zone,
    handoff_hash bytea,
    handoff_expires_at timestamp with time zone,
    issued_at timestamp with time zone,
    redeemed_at timestamp with time zone,
    created_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    route_id text,
    viewer_policy_generation bigint,
    viewer_policy_team_id text,
    viewer_policy_team_generation bigint,
    viewer_policy_membership_generation bigint,
    viewer_policy_binding_generation bigint,
    denied boolean DEFAULT false NOT NULL,
    owner_fingerprint text,
    CONSTRAINT browser_access_transactions_access_mode_check CHECK ((access_mode = ANY (ARRAY['private'::text, 'team'::text]))),
    CONSTRAINT browser_access_transactions_binding_generation_check CHECK ((binding_generation > 0)),
    CONSTRAINT browser_access_transactions_check CHECK ((expires_at > created_at)),
    CONSTRAINT browser_access_transactions_check1 CHECK (((issued_at IS NULL) = (account_id IS NULL))),
    CONSTRAINT browser_access_transactions_check2 CHECK (((issued_at IS NULL) OR ((resource_id IS NOT NULL) AND (handoff_hash IS NOT NULL) AND (handoff_expires_at > issued_at)))),
    CONSTRAINT browser_access_transactions_grant_generation_check CHECK ((grant_generation > 0)),
    CONSTRAINT browser_access_transactions_handoff_hash_check CHECK (((handoff_hash IS NULL) OR (octet_length(handoff_hash) = 32))),
    CONSTRAINT browser_access_transactions_hostname_check CHECK (((hostname = lower(hostname)) AND (hostname !~ '[:/\\\\[:cntrl:]]'::text))),
    CONSTRAINT browser_access_transactions_membership_generation_check CHECK ((membership_generation > 0)),
    CONSTRAINT browser_access_transactions_resource_generation_check CHECK ((resource_generation > 0)),
    CONSTRAINT browser_access_transactions_resource_kind_check CHECK ((resource_kind = ANY (ARRAY['preview'::text, 'tunnel'::text, 'lazy_policy'::text, 'machine_service_pending'::text]))),
    CONSTRAINT browser_access_transactions_return_path_check CHECK ((octet_length(return_path) BETWEEN 1 AND 2048)),
    CONSTRAINT browser_access_transactions_state_hash_check CHECK ((octet_length(state_hash) = 32)),
    CONSTRAINT browser_access_transactions_team_generation_check CHECK ((team_generation > 0)),
    CONSTRAINT browser_access_transactions_trusted_session_version_check CHECK ((trusted_session_version > 0)),
    CONSTRAINT browser_access_transactions_viewer_policy_generation_check CHECK (((viewer_policy_generation IS NULL) OR (viewer_policy_generation >= 0))),
    CONSTRAINT browser_access_transactions_viewer_policy_team_authority_check CHECK ((((viewer_policy_team_id IS NULL) AND (viewer_policy_team_generation IS NULL) AND (viewer_policy_membership_generation IS NULL) AND (viewer_policy_binding_generation IS NULL)) OR ((viewer_policy_team_id IS NOT NULL) AND (viewer_policy_team_generation IS NOT NULL) AND (viewer_policy_team_generation > 0) AND (viewer_policy_membership_generation IS NOT NULL) AND (viewer_policy_membership_generation > 0) AND (viewer_policy_binding_generation IS NOT NULL) AND (viewer_policy_binding_generation > 0)))),
    CONSTRAINT browser_access_transactions_handoff_hash_key UNIQUE (handoff_hash)
);
ALTER TABLE paperboat.browser_access_transactions
    ADD CONSTRAINT browser_access_transactions_pkey PRIMARY KEY (transaction_id);
CREATE INDEX browser_access_transactions_expiry ON paperboat.browser_access_transactions USING btree (expires_at, transaction_id);
CREATE INDEX browser_access_transactions_resource ON paperboat.browser_access_transactions USING btree (resource_kind, resource_id, expires_at);

CREATE TABLE paperboat.browser_viewer_policies (
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    owner_account_id text NOT NULL,
    audience text NOT NULL,
    team_id text,
    allowed_emails text[] DEFAULT '{}'::text[] NOT NULL,
    email_domain text,
    generation bigint DEFAULT 1 NOT NULL,
    updated_by_account text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT browser_viewer_policies_allowed_emails_check CHECK ((cardinality(allowed_emails) <= 100)),
    CONSTRAINT browser_viewer_policies_audience_check CHECK ((audience = ANY (ARRAY['owner'::text, 'team'::text, 'specific_emails'::text, 'email_domain'::text, 'public'::text]))),
    CONSTRAINT browser_viewer_policies_email_domain_check CHECK (((email_domain IS NULL) OR ((email_domain = lower(email_domain)) AND (email_domain !~ '[^a-z0-9.-]'::text) AND (email_domain !~ '(^[.-]|[.-]$|\.\.)'::text)))),
    CONSTRAINT browser_viewer_policies_generation_check CHECK ((generation > 0)),
    CONSTRAINT browser_viewer_policies_resource_kind_check CHECK ((resource_kind = ANY (ARRAY['preview'::text, 'tunnel'::text]))),
    CONSTRAINT browser_viewer_policies_selectors_check CHECK ((((audience = ANY (ARRAY['owner'::text, 'public'::text])) AND (team_id IS NULL) AND (cardinality(allowed_emails) = 0) AND (email_domain IS NULL)) OR ((audience = 'team'::text) AND (team_id IS NOT NULL) AND (cardinality(allowed_emails) = 0) AND (email_domain IS NULL)) OR ((audience = 'specific_emails'::text) AND (team_id IS NULL) AND (cardinality(allowed_emails) > 0) AND (email_domain IS NULL)) OR ((audience = 'email_domain'::text) AND (team_id IS NULL) AND (cardinality(allowed_emails) = 0) AND (email_domain IS NOT NULL))))
);
CREATE INDEX browser_viewer_policies_team ON paperboat.browser_viewer_policies USING btree (team_id) WHERE ((resource_kind = 'tunnel'::text) AND (team_id IS NOT NULL));
ALTER TABLE paperboat.browser_viewer_policies
    ADD CONSTRAINT browser_viewer_policies_pkey PRIMARY KEY (resource_kind, resource_id);

CREATE TABLE paperboat.control_route_operations (
    operation_key text NOT NULL,
    operation_type text NOT NULL,
    request_hash bytea NOT NULL,
    route_id text NOT NULL,
    result_revision bigint,
    result jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_route_operations_operation_key_check CHECK ((length(TRIM(BOTH FROM operation_key)) BETWEEN 1 AND 256)),
    CONSTRAINT control_route_operations_operation_type_check CHECK ((operation_type = ANY (ARRAY['create'::text, 'transition'::text]))),
    CONSTRAINT control_route_operations_pkey PRIMARY KEY (operation_key)
);
CREATE INDEX control_route_operations_created ON paperboat.control_route_operations USING btree (created_at);

CREATE TABLE paperboat.control_routes (
    id text NOT NULL,
    environment_id text NOT NULL,
    kind text NOT NULL,
    public_host text NOT NULL,
    target_host text NOT NULL,
    target_port integer NOT NULL,
    desired_revision bigint DEFAULT 1 NOT NULL,
    desired_state text DEFAULT 'attached'::text NOT NULL,
    applied_revision bigint DEFAULT 0 NOT NULL,
    applied_node_id text,
    applied_generation bigint,
    drain_deadline timestamp with time zone,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    connector_id text DEFAULT 'runtime'::text NOT NULL,
    managed_public_host text,
    CONSTRAINT control_routes_desired_revision_check CHECK ((desired_revision > 0)),
    CONSTRAINT control_routes_desired_state_check CHECK ((desired_state = ANY (ARRAY['attached'::text, 'detaching'::text, 'detached'::text, 'replacing'::text]))),
    CONSTRAINT control_routes_kind_check CHECK ((kind = ANY (ARRAY['runtime_https_wss'::text, 'preview_public_https_wss'::text]))),
    CONSTRAINT control_routes_target_host_check CHECK ((target_host = ANY (ARRAY['127.0.0.1'::text, '::1'::text]))),
    CONSTRAINT control_routes_target_port_check CHECK ((target_port BETWEEN 1 AND 65535)),
    CONSTRAINT control_routes_pkey PRIMARY KEY (id),
    CONSTRAINT control_routes_public_host_key UNIQUE (public_host)
);
CREATE INDEX control_routes_environment ON paperboat.control_routes USING btree (environment_id, desired_state);
CREATE INDEX control_routes_detached ON paperboat.control_routes USING btree (updated_at) WHERE (desired_state = 'detached'::text);

CREATE TABLE paperboat.dns_records (
    id text NOT NULL,
    zone text NOT NULL,
    name text NOT NULL,
    type text NOT NULL,
    value text NOT NULL,
    owner_id text NOT NULL,
    generation bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    added_at timestamp with time zone,
    kept_at timestamp with time zone,
    CONSTRAINT dns_records_generation_check CHECK ((generation > 0)),
    CONSTRAINT dns_records_type_check CHECK ((type = ANY (ARRAY['A'::text, 'AAAA'::text, 'CNAME'::text, 'TXT'::text]))),
    CONSTRAINT dns_records_pkey PRIMARY KEY (id),
    CONSTRAINT dns_records_name_type_value_key UNIQUE (name, type, value)
);
CREATE INDEX dns_records_owner ON paperboat.dns_records USING btree (owner_id, created_at);

CREATE TABLE paperboat.endpoint_edge_assignments (
    route_id text NOT NULL,
    endpoint_id text NOT NULL,
    edge_node_id text NOT NULL,
    edge_process_epoch text NOT NULL,
    carrier_session_id text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    desired text DEFAULT 'active'::text NOT NULL,
    observed_ready boolean DEFAULT false NOT NULL,
    observed_at timestamp with time zone,
    changed_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    previous_carrier_session_id text,
    previous_generation bigint,
    CONSTRAINT endpoint_edge_assignments_check CHECK (((desired = 'active'::text) OR (NOT observed_ready))),
    CONSTRAINT endpoint_edge_assignments_desired_check CHECK ((desired = ANY (ARRAY['active'::text, 'removed'::text]))),
    CONSTRAINT endpoint_edge_assignments_generation_check CHECK ((generation > 0)),
    CONSTRAINT endpoint_edge_assignments_pkey PRIMARY KEY (route_id, edge_node_id)
);
CREATE INDEX endpoint_edge_assignments_edge ON paperboat.endpoint_edge_assignments USING btree (edge_node_id) WHERE (desired = 'active'::text);
CREATE INDEX endpoint_edge_assignments_endpoint ON paperboat.endpoint_edge_assignments USING btree (endpoint_id);
CREATE INDEX endpoint_edge_assignments_changed ON paperboat.endpoint_edge_assignments USING btree (edge_node_id, edge_process_epoch, changed_at);
CREATE INDEX endpoint_edge_assignments_carrier_ready ON paperboat.endpoint_edge_assignments USING btree (carrier_session_id) WHERE observed_ready;

CREATE TABLE paperboat.endpoint_routes (
    id text NOT NULL,
    endpoint_id text NOT NULL,
    hostname text NOT NULL,
    protocol text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    tunnel_route_id text,
    CONSTRAINT endpoint_routes_hostname_check CHECK ((hostname ~ '^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$'::text)),
    CONSTRAINT endpoint_routes_id_check CHECK ((id ~ '^[A-Za-z0-9_-]{3,128}$'::text)),
    CONSTRAINT endpoint_routes_protocol_check CHECK ((protocol = ANY (ARRAY['http'::text, 'ws'::text, 'tcp'::text, 'udp'::text, 'tls'::text, 'private_tcp'::text]))),
    CONSTRAINT endpoint_routes_revision_check CHECK ((revision > 0)),
    CONSTRAINT endpoint_routes_pkey PRIMARY KEY (id)
);
CREATE INDEX endpoint_routes_endpoint ON paperboat.endpoint_routes USING btree (endpoint_id);
ALTER TABLE paperboat.endpoint_routes
    ADD CONSTRAINT endpoint_routes_tunnel_route_id_key UNIQUE (tunnel_route_id);
CREATE INDEX endpoint_routes_hostname ON paperboat.endpoint_routes USING btree (hostname);

CREATE TABLE paperboat.endpoints (
    id text NOT NULL,
    kind text NOT NULL,
    account_id text NOT NULL,
    owner_team_id text,
    agent_machine_id text NOT NULL,
    access_mode text NOT NULL,
    lifetime text NOT NULL,
    preview_lease_id text,
    desired_state text DEFAULT 'active'::text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    tunnel_id text,
    CONSTRAINT endpoints_access_mode_check CHECK ((access_mode = ANY (ARRAY['public'::text, 'private'::text, 'team'::text]))),
    CONSTRAINT endpoints_check CHECK (((kind = 'preview'::text) = (lifetime = 'lease'::text))),
    CONSTRAINT endpoints_check1 CHECK (((kind = 'preview'::text) = (preview_lease_id IS NOT NULL))),
    CONSTRAINT endpoints_desired_state_check CHECK ((desired_state = ANY (ARRAY['active'::text, 'removed'::text]))),
    CONSTRAINT endpoints_generation_check CHECK ((generation > 0)),
    CONSTRAINT endpoints_id_check CHECK ((id ~ '^[A-Za-z0-9_-]{3,128}$'::text)),
    CONSTRAINT endpoints_kind_check CHECK ((kind = ANY (ARRAY['preview'::text, 'tunnel'::text]))),
    CONSTRAINT endpoints_lifetime_check CHECK ((lifetime = ANY (ARRAY['lease'::text, 'persistent'::text]))),
    CONSTRAINT endpoints_tunnel_kind CHECK (((kind = 'tunnel'::text) = (tunnel_id IS NOT NULL))),
    CONSTRAINT endpoints_pkey PRIMARY KEY (id),
    CONSTRAINT endpoints_preview_lease_id_key UNIQUE (preview_lease_id)
);
CREATE INDEX endpoints_agent ON paperboat.endpoints USING btree (agent_machine_id) WHERE (desired_state = 'active'::text);
ALTER TABLE paperboat.endpoints
    ADD CONSTRAINT endpoints_tunnel_id_key UNIQUE (tunnel_id);
CREATE INDEX endpoints_by_agent ON paperboat.endpoints USING btree (agent_machine_id);
CREATE INDEX endpoints_active_tunnel ON paperboat.endpoints USING btree (tunnel_id) WHERE ((kind = 'tunnel'::text) AND (desired_state = 'active'::text));
CREATE INDEX endpoints_account ON paperboat.endpoints USING btree (account_id);
CREATE INDEX endpoints_owner_team ON paperboat.endpoints USING btree (owner_team_id) WHERE (owner_team_id IS NOT NULL);
CREATE INDEX endpoints_openable_by_agent ON paperboat.endpoints USING btree (agent_machine_id) WHERE ((kind = 'tunnel'::text) OR (access_mode <> 'public'::text));

CREATE TABLE paperboat.inspector_credentials (
    credential_id text NOT NULL,
    token_hash bytea NOT NULL,
    account_id text NOT NULL,
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    route_id text NOT NULL,
    action text NOT NULL,
    resource_generation bigint NOT NULL,
    route_generation bigint NOT NULL,
    target_generation bigint NOT NULL,
    owner_account_id text NOT NULL,
    team_id text,
    team_generation bigint,
    membership_generation bigint,
    binding_generation bigint,
    grant_generation bigint,
    issued_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    native_cli_session_id text,
    native_machine_id text,
    native_machine_generation bigint,
    renewed_at timestamp with time zone,
    CONSTRAINT inspector_credentials_action_check CHECK ((action = ANY (ARRAY['inspect'::text, 'replay'::text]))),
    CONSTRAINT inspector_credentials_check CHECK (((expires_at > issued_at) AND (expires_at <= (COALESCE(renewed_at, issued_at) + '00:05:00'::interval)))),
    CONSTRAINT inspector_credentials_check1 CHECK (((team_id IS NULL) OR ((team_id IS NOT NULL) AND (team_generation > 0) AND (membership_generation > 0) AND (binding_generation > 0) AND (grant_generation > 0)))),
    CONSTRAINT inspector_credentials_native_machine_generation_check CHECK ((native_machine_generation > 0)),
    CONSTRAINT inspector_credentials_resource_generation_check CHECK ((resource_generation > 0)),
    CONSTRAINT inspector_credentials_resource_kind_check CHECK ((resource_kind = ANY (ARRAY['preview'::text, 'tunnel'::text]))),
    CONSTRAINT inspector_credentials_route_generation_check CHECK ((route_generation > 0)),
    CONSTRAINT inspector_credentials_target_generation_check CHECK ((target_generation > 0)),
    CONSTRAINT inspector_credentials_token_hash_check CHECK ((octet_length(token_hash) = 32)),
    CONSTRAINT inspector_credentials_pkey PRIMARY KEY (credential_id),
    CONSTRAINT inspector_credentials_token_hash_key UNIQUE (token_hash)
);
CREATE INDEX inspector_credentials_account ON paperboat.inspector_credentials USING btree (account_id, expires_at) WHERE (revoked_at IS NULL);
CREATE INDEX inspector_credentials_expiry ON paperboat.inspector_credentials USING btree (expires_at, credential_id) WHERE (revoked_at IS NULL);
CREATE INDEX inspector_native_cli ON paperboat.inspector_credentials USING btree (native_cli_session_id) WHERE (revoked_at IS NULL);
CREATE INDEX inspector_native_machine ON paperboat.inspector_credentials USING btree (native_machine_id) WHERE (revoked_at IS NULL);
CREATE INDEX inspector_credentials_resource ON paperboat.inspector_credentials USING btree (resource_id) WHERE (revoked_at IS NULL);

CREATE TABLE paperboat.lazy_access_policies (
    id text NOT NULL,
    hostname text NOT NULL,
    account_id text NOT NULL,
    environment_id text NOT NULL,
    machine_id text NOT NULL,
    installation_generation bigint NOT NULL,
    generation bigint NOT NULL,
    target_scheme text NOT NULL,
    target_address text NOT NULL,
    access_mode text NOT NULL,
    ownership_mode text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    deleted_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    authorization_source text DEFAULT 'explicit'::text NOT NULL,
    CONSTRAINT lazy_access_policies_access_mode_check CHECK ((access_mode = ANY (ARRAY['private'::text, 'team'::text]))),
    CONSTRAINT lazy_access_policies_authorization_source_check CHECK ((authorization_source = ANY (ARRAY['explicit'::text, 'machine_service'::text]))),
    CONSTRAINT lazy_access_policies_generation_check CHECK ((generation > 0)),
    CONSTRAINT lazy_access_policies_hostname_check CHECK (((hostname = lower(hostname)) AND (hostname !~ '[:/\\\\[:cntrl:]]'::text))),
    CONSTRAINT lazy_access_policies_installation_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT lazy_access_policies_ownership_mode_check CHECK ((ownership_mode = 'persistent_port'::text)),
    CONSTRAINT lazy_access_policies_target_address_check CHECK ((octet_length(target_address) BETWEEN 1 AND 512)),
    CONSTRAINT lazy_access_policies_target_scheme_check CHECK ((target_scheme = ANY (ARRAY['http'::text, 'https'::text, 'h2c'::text]))),
    CONSTRAINT lazy_access_policies_id_account_id_key UNIQUE (id, account_id)
);
ALTER TABLE paperboat.lazy_access_policies
    ADD CONSTRAINT lazy_access_policies_pkey PRIMARY KEY (id);
CREATE UNIQUE INDEX lazy_access_policies_active_target ON paperboat.lazy_access_policies USING btree (environment_id, target_scheme, target_address) WHERE (deleted_at IS NULL);
CREATE INDEX lazy_access_policies_environment_active ON paperboat.lazy_access_policies USING btree (environment_id, id) WHERE (deleted_at IS NULL);
CREATE UNIQUE INDEX lazy_access_policies_live_hostname_unique ON paperboat.lazy_access_policies USING btree (hostname) WHERE (deleted_at IS NULL);

CREATE TABLE paperboat.lazy_activation_waiters (
    waiter_id text NOT NULL,
    activation_id text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT lazy_activation_waiters_pkey PRIMARY KEY (waiter_id)
);
CREATE INDEX lazy_activation_waiters_expiry ON paperboat.lazy_activation_waiters USING btree (expires_at);

CREATE TABLE paperboat.lazy_activations (
    policy_id text NOT NULL,
    policy_generation bigint NOT NULL,
    boot_id text NOT NULL,
    activation_id text NOT NULL,
    deadline timestamp with time zone NOT NULL,
    preview_id text,
    state text NOT NULL,
    error_code text DEFAULT ''::text NOT NULL,
    cooldown_until timestamp with time zone NOT NULL,
    owner_session_id text NOT NULL,
    tunnel_id text,
    CONSTRAINT lazy_activations_owner_session_id_check CHECK ((owner_session_id ~ '^session_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'::text)),
    CONSTRAINT lazy_activations_policy_generation_check CHECK ((policy_generation > 0)),
    CONSTRAINT lazy_activations_state_check CHECK ((state = ANY (ARRAY['running'::text, 'ready'::text, 'failed'::text]))),
    CONSTRAINT lazy_activations_activation_id_key UNIQUE (activation_id)
);
ALTER TABLE paperboat.lazy_activations
    ADD CONSTRAINT lazy_activations_pkey PRIMARY KEY (policy_id);
CREATE INDEX lazy_activations_tunnel ON paperboat.lazy_activations USING btree (tunnel_id);

CREATE TABLE paperboat.lazy_runtime_owners (
    machine_id text NOT NULL,
    account_id text NOT NULL,
    installation_generation bigint NOT NULL,
    boot_id text NOT NULL,
    started_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT lazy_runtime_owners_boot_id_check CHECK ((length(boot_id) BETWEEN 16 AND 64)),
    CONSTRAINT lazy_runtime_owners_installation_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT lazy_runtime_owners_pkey PRIMARY KEY (machine_id)
)
WITH (autovacuum_analyze_threshold='5000', autovacuum_analyze_scale_factor='1', autovacuum_vacuum_threshold='2000');

CREATE TABLE paperboat.managed_hostnames (
    hostname text NOT NULL,
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    port integer DEFAULT 0 NOT NULL,
    domain text NOT NULL,
    machine_id text,
    CONSTRAINT managed_hostnames_check CHECK ((((resource_kind = 'machine'::text) AND ((machine_id IS NULL) OR (machine_id = resource_id)) AND (port BETWEEN 1 AND 65535)) OR ((resource_kind <> 'machine'::text) AND (machine_id IS NULL) AND (port = 0)))),
    CONSTRAINT managed_hostnames_hostname_check CHECK (((hostname = lower(hostname)) AND (hostname ~ '^[a-z0-9-]+[.][a-z0-9.-]+$'::text))),
    CONSTRAINT managed_hostnames_resource_kind_check CHECK ((resource_kind = ANY (ARRAY['tunnel'::text, 'preview'::text, 'machine'::text]))),
    CONSTRAINT managed_hostnames_pkey PRIMARY KEY (hostname)
);
CREATE UNIQUE INDEX managed_hostnames_owner ON paperboat.managed_hostnames USING btree (resource_kind, resource_id, port, domain) WHERE (resource_kind <> 'tunnel'::text);
CREATE INDEX managed_hostnames_tunnel ON paperboat.managed_hostnames USING btree (resource_id) WHERE (resource_kind = 'tunnel'::text);

CREATE TABLE paperboat.preview_domains (
    id text NOT NULL,
    account_id text NOT NULL,
    preview_id text NOT NULL,
    preview_generation bigint NOT NULL,
    hostname text NOT NULL,
    match_type text NOT NULL,
    ownership_challenge_reference text NOT NULL,
    dns_target text NOT NULL,
    observed_records jsonb DEFAULT '[]'::jsonb NOT NULL,
    dns_provider text DEFAULT 'generic'::text NOT NULL,
    expected_records jsonb DEFAULT '[]'::jsonb NOT NULL,
    dns_last_checked_at timestamp with time zone,
    dns_next_check_at timestamp with time zone DEFAULT now() NOT NULL,
    dns_ttl_seconds integer,
    verification_attempts integer DEFAULT 0 NOT NULL,
    certificate_strategy text DEFAULT 'managed'::text NOT NULL,
    certificate_reference text,
    certificate_state text DEFAULT 'pending'::text NOT NULL,
    certificate_expires_at timestamp with time zone,
    certificate_renewal_attempted_at timestamp with time zone,
    certificate_failure_code text,
    caa_state text DEFAULT 'unknown'::text NOT NULL,
    conflict_state text DEFAULT 'clear'::text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_at timestamp with time zone,
    quarantine_until timestamp with time zone,
    workspace_domain_id text,
    CONSTRAINT preview_domains_caa_state_check CHECK ((caa_state = ANY (ARRAY['unknown'::text, 'ready'::text, 'blocked'::text, 'not_applicable'::text]))),
    CONSTRAINT preview_domains_certificate_state_check CHECK ((certificate_state = ANY (ARRAY['pending'::text, 'issuing'::text, 'ready'::text, 'renewing'::text, 'failed'::text, 'expired'::text, 'revoked'::text, 'not_applicable'::text]))),
    CONSTRAINT preview_domains_certificate_strategy_check CHECK ((certificate_strategy = ANY (ARRAY['managed'::text, 'provided_reference'::text, 'on_demand_leaf'::text, 'none'::text]))),
    CONSTRAINT preview_domains_check CHECK (((preview_generation > 0) AND (generation > 0))),
    CONSTRAINT preview_domains_check1 CHECK ((((match_type = 'exact'::text) AND (hostname !~ '^[*][.]'::text)) OR ((match_type = 'one_label_wildcard'::text) AND (hostname ~ '^[*][.][a-z0-9]'::text)))),
    CONSTRAINT preview_domains_check2 CHECK (((certificate_strategy = 'none'::text) = (certificate_state = 'not_applicable'::text))),
    CONSTRAINT preview_domains_check3 CHECK (((conflict_state = 'quarantined'::text) = (quarantine_until IS NOT NULL))),
    CONSTRAINT preview_domains_check4 CHECK (((deleted_at IS NULL) OR ((conflict_state = 'quarantined'::text) AND (quarantine_until IS NOT NULL)))),
    CONSTRAINT preview_domains_conflict_state_check CHECK ((conflict_state = ANY (ARRAY['clear'::text, 'conflicted'::text, 'quarantined'::text]))),
    CONSTRAINT preview_domains_dns_provider_check CHECK ((dns_provider = ANY (ARRAY['generic'::text, 'cloudflare'::text, 'route53'::text, 'google_cloud_dns'::text, 'digitalocean'::text, 'namecheap'::text]))),
    CONSTRAINT preview_domains_dns_ttl_seconds_check CHECK (((dns_ttl_seconds IS NULL) OR (dns_ttl_seconds BETWEEN 30 AND 86400))),
    CONSTRAINT preview_domains_expected_records_check CHECK ((jsonb_typeof(expected_records) = 'array'::text)),
    CONSTRAINT preview_domains_hostname_check CHECK (((hostname = btrim(hostname)) AND (hostname = lower(hostname)) AND (hostname !~ '[.]$'::text))),
    CONSTRAINT preview_domains_live_has_workspace_domain CHECK (((workspace_domain_id IS NOT NULL) OR (deleted_at IS NOT NULL))),
    CONSTRAINT preview_domains_observed_records_check CHECK ((jsonb_typeof(observed_records) = 'array'::text)),
    CONSTRAINT preview_domains_verification_attempts_check CHECK ((verification_attempts >= 0)),
    CONSTRAINT preview_domains_pkey PRIMARY KEY (id)
);
CREATE INDEX preview_domains_certificate_due ON paperboat.preview_domains USING btree (certificate_expires_at, id) WHERE ((deleted_at IS NULL) AND (certificate_state = ANY (ARRAY['pending'::text, 'issuing'::text, 'ready'::text, 'renewing'::text, 'failed'::text])));
CREATE UNIQUE INDEX preview_domains_live_hostname_unique ON paperboat.preview_domains USING btree (hostname) WHERE (deleted_at IS NULL);
CREATE UNIQUE INDEX preview_domains_preview_hostname_live_unique ON paperboat.preview_domains USING btree (preview_id, hostname) WHERE (deleted_at IS NULL);
CREATE INDEX preview_domains_quarantine_due ON paperboat.preview_domains USING btree (quarantine_until, hostname, id) WHERE ((deleted_at IS NOT NULL) AND (conflict_state = 'quarantined'::text));
CREATE INDEX preview_domains_workspace_domain ON paperboat.preview_domains USING btree (workspace_domain_id) WHERE (deleted_at IS NULL);
CREATE INDEX preview_domains_deleted ON paperboat.preview_domains USING btree (deleted_at) WHERE (deleted_at IS NOT NULL);
CREATE INDEX preview_domains_preview ON paperboat.preview_domains USING btree (preview_id, certificate_state, hostname, id);

CREATE TABLE paperboat.preview_handovers (
    preview_id text NOT NULL,
    tunnel_id text NOT NULL,
    policy_generation bigint NOT NULL,
    tunnel_policy_generation bigint DEFAULT 1 NOT NULL,
    created_xid bigint DEFAULT ((pg_current_xact_id())::text)::bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    ends_at timestamp with time zone,
    CONSTRAINT preview_handovers_policy_generation_check CHECK ((policy_generation > 0)),
    CONSTRAINT preview_handovers_tunnel_policy_generation_check CHECK ((tunnel_policy_generation > 0)),
    CONSTRAINT preview_handovers_pkey PRIMARY KEY (preview_id),
    CONSTRAINT preview_handovers_tunnel_id_key UNIQUE (tunnel_id)
);

CREATE TABLE paperboat.preview_lease_create_operations (
    account_id text NOT NULL,
    preview_id text NOT NULL,
    operation_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    slot smallint DEFAULT 0 NOT NULL,
    CONSTRAINT preview_lease_create_operations_slot_check CHECK ((slot = ANY (ARRAY[0, 1]))),
    CONSTRAINT preview_lease_create_operatio_account_id_preview_id_operati_key UNIQUE (account_id, preview_id, operation_id),
    CONSTRAINT preview_lease_create_operations_account_id_operation_id_key UNIQUE (account_id, operation_id)
);
ALTER TABLE paperboat.preview_lease_create_operations
    ADD CONSTRAINT preview_lease_create_operations_pkey PRIMARY KEY (account_id, preview_id, slot);

CREATE TABLE paperboat.preview_leases (
    id text NOT NULL,
    endpoint text NOT NULL,
    account_id text NOT NULL,
    actor_id text NOT NULL,
    owner_machine_id text NOT NULL,
    owner_session_id text NOT NULL,
    target_scheme text NOT NULL,
    target_address text NOT NULL,
    access_mode text DEFAULT 'public'::text NOT NULL,
    lease_deadline timestamp with time zone NOT NULL,
    user_deadline timestamp with time zone,
    allocation_state text DEFAULT 'pending'::text NOT NULL,
    edge_state text DEFAULT 'pending'::text NOT NULL,
    origin_state text DEFAULT 'unknown'::text NOT NULL,
    terminal_state text DEFAULT 'active'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    ready_at timestamp with time zone,
    last_renewed_at timestamp with time zone DEFAULT now() NOT NULL,
    stopped_at timestamp with time zone,
    generation bigint DEFAULT 1 NOT NULL,
    owner_last_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    owner_session_kind text NOT NULL,
    owner_team_id text,
    host_header text,
    CONSTRAINT preview_leases_access_mode_check CHECK ((access_mode = ANY (ARRAY['public'::text, 'private'::text, 'team'::text]))),
    CONSTRAINT preview_leases_allocation_state_check CHECK ((allocation_state = ANY (ARRAY['pending'::text, 'ready'::text, 'failed'::text, 'released'::text]))),
    CONSTRAINT preview_leases_check CHECK ((lease_deadline > created_at)),
    CONSTRAINT preview_leases_check1 CHECK (((user_deadline IS NULL) OR (user_deadline >= created_at))),
    CONSTRAINT preview_leases_check2 CHECK (((terminal_state = 'active'::text) = (stopped_at IS NULL))),
    CONSTRAINT preview_leases_edge_state_check CHECK ((edge_state = ANY (ARRAY['pending'::text, 'ready'::text, 'degraded'::text, 'down'::text, 'released'::text]))),
    CONSTRAINT preview_leases_endpoint_check CHECK ((endpoint ~ '^https://[a-z0-9.-]+$'::text)),
    CONSTRAINT preview_leases_generation_positive CHECK ((generation > 0)),
    CONSTRAINT preview_leases_host_header_check CHECK (((host_header IS NULL) OR ((length(host_header) BETWEEN 1 AND 253) AND (target_scheme = ANY (ARRAY['http'::text, 'https'::text, 'h2c'::text]))))),
    CONSTRAINT preview_leases_origin_state_check CHECK ((origin_state = ANY (ARRAY['unknown'::text, 'ready'::text, 'degraded'::text, 'down'::text]))),
    CONSTRAINT preview_leases_owner_session_kind_check CHECK ((owner_session_kind = ANY (ARRAY['local_lease'::text, 'foreground'::text, 'lazy_runtime'::text]))),
    CONSTRAINT preview_leases_target_address_check CHECK ((length(TRIM(BOTH FROM target_address)) BETWEEN 1 AND 512)),
    CONSTRAINT preview_leases_target_scheme_v1_check CHECK ((target_scheme = ANY (ARRAY['http'::text, 'https'::text, 'h2c'::text, 'unix'::text, 'tcp'::text, 'file'::text]))),
    CONSTRAINT preview_leases_terminal_state_check CHECK ((terminal_state = ANY (ARRAY['active'::text, 'stopped'::text, 'expired'::text, 'owner_lost'::text, 'failed'::text]))),
    CONSTRAINT preview_leases_id_account_unique UNIQUE (id, account_id)
);
ALTER TABLE paperboat.preview_leases
    ADD CONSTRAINT preview_leases_pkey PRIMARY KEY (id);
CREATE INDEX preview_leases_account_state ON paperboat.preview_leases USING btree (account_id, terminal_state, created_at DESC, id);
CREATE INDEX preview_leases_expiry ON paperboat.preview_leases USING btree (LEAST(lease_deadline, COALESCE(user_deadline, lease_deadline)), id) WHERE (terminal_state = 'active'::text);
CREATE INDEX preview_leases_owner ON paperboat.preview_leases USING btree (owner_machine_id, owner_session_id, terminal_state, lease_deadline, id);
CREATE INDEX preview_leases_owner_heartbeat ON paperboat.preview_leases USING btree (owner_last_seen_at, id) WHERE (terminal_state = 'active'::text);
CREATE UNIQUE INDEX preview_leases_endpoint_reserved ON paperboat.preview_leases USING btree (endpoint) WHERE ((terminal_state = 'active'::text) OR (owner_session_kind <> 'lazy_runtime'::text));
CREATE INDEX preview_leases_owner_team ON paperboat.preview_leases USING btree (owner_team_id) WHERE (owner_team_id IS NOT NULL);
CREATE INDEX preview_leases_ended ON paperboat.preview_leases USING btree (stopped_at) WHERE (terminal_state <> 'active'::text);
CREATE INDEX preview_leases_active_by_owner ON paperboat.preview_leases USING btree (owner_machine_id, lease_deadline) WHERE (terminal_state = 'active'::text);

CREATE TABLE paperboat.publication_blocks (
    hostname text NOT NULL,
    blocked boolean NOT NULL,
    legal boolean DEFAULT false NOT NULL,
    reason text NOT NULL,
    account_id text,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT publication_blocks_hostname_check CHECK ((char_length(hostname) BETWEEN 1 AND 253)),
    CONSTRAINT publication_blocks_reason_check CHECK ((char_length(reason) BETWEEN 1 AND 512)),
    CONSTRAINT publication_blocks_version_check CHECK ((version > 0)),
    CONSTRAINT publication_blocks_pkey PRIMARY KEY (hostname)
);
CREATE INDEX publication_blocks_blocked ON paperboat.publication_blocks USING btree (hostname) WHERE blocked;

CREATE TABLE paperboat.runtime_carrier_attachments (
    route_id text NOT NULL,
    machine_id text NOT NULL,
    account_id text NOT NULL,
    installation_generation bigint NOT NULL,
    worker_generation bigint NOT NULL,
    process_id text NOT NULL,
    generation bigint NOT NULL,
    edge_node_id text NOT NULL,
    edge_process_epoch text NOT NULL,
    public_identity_key text NOT NULL,
    route_revision bigint NOT NULL,
    session_id text NOT NULL,
    admission jsonb NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    ready boolean DEFAULT false NOT NULL,
    observed_at timestamp with time zone,
    active boolean DEFAULT false NOT NULL,
    preview_session_id text NOT NULL,
    agent_capabilities text[] DEFAULT '{}'::text[] NOT NULL,
    previous_admission jsonb,
    previous_until timestamp with time zone,
    attached_at timestamp with time zone DEFAULT now() NOT NULL,
    ever_ready boolean DEFAULT false NOT NULL,
    drain_until timestamp with time zone,
    lease_session_id text,
    CONSTRAINT runtime_carrier_attachments_agent_capabilities_check CHECK ((agent_capabilities <@ ARRAY['endpoints'::text, 'tunnel_endpoints'::text])),
    CONSTRAINT runtime_carrier_attachments_generation_check CHECK ((generation > 0)),
    CONSTRAINT runtime_carrier_attachments_installation_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT runtime_carrier_attachments_preview_session_id_check CHECK ((preview_session_id ~ '^session_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'::text)),
    CONSTRAINT runtime_carrier_attachments_route_revision_check CHECK ((route_revision > 0)),
    CONSTRAINT runtime_carrier_attachments_worker_generation_check CHECK ((worker_generation > 0)),
    CONSTRAINT runtime_carrier_session_identity_check CHECK ((session_id ~ '^session_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'::text))
)
WITH (autovacuum_analyze_threshold='5000', autovacuum_analyze_scale_factor='1', autovacuum_vacuum_threshold='2000');
CREATE INDEX runtime_carrier_attachments_edge ON paperboat.runtime_carrier_attachments USING btree (edge_node_id);
ALTER TABLE paperboat.runtime_carrier_attachments
    ADD CONSTRAINT runtime_carrier_attachments_pkey PRIMARY KEY (route_id, edge_node_id);
CREATE UNIQUE INDEX runtime_carrier_one_active ON paperboat.runtime_carrier_attachments USING btree (route_id) WHERE active;
CREATE INDEX runtime_carrier_attachments_machine ON paperboat.runtime_carrier_attachments USING btree (machine_id);

CREATE TABLE paperboat.tunnel_address_holds (
    hostname text NOT NULL,
    tunnel_id text NOT NULL,
    operation_id text,
    kind text NOT NULL,
    until timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT tunnel_address_holds_hostname_check CHECK (((hostname = lower(hostname)) AND (hostname ~ '^[a-z0-9-]+[.][a-z0-9.-]+$'::text))),
    CONSTRAINT tunnel_address_holds_kind_check CHECK ((kind = ANY (ARRAY['incoming'::text, 'retired'::text, 'released'::text]))),
    CONSTRAINT tunnel_address_holds_pkey PRIMARY KEY (hostname)
);
CREATE UNIQUE INDEX tunnel_address_holds_incoming ON paperboat.tunnel_address_holds USING btree (tunnel_id) WHERE (kind = 'incoming'::text);
CREATE INDEX tunnel_address_holds_kind_until ON paperboat.tunnel_address_holds USING btree (kind, until);

CREATE TABLE paperboat.tunnel_certificate_distribution_actions (
    action_key text NOT NULL,
    edge_node_id text NOT NULL,
    edge_process_epoch text NOT NULL,
    message jsonb NOT NULL,
    master_key_reference text DEFAULT ''::text NOT NULL,
    sealed_certificate bytea,
    sealed_private_key bytea,
    status text,
    code text,
    expires_at timestamp with time zone NOT NULL,
    completed_at timestamp with time zone,
    CONSTRAINT tunnel_certificate_distribution_action_edge_process_epoch_check CHECK ((octet_length(edge_process_epoch) BETWEEN 1 AND 256)),
    CONSTRAINT tunnel_certificate_distribution_actions_action_key_check CHECK ((action_key ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT tunnel_certificate_distribution_actions_check CHECK (((status IS NULL) = (completed_at IS NULL))),
    CONSTRAINT tunnel_certificate_distribution_actions_code_check CHECK (((code IS NULL) OR (octet_length(code) BETWEEN 1 AND 128))),
    CONSTRAINT tunnel_certificate_distribution_actions_edge_node_id_check CHECK ((octet_length(edge_node_id) BETWEEN 1 AND 256)),
    CONSTRAINT tunnel_certificate_distribution_actions_status_check CHECK ((status = ANY (ARRAY['ready'::text, 'active'::text, 'retired'::text, 'revoked'::text, 'failed'::text]))),
    CONSTRAINT tunnel_certificate_distribution_actions_pkey PRIMARY KEY (action_key)
);
CREATE INDEX tunnel_certificate_distribution_actions_pending ON paperboat.tunnel_certificate_distribution_actions USING btree (edge_node_id, edge_process_epoch, action_key) WHERE (status IS NULL);
CREATE INDEX tunnel_certificate_distribution_actions_retention ON paperboat.tunnel_certificate_distribution_actions USING btree (COALESCE(completed_at, expires_at));

CREATE TABLE paperboat.tunnel_certificate_edge_distributions (
    certificate_id text NOT NULL,
    edge_node_id text NOT NULL,
    edge_process_epoch text NOT NULL,
    edge_assignment_generation bigint NOT NULL,
    state text DEFAULT 'staged'::text NOT NULL,
    observed_certificate_generation bigint NOT NULL,
    observed_at timestamp with time zone,
    failure_code text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT tunnel_certificate_edge_dist_observed_certificate_generat_check CHECK ((observed_certificate_generation > 0)),
    CONSTRAINT tunnel_certificate_edge_distri_edge_assignment_generation_check CHECK ((edge_assignment_generation > 0)),
    CONSTRAINT tunnel_certificate_edge_distributions_edge_process_epoch_check CHECK (((length(TRIM(BOTH FROM edge_process_epoch)) >= 8) AND (length(TRIM(BOTH FROM edge_process_epoch)) <= 128) AND (edge_process_epoch ~ '^[A-Za-z0-9_-]+$'::text))),
    CONSTRAINT tunnel_certificate_edge_distributions_state_check CHECK ((state = ANY (ARRAY['staged'::text, 'ready'::text, 'active'::text, 'retired'::text, 'revoked'::text, 'failed'::text]))),
    CONSTRAINT tunnel_certificate_edge_distributions_pkey PRIMARY KEY (certificate_id, edge_node_id, edge_process_epoch)
);
CREATE INDEX tunnel_certificate_edge_distributions_live ON paperboat.tunnel_certificate_edge_distributions USING btree (edge_node_id, state, updated_at DESC);

CREATE TABLE paperboat.tunnel_certificate_issuance_locks (
    domain_id text NOT NULL,
    owner_id text NOT NULL,
    domain_generation bigint NOT NULL,
    lease_until timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT tunnel_certificate_issuance_locks_check CHECK ((lease_until > updated_at)),
    CONSTRAINT tunnel_certificate_issuance_locks_domain_generation_check CHECK ((domain_generation > 0)),
    CONSTRAINT tunnel_certificate_issuance_locks_owner_id_check CHECK ((length(TRIM(BOTH FROM owner_id)) BETWEEN 3 AND 128)),
    CONSTRAINT tunnel_certificate_issuance_locks_pkey PRIMARY KEY (domain_id)
);
CREATE INDEX tunnel_certificate_issuance_locks_expiry ON paperboat.tunnel_certificate_issuance_locks USING btree (lease_until, domain_id);

CREATE TABLE paperboat.tunnel_certificate_records (
    id text NOT NULL,
    domain_id text,
    account_id text NOT NULL,
    tunnel_id text,
    hostname text NOT NULL,
    domain_generation bigint NOT NULL,
    certificate_generation bigint NOT NULL,
    strategy text NOT NULL,
    state text DEFAULT 'staged'::text NOT NULL,
    certificate_reference text NOT NULL,
    master_key_reference text NOT NULL,
    certificate_ciphertext bytea NOT NULL,
    private_key_ciphertext bytea NOT NULL,
    fingerprint bytea NOT NULL,
    issuer text NOT NULL,
    not_before timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    renewal_at timestamp with time zone NOT NULL,
    failure_code text,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    leaf_hostname text,
    target_kind text DEFAULT 'durable_route'::text NOT NULL,
    route_id text,
    preview_id text,
    preview_generation bigint,
    preview_state text,
    preview_expires_at timestamp with time zone,
    user_account_id text,
    CONSTRAINT tunnel_certificate_records_certificate_ciphertext_check CHECK ((octet_length(certificate_ciphertext) BETWEEN 29 AND 16777216)),
    CONSTRAINT tunnel_certificate_records_certificate_reference_check CHECK ((length(TRIM(BOTH FROM certificate_reference)) BETWEEN 1 AND 256)),
    CONSTRAINT tunnel_certificate_records_check CHECK (((domain_generation > 0) AND (certificate_generation > 0))),
    CONSTRAINT tunnel_certificate_records_check1 CHECK (((expires_at > not_before) AND (renewal_at < expires_at))),
    CONSTRAINT tunnel_certificate_records_check2 CHECK (((state = 'revoked'::text) = (revoked_at IS NOT NULL))),
    CONSTRAINT tunnel_certificate_records_fingerprint_check CHECK ((octet_length(fingerprint) = 32)),
    CONSTRAINT tunnel_certificate_records_hostname_check CHECK (((length(TRIM(BOTH FROM hostname)) >= 1) AND (length(TRIM(BOTH FROM hostname)) <= 253) AND (hostname = lower(hostname)) AND (hostname !~ '[.]$'::text))),
    CONSTRAINT tunnel_certificate_records_id_check CHECK ((length(TRIM(BOTH FROM id)) BETWEEN 3 AND 128)),
    CONSTRAINT tunnel_certificate_records_issuer_check CHECK ((length(TRIM(BOTH FROM issuer)) BETWEEN 1 AND 256)),
    CONSTRAINT tunnel_certificate_records_leaf_hostname_check CHECK (((leaf_hostname IS NULL) OR ((strategy = 'on_demand_leaf'::text) AND (leaf_hostname = hostname) AND (leaf_hostname = lower(leaf_hostname)) AND (leaf_hostname !~ '[*]'::text) AND (leaf_hostname !~ '[.]$'::text)))),
    CONSTRAINT tunnel_certificate_records_master_key_reference_check CHECK (((length(TRIM(BOTH FROM master_key_reference)) >= 1) AND (length(TRIM(BOTH FROM master_key_reference)) <= 256) AND (master_key_reference !~ '[\r\n]'::text))),
    CONSTRAINT tunnel_certificate_records_private_key_ciphertext_check CHECK ((octet_length(private_key_ciphertext) BETWEEN 29 AND 16777216)),
    CONSTRAINT tunnel_certificate_records_state_check CHECK ((state = ANY (ARRAY['staged'::text, 'active'::text, 'superseded'::text, 'revoked'::text, 'expired'::text, 'failed'::text]))),
    CONSTRAINT tunnel_certificate_records_strategy_check CHECK ((strategy = ANY (ARRAY['delegated_dns01'::text, 'provided_reference'::text, 'on_demand_leaf'::text, 'wildcard_fallback'::text, 'platform_dns01'::text]))),
    CONSTRAINT tunnel_certificate_records_target_kind_check CHECK ((target_kind = ANY (ARRAY['durable_route'::text, 'preview_lease'::text, 'platform_wildcard'::text]))),
    CONSTRAINT tunnel_certificate_records_target_strategy_check CHECK ((((target_kind = 'platform_wildcard'::text) AND (strategy = 'platform_dns01'::text)) OR ((target_kind <> 'platform_wildcard'::text) AND (strategy <> 'platform_dns01'::text)))),
    CONSTRAINT tunnel_certificate_records_target_xor_check CHECK (((domain_id IS NOT NULL) AND (((target_kind = 'durable_route'::text) AND (tunnel_id IS NOT NULL) AND (preview_id IS NULL) AND (preview_generation IS NULL) AND (preview_state IS NULL) AND (preview_expires_at IS NULL)) OR ((target_kind = 'preview_lease'::text) AND (tunnel_id IS NULL) AND (preview_id IS NOT NULL) AND (preview_generation > 0) AND (preview_state = 'active'::text) AND (preview_expires_at IS NOT NULL)) OR ((target_kind = 'platform_wildcard'::text) AND (tunnel_id IS NULL) AND (route_id IS NULL) AND (preview_id IS NULL) AND (preview_generation IS NULL) AND (preview_state IS NULL) AND (preview_expires_at IS NULL) AND (leaf_hostname IS NULL))))),
    CONSTRAINT tunnel_certificate_records_user_account_match_check CHECK ((((target_kind = 'platform_wildcard'::text) AND (user_account_id IS NULL) AND (account_id = 'platform_system_v1'::text)) OR ((target_kind <> 'platform_wildcard'::text) AND (user_account_id IS NOT NULL) AND (user_account_id = account_id)))),
    CONSTRAINT tunnel_certificate_records_pkey PRIMARY KEY (id)
);
CREATE INDEX tunnel_certificate_records_account ON paperboat.tunnel_certificate_records USING btree (account_id, domain_id, certificate_generation DESC);
CREATE UNIQUE INDEX tunnel_certificate_records_active_domain_hostname ON paperboat.tunnel_certificate_records USING btree (domain_id, hostname) WHERE (state = 'active'::text);
CREATE UNIQUE INDEX tunnel_certificate_records_domain_hostname_generation ON paperboat.tunnel_certificate_records USING btree (domain_id, hostname, certificate_generation);
CREATE INDEX tunnel_certificate_records_domain_hostname_state ON paperboat.tunnel_certificate_records USING btree (domain_id, hostname, state, certificate_generation DESC);
CREATE INDEX tunnel_certificate_records_due ON paperboat.tunnel_certificate_records USING btree (renewal_at, id) WHERE (state = 'active'::text);
CREATE UNIQUE INDEX tunnel_certificate_records_preview_active_hostname ON paperboat.tunnel_certificate_records USING btree (preview_id, hostname) WHERE ((target_kind = 'preview_lease'::text) AND (state = 'active'::text));
CREATE INDEX tunnel_certificate_records_preview_target ON paperboat.tunnel_certificate_records USING btree (preview_id, hostname, preview_generation, state) WHERE (target_kind = 'preview_lease'::text);
CREATE INDEX tunnel_certificate_records_finished ON paperboat.tunnel_certificate_records USING btree (updated_at) WHERE (state = ANY (ARRAY['superseded'::text, 'revoked'::text, 'expired'::text, 'failed'::text]));

CREATE TABLE paperboat.tunnel_config_generations (
    tunnel_id text NOT NULL,
    generation bigint NOT NULL,
    previous_generation bigint,
    content_hash bytea NOT NULL,
    snapshot bytea NOT NULL,
    snapshot_reference text,
    activation_state text DEFAULT 'pending'::text NOT NULL,
    created_by_actor_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    activated_at timestamp with time zone,
    retained_until timestamp with time zone NOT NULL,
    CONSTRAINT tunnel_config_generations_activation_state_check CHECK ((activation_state = ANY (ARRAY['pending'::text, 'active'::text, 'superseded'::text, 'rejected'::text]))),
    CONSTRAINT tunnel_config_generations_check CHECK ((((generation = 1) AND (previous_generation IS NULL)) OR ((generation > 1) AND (previous_generation = (generation - 1))))),
    CONSTRAINT tunnel_config_generations_check1 CHECK (((activation_state = 'active'::text) = (activated_at IS NOT NULL))),
    CONSTRAINT tunnel_config_generations_check2 CHECK ((retained_until > created_at)),
    CONSTRAINT tunnel_config_generations_content_hash_check CHECK ((octet_length(content_hash) = 32)),
    CONSTRAINT tunnel_config_generations_generation_check CHECK ((generation > 0)),
    CONSTRAINT tunnel_config_generations_snapshot_bytes_check CHECK ((octet_length(snapshot) > 0)),
    CONSTRAINT tunnel_config_generations_pkey PRIMARY KEY (tunnel_id, generation)
);
CREATE UNIQUE INDEX tunnel_config_generations_content ON paperboat.tunnel_config_generations USING btree (tunnel_id, content_hash);
CREATE UNIQUE INDEX tunnel_config_generations_one_active ON paperboat.tunnel_config_generations USING btree (tunnel_id) WHERE (activation_state = 'active'::text);
CREATE INDEX tunnel_config_generations_retention ON paperboat.tunnel_config_generations USING btree (retained_until, tunnel_id, generation) WHERE (activation_state = ANY (ARRAY['superseded'::text, 'rejected'::text]));

CREATE TABLE paperboat.tunnel_domains (
    id text NOT NULL,
    account_id text NOT NULL,
    tunnel_id text NOT NULL,
    route_id text NOT NULL,
    hostname text NOT NULL,
    match_type text NOT NULL,
    ownership_challenge_reference text NOT NULL,
    dns_target text NOT NULL,
    observed_records jsonb DEFAULT '[]'::jsonb NOT NULL,
    certificate_strategy text DEFAULT 'managed'::text NOT NULL,
    certificate_reference text,
    certificate_state text DEFAULT 'pending'::text NOT NULL,
    certificate_expires_at timestamp with time zone,
    certificate_renewal_attempted_at timestamp with time zone,
    certificate_failure_code text,
    caa_state text DEFAULT 'unknown'::text NOT NULL,
    conflict_state text DEFAULT 'clear'::text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_at timestamp with time zone,
    dns_provider text DEFAULT 'generic'::text NOT NULL,
    expected_records jsonb DEFAULT '[]'::jsonb NOT NULL,
    dns_last_checked_at timestamp with time zone,
    dns_next_check_at timestamp with time zone DEFAULT now() NOT NULL,
    dns_ttl_seconds integer,
    verification_attempts integer DEFAULT 0 NOT NULL,
    quarantine_until timestamp with time zone,
    certificate_retry_at timestamp with time zone,
    certificate_failure_attempts integer DEFAULT 0 NOT NULL,
    workspace_domain_id text,
    home_route_id text,
    CONSTRAINT tunnel_domains_caa_state_check CHECK ((caa_state = ANY (ARRAY['unknown'::text, 'ready'::text, 'blocked'::text, 'not_applicable'::text]))),
    CONSTRAINT tunnel_domains_certificate_failure_attempts_check CHECK ((certificate_failure_attempts >= 0)),
    CONSTRAINT tunnel_domains_certificate_state_check CHECK ((certificate_state = ANY (ARRAY['pending'::text, 'issuing'::text, 'ready'::text, 'renewing'::text, 'failed'::text, 'expired'::text, 'revoked'::text, 'not_applicable'::text]))),
    CONSTRAINT tunnel_domains_certificate_strategy_check CHECK ((certificate_strategy = ANY (ARRAY['managed'::text, 'provided_reference'::text, 'on_demand_leaf'::text, 'none'::text]))),
    CONSTRAINT tunnel_domains_check CHECK ((((match_type = 'exact'::text) AND (hostname !~ '^[*][.]'::text)) OR ((match_type = 'one_label_wildcard'::text) AND (hostname ~ '^[*][.][a-z0-9]'::text)))),
    CONSTRAINT tunnel_domains_check1 CHECK (((certificate_strategy = 'none'::text) = (certificate_state = 'not_applicable'::text))),
    CONSTRAINT tunnel_domains_conflict_state_check CHECK ((conflict_state = ANY (ARRAY['clear'::text, 'conflicted'::text, 'quarantined'::text]))),
    CONSTRAINT tunnel_domains_dns_provider_check CHECK ((dns_provider = ANY (ARRAY['generic'::text, 'cloudflare'::text, 'route53'::text, 'google_cloud_dns'::text, 'digitalocean'::text, 'namecheap'::text]))),
    CONSTRAINT tunnel_domains_dns_ttl_check CHECK (((dns_ttl_seconds IS NULL) OR (dns_ttl_seconds BETWEEN 30 AND 86400))),
    CONSTRAINT tunnel_domains_expected_records_check CHECK ((jsonb_typeof(expected_records) = 'array'::text)),
    CONSTRAINT tunnel_domains_generation_check CHECK ((generation > 0)),
    CONSTRAINT tunnel_domains_hostname_check CHECK (((hostname = lower(hostname)) AND (hostname !~ '[.]$'::text))),
    CONSTRAINT tunnel_domains_live_has_workspace_domain CHECK (((workspace_domain_id IS NOT NULL) OR (deleted_at IS NOT NULL))),
    CONSTRAINT tunnel_domains_observed_records_check CHECK ((jsonb_typeof(observed_records) = 'array'::text)),
    CONSTRAINT tunnel_domains_quarantine_check CHECK (((conflict_state = 'quarantined'::text) = (quarantine_until IS NOT NULL))),
    CONSTRAINT tunnel_domains_verification_attempts_check CHECK ((verification_attempts >= 0)),
    CONSTRAINT tunnel_domains_pkey PRIMARY KEY (id)
);
CREATE UNIQUE INDEX tunnel_domains_live_hostname_unique ON paperboat.tunnel_domains USING btree (hostname) WHERE (deleted_at IS NULL);
CREATE INDEX tunnel_domains_quarantine_due ON paperboat.tunnel_domains USING btree (quarantine_until, hostname, id) WHERE ((deleted_at IS NOT NULL) AND (conflict_state = 'quarantined'::text));
CREATE INDEX tunnel_domains_renewal ON paperboat.tunnel_domains USING btree (certificate_expires_at, id) WHERE ((deleted_at IS NULL) AND (certificate_state = ANY (ARRAY['ready'::text, 'renewing'::text, 'failed'::text])));
CREATE INDEX tunnel_domains_workspace_domain ON paperboat.tunnel_domains USING btree (workspace_domain_id) WHERE (deleted_at IS NULL);
CREATE INDEX tunnel_domains_deleted ON paperboat.tunnel_domains USING btree (deleted_at) WHERE (deleted_at IS NOT NULL);
CREATE INDEX tunnel_domains_tunnel ON paperboat.tunnel_domains USING btree (tunnel_id, certificate_state, hostname, id);

CREATE TABLE paperboat.tunnel_entry_domains (
    tunnel_id text NOT NULL,
    domain_id text NOT NULL,
    CONSTRAINT tunnel_entry_domains_pkey PRIMARY KEY (tunnel_id)
);
CREATE INDEX tunnel_entry_domains_domain_idx ON paperboat.tunnel_entry_domains USING btree (domain_id);

CREATE TABLE paperboat.tunnel_leases (
    tunnel_id text NOT NULL,
    owner_machine_id text NOT NULL,
    owner_session_id text NOT NULL,
    owner_session_kind text NOT NULL,
    lease_deadline timestamp with time zone NOT NULL,
    last_renewed_at timestamp with time zone DEFAULT now() NOT NULL,
    end_reason text,
    CONSTRAINT tunnel_leases_end_reason_check CHECK ((end_reason = ANY (ARRAY['stopped'::text, 'expired'::text, 'owner_lost'::text, 'failed'::text]))),
    CONSTRAINT tunnel_leases_owner_session_kind_check CHECK ((owner_session_kind = ANY (ARRAY['local_lease'::text, 'foreground'::text, 'lazy_runtime'::text]))),
    CONSTRAINT tunnel_leases_pkey PRIMARY KEY (tunnel_id)
);
CREATE INDEX tunnel_leases_owner ON paperboat.tunnel_leases USING btree (owner_machine_id, owner_session_id) WHERE (end_reason IS NULL);
CREATE INDEX tunnel_leases_deadline ON paperboat.tunnel_leases USING btree (lease_deadline) WHERE (end_reason IS NULL);
CREATE INDEX tunnel_leases_renewed ON paperboat.tunnel_leases USING btree (last_renewed_at) WHERE (end_reason IS NULL);
CREATE INDEX tunnel_leases_machine ON paperboat.tunnel_leases USING btree (owner_machine_id);

CREATE TABLE paperboat.tunnel_log_entries (
    id text NOT NULL,
    account_id text NOT NULL,
    tunnel_id text,
    preview_id text,
    route_id text,
    connector_id text,
    session_id text,
    level text NOT NULL,
    component text NOT NULL,
    code text NOT NULL,
    message text NOT NULL,
    metadata jsonb DEFAULT '{}'::jsonb NOT NULL,
    correlation_id text NOT NULL,
    occurred_at timestamp with time zone DEFAULT now() NOT NULL,
    cursor_sequence bigint GENERATED BY DEFAULT AS IDENTITY,
    CONSTRAINT tunnel_log_entries_check CHECK (((tunnel_id IS NULL) <> (preview_id IS NULL))),
    CONSTRAINT tunnel_log_entries_check1 CHECK (((preview_id IS NULL) OR ((route_id IS NULL) AND (connector_id IS NULL)))),
    CONSTRAINT tunnel_log_entries_code_check CHECK ((code ~ '^[a-z][a-z0-9_.-]{0,79}$'::text)),
    CONSTRAINT tunnel_log_entries_component_check CHECK ((length(TRIM(BOTH FROM component)) BETWEEN 1 AND 40)),
    CONSTRAINT tunnel_log_entries_correlation_id_check CHECK ((length(TRIM(BOTH FROM correlation_id)) BETWEEN 1 AND 256)),
    CONSTRAINT tunnel_log_entries_level_check CHECK ((level = ANY (ARRAY['debug'::text, 'info'::text, 'warn'::text, 'error'::text]))),
    CONSTRAINT tunnel_log_entries_message_check CHECK ((length(TRIM(BOTH FROM message)) BETWEEN 1 AND 1000)),
    CONSTRAINT tunnel_log_entries_metadata_check CHECK ((octet_length((metadata)::text) <= 32768)),
    CONSTRAINT tunnel_log_entries_metadata_check1 CHECK ((jsonb_typeof(metadata) = 'object'::text)),
    CONSTRAINT tunnel_log_entries_cursor_sequence_key UNIQUE (cursor_sequence)
);
ALTER TABLE paperboat.tunnel_log_entries
    ADD CONSTRAINT tunnel_log_entries_pkey PRIMARY KEY (id);
CREATE INDEX tunnel_log_entries_preview_cursor ON paperboat.tunnel_log_entries USING btree (account_id, preview_id, cursor_sequence);
CREATE INDEX tunnel_log_entries_resource_level_cursor ON paperboat.tunnel_log_entries USING btree (account_id, tunnel_id, level, cursor_sequence);
CREATE INDEX tunnel_log_entries_retention ON paperboat.tunnel_log_entries USING btree (occurred_at, id);
CREATE INDEX tunnel_log_entries_tunnel_cursor ON paperboat.tunnel_log_entries USING btree (account_id, tunnel_id, cursor_sequence);

CREATE TABLE paperboat.tunnel_platform_certificate_targets (
    id text NOT NULL,
    kind text NOT NULL,
    hostname text NOT NULL,
    account_id text NOT NULL,
    challenge_reference text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    desired_state text DEFAULT 'active'::text NOT NULL,
    certificate_state text DEFAULT 'pending'::text NOT NULL,
    certificate_reference text,
    certificate_expires_at timestamp with time zone,
    certificate_renewal_attempted_at timestamp with time zone,
    certificate_failure_code text,
    retry_count integer DEFAULT 0 NOT NULL,
    next_retry_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT tunnel_platform_certificate_targ_certificate_failure_code_check CHECK (((certificate_failure_code IS NULL) OR (length(TRIM(BOTH FROM certificate_failure_code)) BETWEEN 1 AND 128))),
    CONSTRAINT tunnel_platform_certificate_targets_account_id_check CHECK ((account_id = 'platform_system_v1'::text)),
    CONSTRAINT tunnel_platform_certificate_targets_certificate_reference_check CHECK (((certificate_reference IS NULL) OR (length(TRIM(BOTH FROM certificate_reference)) BETWEEN 1 AND 256))),
    CONSTRAINT tunnel_platform_certificate_targets_certificate_state_check CHECK ((certificate_state = ANY (ARRAY['pending'::text, 'failed'::text, 'ready'::text, 'revoked'::text]))),
    CONSTRAINT tunnel_platform_certificate_targets_challenge_reference_check CHECK (((length(TRIM(BOTH FROM challenge_reference)) >= 1) AND (length(TRIM(BOTH FROM challenge_reference)) <= 256) AND (challenge_reference !~ '[\r\n]'::text))),
    CONSTRAINT tunnel_platform_certificate_targets_check CHECK ((((id = 'platform_cert_public_v1'::text) AND (kind = 'public_wildcard'::text)) OR ((id = 'platform_cert_runtime_v1'::text) AND (kind = 'runtime_wildcard'::text)))),
    CONSTRAINT tunnel_platform_certificate_targets_check1 CHECK (((certificate_expires_at IS NULL) OR (certificate_expires_at > created_at))),
    CONSTRAINT tunnel_platform_certificate_targets_check2 CHECK (((next_retry_at IS NULL) OR (next_retry_at > updated_at))),
    CONSTRAINT tunnel_platform_certificate_targets_check3 CHECK (((certificate_state = 'revoked'::text) = (desired_state = 'revoked'::text))),
    CONSTRAINT tunnel_platform_certificate_targets_desired_state_check CHECK ((desired_state = ANY (ARRAY['active'::text, 'revoked'::text]))),
    CONSTRAINT tunnel_platform_certificate_targets_generation_check CHECK ((generation > 0)),
    CONSTRAINT tunnel_platform_certificate_targets_hostname_check CHECK (((length(TRIM(BOTH FROM hostname)) >= 3) AND (length(TRIM(BOTH FROM hostname)) <= 253) AND (hostname = lower(hostname)) AND (hostname ~~ '*.%'::text) AND (hostname !~ '[.]$'::text))),
    CONSTRAINT tunnel_platform_certificate_targets_id_check CHECK ((id = ANY (ARRAY['platform_cert_public_v1'::text, 'platform_cert_runtime_v1'::text]))),
    CONSTRAINT tunnel_platform_certificate_targets_kind_check CHECK ((kind = ANY (ARRAY['public_wildcard'::text, 'runtime_wildcard'::text]))),
    CONSTRAINT tunnel_platform_certificate_targets_retry_count_check CHECK ((retry_count BETWEEN 0 AND 30)),
    CONSTRAINT tunnel_platform_certificate_targets_hostname_key UNIQUE (hostname)
);
ALTER TABLE paperboat.tunnel_platform_certificate_targets
    ADD CONSTRAINT tunnel_platform_certificate_targets_pkey PRIMARY KEY (id);
CREATE INDEX tunnel_platform_certificate_targets_due ON paperboat.tunnel_platform_certificate_targets USING btree (desired_state, next_retry_at, id) WHERE (desired_state = 'active'::text);

CREATE TABLE paperboat.tunnel_public_ports (
    port integer NOT NULL,
    tunnel_id text NOT NULL,
    pool text NOT NULL,
    owner text NOT NULL,
    released_at timestamp with time zone,
    CONSTRAINT tunnel_public_ports_port_check CHECK ((port BETWEEN 1024 AND 65535))
);
CREATE INDEX tunnel_public_ports_tunnel_id ON paperboat.tunnel_public_ports USING btree (tunnel_id);
ALTER TABLE paperboat.tunnel_public_ports
    ADD CONSTRAINT tunnel_public_ports_pkey PRIMARY KEY (port, pool);

CREATE TABLE paperboat.tunnel_route_origin_health (
    route_id text NOT NULL,
    machine_id text NOT NULL,
    tunnel_id text NOT NULL,
    state text NOT NULL,
    code text,
    observed_at timestamp with time zone NOT NULL,
    reported_at timestamp with time zone DEFAULT now() NOT NULL,
    certificate_pin text,
    CONSTRAINT tunnel_route_origin_health_check CHECK (((state = 'unreachable'::text) = ((code IS NOT NULL) AND (code <> 'udp_over_tcp'::text)))),
    CONSTRAINT tunnel_route_origin_health_code_check CHECK ((code = ANY (ARRAY['refused'::text, 'timeout'::text, 'unreachable'::text, 'tls'::text, 'redirect_loop'::text, 'certificate_changed'::text, 'udp_over_tcp'::text, 'blocked'::text]))),
    CONSTRAINT tunnel_route_origin_health_state_check CHECK ((state = ANY (ARRAY['ready'::text, 'unreachable'::text]))),
    CONSTRAINT tunnel_route_origin_health_pkey PRIMARY KEY (route_id, machine_id)
);
CREATE INDEX tunnel_route_origin_health_tunnel ON paperboat.tunnel_route_origin_health USING btree (tunnel_id) WHERE (state = 'unreachable'::text);

CREATE TABLE paperboat.tunnel_routes (
    id text NOT NULL,
    tunnel_id text NOT NULL,
    name text NOT NULL,
    protocol text DEFAULT 'http'::text NOT NULL,
    match_type text NOT NULL,
    match_hostname text,
    wildcard_suffix text,
    path_prefix text,
    priority integer DEFAULT 100 NOT NULL,
    origin_scheme text NOT NULL,
    origin_address text NOT NULL,
    preserve_host boolean DEFAULT true NOT NULL,
    host_override text,
    tls_verification text DEFAULT 'not_applicable'::text NOT NULL,
    tls_server_name text,
    ca_reference text,
    mtls_credential_reference text,
    connect_timeout_ms integer DEFAULT 10000 NOT NULL,
    idle_timeout_ms integer DEFAULT 90000 NOT NULL,
    max_concurrent_streams integer DEFAULT 0 NOT NULL,
    desired_state text DEFAULT 'active'::text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    created_by_actor_id text NOT NULL,
    updated_by_actor_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_at timestamp with time zone,
    public_tcp_listener_id text,
    public_tcp_port integer,
    tls_pin text,
    tls_ca text,
    proxy_protocol text DEFAULT 'off'::text NOT NULL,
    sealed_rules bytea,
    service_id text,
    service_closed boolean DEFAULT false NOT NULL,
    CONSTRAINT tunnel_routes_check CHECK ((((match_type = ANY (ARRAY['managed'::text, 'exact'::text])) AND (match_hostname IS NOT NULL) AND (wildcard_suffix IS NULL)) OR ((match_type = 'one_label_wildcard'::text) AND (match_hostname IS NULL) AND (wildcard_suffix IS NOT NULL)) OR ((match_type = 'catch_all'::text) AND (match_hostname IS NULL) AND (wildcard_suffix IS NULL)))),
    CONSTRAINT tunnel_routes_check1 CHECK (((origin_scheme = 'https'::text) OR (tls_verification = 'not_applicable'::text))),
    CONSTRAINT tunnel_routes_check2 CHECK (((desired_state = 'deleted'::text) = (deleted_at IS NOT NULL))),
    CONSTRAINT tunnel_routes_connect_timeout_ms_check CHECK ((connect_timeout_ms BETWEEN 100 AND 120000)),
    CONSTRAINT tunnel_routes_desired_state_check CHECK ((desired_state = ANY (ARRAY['active'::text, 'disabled'::text, 'deleted'::text]))),
    CONSTRAINT tunnel_routes_generation_check CHECK ((generation > 0)),
    CONSTRAINT tunnel_routes_idle_timeout_ms_check CHECK ((idle_timeout_ms BETWEEN 1000 AND 3600000)),
    CONSTRAINT tunnel_routes_match_hostname_check CHECK (((match_hostname IS NULL) OR ((match_hostname = lower(match_hostname)) AND (match_hostname !~ '[.]$'::text) AND (match_hostname !~ '[*]'::text)))),
    CONSTRAINT tunnel_routes_match_type_check CHECK ((match_type = ANY (ARRAY['managed'::text, 'exact'::text, 'one_label_wildcard'::text, 'catch_all'::text]))),
    CONSTRAINT tunnel_routes_max_concurrent_streams_check CHECK ((max_concurrent_streams BETWEEN 0 AND 100000)),
    CONSTRAINT tunnel_routes_name_check CHECK ((length(TRIM(BOTH FROM name)) BETWEEN 1 AND 80)),
    CONSTRAINT tunnel_routes_origin_address_check CHECK (((length(TRIM(BOTH FROM origin_address)) >= 1) AND (length(TRIM(BOTH FROM origin_address)) <=
CASE
    WHEN (origin_scheme = 'file'::text) THEN 1699
    ELSE 512
END))),
    CONSTRAINT tunnel_routes_origin_scheme_check CHECK (((origin_scheme = ANY (ARRAY['http'::text, 'https'::text, 'h2c'::text, 'unix'::text, 'tcp'::text, 'udp'::text, 'file'::text])) AND ((origin_scheme = 'udp'::text) = (protocol = 'udp'::text)) AND ((origin_scheme <> 'file'::text) OR (protocol = 'http'::text)))),
    CONSTRAINT tunnel_routes_path_prefix_check CHECK (((path_prefix IS NULL) OR (path_prefix ~~ '/%'::text))),
    CONSTRAINT tunnel_routes_protocol_check CHECK ((protocol = ANY (ARRAY['http'::text, 'tcp'::text, 'udp'::text, 'tls'::text, 'private_tcp'::text]))),
    CONSTRAINT tunnel_routes_proxy_protocol_check CHECK (((proxy_protocol = 'off'::text) OR ((protocol = 'udp'::text) AND (proxy_protocol = ANY (ARRAY['first'::text, 'every'::text]))))),
    CONSTRAINT tunnel_routes_public_tcp_binding_check CHECK (
CASE
    WHEN (protocol = ANY (ARRAY['tcp'::text, 'udp'::text, 'tls'::text])) THEN ((public_tcp_listener_id IS NOT NULL) AND (length(TRIM(BOTH FROM public_tcp_listener_id)) BETWEEN 3 AND 128) AND (public_tcp_port IS NOT NULL) AND
    CASE
        WHEN (protocol = 'tls'::text) THEN ((public_tcp_port = 443) AND (public_tcp_listener_id = 'listener_tls_443'::text))
        ELSE (public_tcp_port BETWEEN 1024 AND 65535)
    END AND (match_type = 'managed'::text) AND (match_hostname IS NOT NULL) AND (wildcard_suffix IS NULL) AND (origin_scheme =
    CASE
        WHEN (protocol = 'udp'::text) THEN 'udp'::text
        ELSE 'tcp'::text
    END) AND (path_prefix IS NULL) AND (NOT preserve_host) AND (host_override IS NULL))
    ELSE ((public_tcp_listener_id IS NULL) AND (public_tcp_port IS NULL))
END),
    CONSTRAINT tunnel_routes_sealed_rules_check CHECK (((sealed_rules IS NULL) OR ((protocol = 'http'::text) AND (octet_length(sealed_rules) <= 16384)))),
    CONSTRAINT tunnel_routes_tls_ca_check CHECK ((((tls_verification = 'custom_ca'::text) = (tls_ca IS NOT NULL)) AND ((tls_ca IS NULL) OR (length(tls_ca) <= 16384)))),
    CONSTRAINT tunnel_routes_tls_pin_check CHECK ((((tls_verification = 'pinned'::text) = (tls_pin IS NOT NULL)) AND ((tls_pin IS NULL) OR (tls_pin ~ '^sha256:[0-9a-f]{64}$'::text)))),
    CONSTRAINT tunnel_routes_tls_verification_check CHECK ((tls_verification = ANY (ARRAY['not_applicable'::text, 'system'::text, 'custom_ca'::text, 'mutual_tls'::text, 'insecure'::text, 'pinned'::text]))),
    CONSTRAINT tunnel_routes_wildcard_suffix_check CHECK (((wildcard_suffix IS NULL) OR ((wildcard_suffix = lower(wildcard_suffix)) AND (wildcard_suffix !~ '[.]$'::text) AND (wildcard_suffix !~ '[*]'::text)))),
    CONSTRAINT tunnel_routes_id_tunnel_unique UNIQUE (id, tunnel_id)
);
ALTER TABLE paperboat.tunnel_routes
    ADD CONSTRAINT tunnel_routes_pkey PRIMARY KEY (id);
CREATE INDEX tunnel_routes_match ON paperboat.tunnel_routes USING btree (match_type, match_hostname, wildcard_suffix, path_prefix, priority, id) WHERE (desired_state = 'active'::text);
CREATE UNIQUE INDEX tunnel_routes_public_tcp_listener_id ON paperboat.tunnel_routes USING btree (public_tcp_listener_id) WHERE (protocol = 'tcp'::text);
CREATE INDEX tunnel_routes_tunnel_state ON paperboat.tunnel_routes USING btree (tunnel_id, desired_state, priority, name, id);
CREATE UNIQUE INDEX tunnel_routes_tunnel_id_name_key ON paperboat.tunnel_routes USING btree (tunnel_id, name) WHERE (deleted_at IS NULL);
CREATE INDEX tunnel_routes_deleted ON paperboat.tunnel_routes USING btree (deleted_at) WHERE (desired_state = 'deleted'::text);
CREATE UNIQUE INDEX tunnel_routes_public_udp_listener_id ON paperboat.tunnel_routes USING btree (public_tcp_listener_id) WHERE (protocol = 'udp'::text);
CREATE UNIQUE INDEX tunnel_routes_public_port_per_tunnel ON paperboat.tunnel_routes USING btree (tunnel_id, protocol, public_tcp_port) WHERE ((protocol = ANY (ARRAY['tcp'::text, 'udp'::text])) AND (desired_state <> 'deleted'::text));
CREATE INDEX tunnel_routes_passthrough ON paperboat.tunnel_routes USING btree (tunnel_id) WHERE (protocol = 'tls'::text);
CREATE INDEX tunnel_routes_service ON paperboat.tunnel_routes USING btree (service_id) WHERE ((service_id IS NOT NULL) AND (deleted_at IS NULL));

CREATE TABLE paperboat.tunnels (
    id text NOT NULL,
    account_id text NOT NULL,
    name text NOT NULL,
    desired_state text DEFAULT 'active'::text NOT NULL,
    access_mode text DEFAULT 'public'::text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    stable_endpoint_id text NOT NULL,
    stable_endpoint text NOT NULL,
    created_by_host_id text NOT NULL,
    created_by_actor_id text NOT NULL,
    expires_at timestamp with time zone,
    summary_code text DEFAULT 'pending'::text NOT NULL,
    summary_transitioned_at timestamp with time zone DEFAULT now() NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_at timestamp with time zone,
    access_generation bigint DEFAULT 1 NOT NULL,
    owner_team_id text,
    entry_region text,
    paused_by_plan boolean DEFAULT false NOT NULL,
    CONSTRAINT tunnels_access_generation_check CHECK ((access_generation > 0)),
    CONSTRAINT tunnels_access_mode_check CHECK ((access_mode = ANY (ARRAY['public'::text, 'private'::text, 'team'::text]))),
    CONSTRAINT tunnels_check1 CHECK (((desired_state = 'deleted'::text) = (deleted_at IS NOT NULL))),
    CONSTRAINT tunnels_check2 CHECK (((expires_at IS NULL) OR (expires_at > created_at))),
    CONSTRAINT tunnels_desired_state_check CHECK ((desired_state = ANY (ARRAY['active'::text, 'paused'::text, 'deleted'::text]))),
    CONSTRAINT tunnels_endpoint_url CHECK ((stable_endpoint ~ '^https://[a-z0-9-]+[.][a-z0-9.-]+$'::text)),
    CONSTRAINT tunnels_generation_check CHECK ((generation > 0)),
    CONSTRAINT tunnels_name_check CHECK ((length(TRIM(BOTH FROM name)) BETWEEN 1 AND 80)),
    CONSTRAINT tunnels_paused_by_plan_check CHECK (((NOT paused_by_plan) OR (desired_state = 'paused'::text))),
    CONSTRAINT tunnels_stable_endpoint_id_check CHECK ((stable_endpoint_id ~ '^endpoint_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'::text)),
    CONSTRAINT tunnels_id_account_unique UNIQUE (id, account_id)
);
ALTER TABLE paperboat.tunnels
    ADD CONSTRAINT tunnels_pkey PRIMARY KEY (id);
ALTER TABLE paperboat.tunnels
    ADD CONSTRAINT tunnels_stable_endpoint_id_key UNIQUE (stable_endpoint_id);
CREATE INDEX tunnels_account_state_updated ON paperboat.tunnels USING btree (account_id, desired_state, updated_at DESC, id);
CREATE INDEX tunnels_expiry ON paperboat.tunnels USING btree (expires_at, id) WHERE ((expires_at IS NOT NULL) AND (desired_state <> 'deleted'::text));
CREATE INDEX tunnels_summary ON paperboat.tunnels USING btree (account_id, summary_code, summary_transitioned_at DESC, id);
CREATE INDEX tunnels_owner_team ON paperboat.tunnels USING btree (owner_team_id) WHERE (owner_team_id IS NOT NULL);
CREATE INDEX tunnels_created_by_host ON paperboat.tunnels USING btree (created_by_host_id, created_at DESC, id DESC);
CREATE UNIQUE INDEX tunnels_account_id_name_personal ON paperboat.tunnels USING btree (account_id, name) WHERE ((owner_team_id IS NULL) AND (deleted_at IS NULL));
CREATE UNIQUE INDEX tunnels_account_id_name_team ON paperboat.tunnels USING btree (owner_team_id, name) WHERE ((owner_team_id IS NOT NULL) AND (deleted_at IS NULL));
CREATE INDEX tunnels_deleted ON paperboat.tunnels USING btree (deleted_at) WHERE (desired_state = 'deleted'::text);
CREATE INDEX tunnels_live_by_host ON paperboat.tunnels USING btree (created_by_host_id, created_at DESC, id DESC) WHERE (deleted_at IS NULL);
CREATE UNIQUE INDEX tunnels_standing_stable_endpoint ON paperboat.tunnels USING btree (stable_endpoint) WHERE ((deleted_at IS NULL) AND (summary_code <> 'expired'::text));

CREATE TABLE paperboat.workspace_domains (
    id text NOT NULL,
    account_id text,
    owner_team_id text,
    hostname text NOT NULL,
    challenge_reference text NOT NULL,
    ownership_state text DEFAULT 'pending'::text NOT NULL,
    dns_failure_code text,
    observed_records jsonb DEFAULT '[]'::jsonb NOT NULL,
    dns_last_checked_at timestamp with time zone,
    dns_next_check_at timestamp with time zone DEFAULT now() NOT NULL,
    verification_attempts integer DEFAULT 0 NOT NULL,
    verified_at timestamp with time zone,
    certificate_state text DEFAULT 'pending'::text NOT NULL,
    certificate_failure_code text,
    certificate_attempts integer DEFAULT 0 NOT NULL,
    certificate_retry_at timestamp with time zone,
    master_key_reference text,
    certificate_ciphertext bytea,
    private_key_ciphertext bytea,
    certificate_fingerprint bytea,
    certificate_expires_at timestamp with time zone,
    created_by_actor_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    certificate_renewal_at timestamp with time zone,
    certificate_renewal_check_at timestamp with time zone,
    purpose text DEFAULT 'tunnels'::text NOT NULL,
    private_ready boolean DEFAULT false NOT NULL,
    is_default boolean DEFAULT false NOT NULL,
    CONSTRAINT workspace_domains_certificate_attempts_check CHECK ((certificate_attempts >= 0)),
    CONSTRAINT workspace_domains_certificate_failure_code_check CHECK (((certificate_failure_code IS NULL) OR (length(certificate_failure_code) BETWEEN 1 AND 128))),
    CONSTRAINT workspace_domains_certificate_fingerprint_check CHECK (((certificate_fingerprint IS NULL) OR (octet_length(certificate_fingerprint) = 32))),
    CONSTRAINT workspace_domains_certificate_state_check CHECK ((certificate_state = ANY (ARRAY['pending'::text, 'ready'::text, 'failed'::text]))),
    CONSTRAINT workspace_domains_challenge_reference_check CHECK ((length(challenge_reference) BETWEEN 1 AND 256)),
    CONSTRAINT workspace_domains_check CHECK ((((certificate_ciphertext IS NULL) = (private_key_ciphertext IS NULL)) AND ((certificate_ciphertext IS NULL) = (certificate_expires_at IS NULL)) AND ((certificate_ciphertext IS NULL) = (certificate_fingerprint IS NULL)) AND ((certificate_ciphertext IS NULL) = (master_key_reference IS NULL)))),
    CONSTRAINT workspace_domains_default_owner CHECK (((NOT is_default) OR (account_id IS NULL))),
    CONSTRAINT workspace_domains_dns_failure_code_check CHECK (((dns_failure_code IS NULL) OR (length(dns_failure_code) BETWEEN 1 AND 64))),
    CONSTRAINT workspace_domains_hostname_check CHECK (((length(hostname) BETWEEN 3 AND 253) AND (hostname = lower(hostname)) AND (hostname = btrim(hostname)) AND (hostname !~ '[*]'::text) AND (hostname !~ '[.]$'::text) AND (hostname ~ '[.]'::text))),
    CONSTRAINT workspace_domains_id_check CHECK ((id ~ '^wsd_[a-z0-9]{8,64}$'::text)),
    CONSTRAINT workspace_domains_observed_records_check CHECK ((jsonb_typeof(observed_records) = 'array'::text)),
    CONSTRAINT workspace_domains_owner CHECK (((account_id IS NOT NULL) OR ((owner_team_id IS NULL) AND (purpose = 'private'::text) AND (challenge_reference = 'installation'::text)))),
    CONSTRAINT workspace_domains_ownership_state_check CHECK ((ownership_state = ANY (ARRAY['pending'::text, 'verified'::text, 'failed'::text]))),
    CONSTRAINT workspace_domains_private_no_certificate CHECK (((purpose = 'tunnels'::text) OR (certificate_ciphertext IS NULL))),
    CONSTRAINT workspace_domains_purpose CHECK ((purpose = ANY (ARRAY['tunnels'::text, 'private'::text]))),
    CONSTRAINT workspace_domains_verification_attempts_check CHECK ((verification_attempts >= 0)),
    CONSTRAINT workspace_domains_pkey PRIMARY KEY (id)
);
CREATE UNIQUE INDEX workspace_domains_hostname ON paperboat.workspace_domains USING btree (hostname);
CREATE INDEX workspace_domains_workspace ON paperboat.workspace_domains USING btree (account_id, owner_team_id, hostname);
CREATE INDEX workspace_domains_team ON paperboat.workspace_domains USING btree (owner_team_id, hostname) WHERE (owner_team_id IS NOT NULL);
CREATE INDEX workspace_domains_dns_due ON paperboat.workspace_domains USING btree (dns_next_check_at, id);
CREATE INDEX workspace_domains_certificate_due ON paperboat.workspace_domains USING btree (certificate_expires_at NULLS FIRST, id) WHERE (ownership_state = 'verified'::text);
CREATE INDEX workspace_domains_renewal_check ON paperboat.workspace_domains USING btree (certificate_renewal_check_at NULLS FIRST, id) WHERE (ownership_state = 'verified'::text);
CREATE UNIQUE INDEX workspace_domains_private ON paperboat.workspace_domains USING btree (challenge_reference, (
CASE
    WHEN (account_id IS NULL) THEN hostname
    ELSE ''::text
END)) WHERE (purpose = 'private'::text);
CREATE UNIQUE INDEX workspace_domains_one_default ON paperboat.workspace_domains USING btree (is_default) WHERE is_default;

-- Functions

CREATE FUNCTION paperboat.advance_tunnel_access_generation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.access_mode IS DISTINCT FROM OLD.access_mode THEN
    NEW.access_generation := GREATEST(OLD.access_generation + 1, NEW.generation);
  ELSE
    NEW.access_generation := OLD.access_generation;
  END IF;
  RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.carry_lease_session_id() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.lease_session_id := coalesce(NEW.lease_session_id, NEW.preview_session_id);
    ELSIF NEW.preview_session_id IS DISTINCT FROM OLD.preview_session_id OR NEW.lease_session_id IS NULL THEN
        NEW.lease_session_id := NEW.preview_session_id;
    END IF;
    NEW.preview_session_id := NEW.lease_session_id;
    RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.carry_owner_fingerprint() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.owner_fingerprint := coalesce(NEW.owner_fingerprint, NEW.preview_owner_session_id);
    ELSIF NEW.preview_owner_session_id IS DISTINCT FROM OLD.preview_owner_session_id OR NEW.owner_fingerprint IS NULL THEN
        NEW.owner_fingerprint := NEW.preview_owner_session_id;
    END IF;
    NEW.preview_owner_session_id := NEW.owner_fingerprint;
    RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.check_inserted_preview_443_names() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_temp'
    AS $$
BEGIN
  IF EXISTS (
    SELECT 1
    FROM inserted_previews p
    CROSS JOIN LATERAL (SELECT lower(rtrim(substring(p.endpoint FROM 9), '.')) AS hostname) n
    JOIN shared_443_names_v1 a ON a.passthrough
      AND (a.hostname = n.hostname OR
        (n.hostname LIKE '*.%' AND substring(a.hostname FROM position('.' IN a.hostname) + 1) = substring(n.hostname FROM 3)))
    WHERE p.terminal_state = 'active'
  ) THEN
    RAISE EXCEPTION 'hostname is already published in the other TLS mode on port 443; delete the conflicting route or domain, or choose another hostname'
      USING ERRCODE='23505',CONSTRAINT='shared_443_hostname_mode_conflict';
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.check_inserted_route_443_names() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_temp'
    AS $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM inserted_routes r JOIN tunnels t ON t.id = r.tunnel_id
    CROSS JOIN LATERAL (SELECT lower(rtrim(coalesce(r.match_hostname, '*.' || r.wildcard_suffix, substring(t.stable_endpoint FROM 9)), '.')) AS hostname) n
    JOIN shared_443_names_v1 a ON a.passthrough
      AND (a.hostname = n.hostname OR (n.hostname LIKE '*.%' AND substring(a.hostname FROM position('.' IN a.hostname) + 1) = substring(n.hostname FROM 3)))
    WHERE r.protocol = 'http' AND r.desired_state <> 'deleted' AND t.desired_state <> 'deleted'
  ) OR EXISTS (
    SELECT 1 FROM inserted_routes r JOIN tunnels t ON t.id = r.tunnel_id
    CROSS JOIN LATERAL (SELECT lower(rtrim(coalesce(r.match_hostname, substring(t.stable_endpoint FROM 9)), '.')) AS hostname) n
    JOIN shared_443_names_v1 b ON NOT b.passthrough
      AND b.hostname IN (n.hostname, '*.' || substring(n.hostname FROM position('.' IN n.hostname) + 1))
    WHERE r.protocol = 'tls' AND r.desired_state <> 'deleted' AND t.desired_state <> 'deleted'
  ) THEN
    RAISE EXCEPTION 'hostname is already published in the other TLS mode on port 443; delete the conflicting route or domain, or choose another hostname'
      USING ERRCODE='23505',CONSTRAINT='shared_443_hostname_mode_conflict';
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.claim_managed_hostname(host text, kind text, resource text, service_port integer DEFAULT 0) RETURNS void
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE claimed text;
BEGIN
 IF EXISTS (SELECT 1 FROM tunnel_address_holds h WHERE h.hostname=host AND (h.kind='incoming' OR h.until>now()) AND NOT (claim_managed_hostname.kind='tunnel' AND h.tunnel_id=resource)) THEN
  RAISE EXCEPTION 'managed hostname is already allocated' USING ERRCODE='23505',CONSTRAINT='managed_hostname_reserved';
 END IF;
 INSERT INTO managed_hostnames(hostname,resource_kind,resource_id,port,domain,machine_id)
 VALUES(host,kind,resource,service_port,substring(host from position('.' in host)+1),CASE WHEN kind='machine' THEN resource ELSE NULL END)
 ON CONFLICT(hostname) DO UPDATE SET hostname=EXCLUDED.hostname
 WHERE managed_hostnames.resource_kind=EXCLUDED.resource_kind AND managed_hostnames.resource_id=EXCLUDED.resource_id AND managed_hostnames.port=EXCLUDED.port
 RETURNING hostname INTO claimed;
 IF claimed IS NULL THEN
  RAISE EXCEPTION 'managed hostname is already allocated' USING ERRCODE='23505',CONSTRAINT='managed_hostname_reserved';
 END IF;
END $$;

CREATE FUNCTION paperboat.claim_public_port_v1(wanted_port integer, wanted_tunnel text, wanted_owner text, pools text[]) RETURNS boolean
    LANGUAGE plpgsql
    AS $$
DECLARE
 refused boolean;
BEGIN
 -- The update takes the row's lock, so a release of the other protocol at the same time waits or is waited for.
 WITH claimed AS (
  INSERT INTO paperboat.tunnel_public_ports AS claim(port,tunnel_id,owner,pool)
  SELECT wanted_port,wanted_tunnel,wanted_owner,p.name FROM unnest(pools) p(name) ORDER BY p.name
  ON CONFLICT (port,pool) DO UPDATE SET (tunnel_id,owner,released_at) = (
   SELECT CASE WHEN takes THEN EXCLUDED.tunnel_id ELSE claim.tunnel_id END, CASE WHEN takes THEN EXCLUDED.owner ELSE claim.owner END,
    CASE WHEN takes THEN NULL ELSE claim.released_at END
   FROM (SELECT claim.tunnel_id=EXCLUDED.tunnel_id OR (claim.released_at IS NOT NULL
    AND (claim.owner=EXCLUDED.owner OR claim.released_at<=now()-paperboat.public_port_hold_v1())) AS takes) rule)
  RETURNING claim.tunnel_id,claim.released_at)
 SELECT EXISTS(SELECT 1 FROM claimed WHERE claimed.tunnel_id<>wanted_tunnel OR claimed.released_at IS NOT NULL) INTO refused;
 RETURN NOT refused;
END $$;

CREATE FUNCTION paperboat.default_tunnel_region_v1(wanted_kind text, wanted_id text) RETURNS TABLE(id text, own boolean)
    LANGUAGE plpgsql STABLE
    AS $$
BEGIN
 own := EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p WHERE p.capability='tunnel' AND p.mode='self-hosted-only'
  AND p.scope_kind=wanted_kind AND p.scope_id=wanted_id);
 IF own THEN
  SELECT r.id INTO id FROM paperboat.own_tunnel_regions_v1(wanted_kind,wanted_id) r ORDER BY r.online DESC,r.rank LIMIT 1;
 ELSE
  SELECT o.id INTO id FROM paperboat.operator_regions o
   LEFT JOIN paperboat.workspace_edge_sets s ON s.mode='managed-only' AND s.scope_kind=wanted_kind AND s.scope_id=wanted_id
   ORDER BY o.enabled DESC,
    EXISTS (SELECT 1 FROM paperboat.managed_node_authority m JOIN paperboat.control_tunnel_nodes n ON n.id=m.node_id
     WHERE m.region_id=o.id AND m.retired_at IS NULL AND n.roles @> ARRAY['edge']::text[] AND n.state='ready' AND n.ready
      AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.public_ingress_verified_at IS NOT NULL) DESC,
    array_position(s.regions,o.id) NULLS LAST,o.id LIMIT 1;
 END IF;
 RETURN NEXT;
END $$;

CREATE FUNCTION paperboat.delete_access_keys() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  DELETE FROM paperboat.access_keys WHERE resource_kind = TG_ARGV[0] AND resource_id = OLD.id;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.delete_preview_viewer_policies() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  DELETE FROM paperboat.browser_viewer_policies WHERE resource_kind = 'preview' AND resource_id = OLD.id;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.delete_tunnel_viewer_policy() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  DELETE FROM paperboat.browser_viewer_policies WHERE resource_kind = 'tunnel' AND resource_id = OLD.id;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.endpoint_assignment_changed() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF TG_OP = 'INSERT' OR (OLD.desired, OLD.generation, OLD.edge_process_epoch, OLD.carrier_session_id)
     IS DISTINCT FROM (NEW.desired, NEW.generation, NEW.edge_process_epoch, NEW.carrier_session_id) THEN
    NEW.changed_at := clock_timestamp();
  END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.endpoint_carrier_changed() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  UPDATE paperboat.endpoint_edge_assignments SET changed_at = clock_timestamp()
  WHERE edge_node_id = NEW.edge_node_id AND carrier_session_id = NEW.session_id;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.endpoint_changed() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  UPDATE paperboat.endpoint_edge_assignments SET changed_at = clock_timestamp() WHERE endpoint_id = NEW.id;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.endpoint_lease_changed() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  UPDATE paperboat.endpoint_edge_assignments x SET changed_at = clock_timestamp()
  FROM paperboat.endpoints e WHERE e.preview_lease_id = NEW.id AND x.endpoint_id = e.id;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.endpoint_route_changed() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  UPDATE paperboat.endpoint_edge_assignments SET changed_at = clock_timestamp() WHERE route_id = NEW.id;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.endpoint_route_ready(wanted_route text, at timestamp with time zone, every_holder boolean) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT coalesce(CASE WHEN every_holder THEN bool_and(x.observed_ready AND n.carriers_reported_at>at-interval '2 minutes')
  ELSE bool_or(x.observed_ready AND n.carriers_reported_at>at-interval '2 minutes') END,false)
 FROM paperboat.endpoint_edge_assignments x
 JOIN paperboat.endpoints e ON e.id=x.endpoint_id AND e.desired_state='active'
 JOIN paperboat.endpoint_routes er ON er.id=x.route_id
 JOIN paperboat.runtime_carrier_attachments ra ON ra.machine_id=e.agent_machine_id AND ra.edge_node_id=x.edge_node_id
  AND ra.edge_process_epoch=x.edge_process_epoch AND ra.session_id=x.carrier_session_id
 JOIN paperboat.control_tunnel_nodes n ON n.id=x.edge_node_id AND n.process_epoch=x.edge_process_epoch
 WHERE x.route_id=wanted_route AND x.desired='active' AND ra.expires_at>at AND ra.drain_until IS NULL AND (NOT every_holder OR ra.ready OR ra.ever_ready OR ra.attached_at>now()-interval '45 seconds')
  AND n.state='ready' AND n.ready AND n.roles @> ARRAY['edge']::text[]
  AND n.registry_expires_at>at AND n.last_heartbeat_at>at-interval '15 seconds' AND n.drain_deadline IS NULL
  AND CASE e.kind WHEN 'tunnel' THEN paperboat.node_route_eligible(n.id,e.account_id,er.tunnel_route_id)
   ELSE paperboat.node_preview_eligible(n.id,e.account_id,e.preview_lease_id) END);
END
$$;

CREATE FUNCTION paperboat.enforce_preview_tunnel_domain_hostname_claim_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
  candidate text := lower(trim(NEW.hostname));
  conflict_exists boolean;
BEGIN
  IF NEW.deleted_at IS NOT NULL THEN
    RETURN NEW;
  END IF;

  PERFORM pg_advisory_xact_lock(hashtextextended(candidate, 145));

  IF TG_TABLE_NAME = 'preview_domains' THEN
    SELECT EXISTS (
      SELECT 1
      FROM tunnel_domains AS other
      WHERE other.hostname = candidate
        AND (
          other.deleted_at IS NULL
          OR (other.account_id <> NEW.account_id AND other.quarantine_until > now())
        )
      UNION ALL
      SELECT 1
      FROM preview_domains AS other
      WHERE other.id <> NEW.id
        AND other.hostname = candidate
        AND (
          other.deleted_at IS NULL
          OR (other.account_id <> NEW.account_id AND other.quarantine_until > now())
        )
      LIMIT 1
    ) INTO conflict_exists;
  ELSE
    SELECT EXISTS (
      SELECT 1
      FROM preview_domains AS other
      WHERE other.hostname = candidate
        AND (
          other.deleted_at IS NULL
          OR (other.account_id <> NEW.account_id AND other.quarantine_until > now())
        )
        AND NOT EXISTS (SELECT 1 FROM preview_handovers h WHERE h.preview_id = other.preview_id AND h.tunnel_id = NEW.tunnel_id)
      UNION ALL
      SELECT 1
      FROM tunnel_domains AS other
      WHERE other.id <> NEW.id
        AND other.hostname = candidate
        AND (
          other.deleted_at IS NULL
          OR (other.account_id <> NEW.account_id AND other.quarantine_until > now())
        )
      LIMIT 1
    ) INTO conflict_exists;
  END IF;

  IF conflict_exists THEN
    RAISE unique_violation USING
      CONSTRAINT = 'domain_bindings_live_hostname_unique',
      MESSAGE = 'custom domain hostname is already claimed';
  END IF;
  RETURN NEW;
END
$$;

CREATE FUNCTION paperboat.forget_name_refusals() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 DELETE FROM paperboat.edge_refusals WHERE hostname = NEW.hostname;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.free_public_port_v1(wanted_tunnel text, lowest integer, highest integer, origin text) RETURNS integer
    LANGUAGE plpgsql
    AS $_$
DECLARE
 scope record;
 pools text[];
 found_port integer;
 preferred integer := substring(origin from ':([0-9]{1,5})$')::integer;
 named boolean;
BEGIN
 SELECT CASE WHEN owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(owner_team_id,account_id) AS id
  INTO scope FROM paperboat.tunnels WHERE id=wanted_tunnel;
 pools := paperboat.tunnel_port_pools_v1(wanted_tunnel);
 IF preferred BETWEEN lowest AND highest THEN
  -- Until DNS has the region's name, the wildcard above it answers with other regions' edges: then the number must be nobody's.
  SELECT EXISTS (SELECT 1 FROM paperboat.tunnels t JOIN paperboat.edge_dns_publications d
   ON d.owner_id='tunnel_region:'||paperboat.tunnel_region_label_v1(scope.kind,scope.id,t.entry_region,position(':' in pools[1])>0)
   WHERE t.id=wanted_tunnel AND d.state='verified' AND d.desired_addresses<>'[]'::jsonb) INTO named;
  IF NOT EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports p WHERE p.port=preferred AND (p.pool=ANY(pools) OR NOT named)
   AND (p.released_at IS NULL OR (p.owner<>scope.kind||':'||scope.id AND p.released_at>now()-paperboat.public_port_hold_v1()))) THEN
   RETURN preferred;
  END IF;
 END IF;
 SELECT n INTO found_port FROM generate_series(lowest,highest) n
  WHERE NOT EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports p WHERE p.port=n
   AND (p.released_at IS NULL OR (p.owner<>scope.kind||':'||scope.id AND p.released_at>now()-paperboat.public_port_hold_v1()))) ORDER BY n LIMIT 1;
 IF found_port IS NULL THEN
  SELECT n INTO found_port FROM generate_series(lowest,highest) n
   WHERE NOT EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports p WHERE p.port=n AND p.pool=ANY(pools)
    AND (p.released_at IS NULL OR (p.owner<>scope.kind||':'||scope.id AND p.released_at>now()-paperboat.public_port_hold_v1()))) ORDER BY n LIMIT 1;
 END IF;
 RETURN found_port;
END $_$;

CREATE FUNCTION paperboat.lazy_tunnel_route_target() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 IF EXISTS (SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id = NEW.tunnel_id AND l.owner_session_kind = 'lazy_runtime')
  AND NOT EXISTS (SELECT 1 FROM tunnels t JOIN lazy_access_policies p ON 'https://' || p.hostname = t.stable_endpoint
   WHERE t.id = NEW.tunnel_id AND p.machine_id = t.created_by_host_id AND p.account_id = t.account_id
    AND p.target_scheme = NEW.origin_scheme AND p.target_address = NEW.origin_address AND p.deleted_at IS NULL) THEN
  RAISE EXCEPTION 'the tunnel does not lead to the service its name belongs to' USING ERRCODE = '23514';
 END IF;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.listed_tunnel_ids(actor text, workspace_set boolean, workspace_team text, q text, state text, lifetime text, owner text, machine text, after_created_at timestamp with time zone, after_id text, row_limit integer) RETURNS SETOF text
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_custom_plan'
    AS $$
#variable_conflict use_column
BEGIN
 -- Without a team only the account's own machines count (hosts below): no tunnel on one of them, no list.
 IF NOT EXISTS(SELECT 1 FROM team_members AS tm WHERE tm.account_id = actor AND tm.active)
  AND NOT EXISTS(SELECT 1 FROM user_machines AS m JOIN tunnels AS t ON t.created_by_host_id = m.id
   WHERE m.user_id = actor AND (listed_tunnel_ids.state IN ('all','ended','stopped','expired','owner_disconnected','deleted') OR t.deleted_at IS NULL)) THEN
  RETURN;
 END IF;
 RETURN QUERY
 WITH rules AS (
   -- The allow rules for tunnel_manage in the account's teams whose subject may be the account (any role: a superset).
   SELECT tm.team_id, r.policy_id, r.target_kind, r.target_id FROM team_members AS tm
   JOIN workspace_policies AS p ON p.team_id = tm.team_id
   JOIN workspace_policy_rules AS r ON r.policy_id = p.id AND r.action = 'tunnel_manage' AND NOT r.deny
   WHERE tm.account_id = actor AND tm.active
     AND (r.subject_kind IN ('all', 'role') OR (r.subject_kind = 'account' AND r.subject_id = actor)
       OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups AS g
         WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = actor)))
 ), targets AS (
   SELECT r.team_id, r.target_id AS machine_id FROM rules AS r WHERE r.target_kind = 'machine'
   UNION
   SELECT r.team_id, tg.machine_id FROM rules AS r
   JOIN workspace_policy_tags AS tg ON tg.policy_id = r.policy_id AND tg.tag = r.target_id WHERE r.target_kind = 'tag'
 ), hosts AS (
   SELECT m.id FROM user_machines AS m WHERE m.user_id = actor AND m.owner_team_id IS NULL
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN targets AS t ON t.team_id = b.team_id AND t.machine_id = b.resource_id
   WHERE b.resource_kind = 'machine' AND b.active
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN rules AS r ON r.team_id = b.team_id AND r.target_kind = 'all_machines'
   WHERE b.resource_kind = 'machine' AND b.active
 ), candidates AS MATERIALIZED (
  SELECT t.id, t.account_id, t.owner_team_id, t.access_mode, t.created_by_host_id AS host_id, t.created_at,
   t.deleted_at IS NOT NULL AS deleted, l.tunnel_id IS NOT NULL AS leased,
   -- Not EXISTS: the planner would hash every tunnel shared with the workspace for the few that have no team.
   CASE WHEN workspace_team IS NOT NULL AND t.owner_team_id IS NULL THEN (SELECT b.active FROM team_resource_bindings AS b
    WHERE b.team_id = workspace_team AND b.resource_kind = 'tunnel' AND b.resource_id = t.id AND b.owner_account = t.account_id AND b.active LIMIT 1) END AS bound
  FROM tunnels AS t LEFT JOIN tunnel_leases AS l ON l.tunnel_id = t.id
  WHERE t.created_by_host_id IN (SELECT hosts.id FROM hosts)
    AND (t.account_id = actor OR t.access_mode IN ('private', 'team'))
    -- What workspace_tunnel_management_decision asks of the tunnel's own row, before any permission is looked up.
    AND (NOT workspace_set OR CASE WHEN workspace_team IS NULL THEN t.owner_team_id IS NULL AND t.account_id = actor
     ELSE t.owner_team_id = workspace_team OR t.owner_team_id IS NULL END)
    AND (q='' OR position(lower(q) in lower(t.id||' '||t.name||' '||t.stable_endpoint||' '||t.created_by_host_id))>0)
    AND (lifetime='' OR (lifetime='temporary') = (l.tunnel_id IS NOT NULL))
    -- The states of a live tunnel, as a condition its index answers: the CASE below hides deleted_at from the planner.
    AND (state IN ('all','ended','stopped','expired','owner_disconnected','deleted') OR t.deleted_at IS NULL)
    AND CASE state
     WHEN '' THEN true
     WHEN 'all' THEN t.deleted_at IS NULL OR l.tunnel_id IS NOT NULL
     WHEN 'live' THEN t.desired_state='active' AND (t.expires_at IS NULL OR t.expires_at>now())
     WHEN 'expired' THEN l.end_reason='expired' OR (t.deleted_at IS NULL AND t.expires_at<=now())
     WHEN 'ended' THEN l.end_reason IS NOT NULL OR (t.deleted_at IS NULL AND t.expires_at<=now())
     WHEN 'stopped' THEN l.end_reason IN ('stopped','failed')
     WHEN 'owner_disconnected' THEN l.end_reason='owner_lost'
     WHEN 'connecting' THEN l.tunnel_id IS NOT NULL AND t.desired_state='active' AND t.summary_code<>'ready'
     WHEN 'ready' THEN l.tunnel_id IS NOT NULL AND t.desired_state='active' AND t.summary_code='ready'
     WHEN 'deleted' THEN t.deleted_at IS NOT NULL AND l.tunnel_id IS NULL
     ELSE t.desired_state=state END
    AND (owner='' OR (owner='mine' AND t.account_id=actor) OR (owner='shared' AND t.account_id<>actor) OR t.account_id=owner)
    AND (machine='' OR t.created_by_host_id=machine)
    AND (after_created_at IS NULL OR (t.created_at, t.id) < (after_created_at, after_id))
 ), groups AS MATERIALIZED (
  -- The decisions below read of a tunnel its owner, team, access, machine and whether it is deleted, temporary or shared with
  -- the workspace: tunnels alike in all of these get one decision, on any one of them.
  SELECT c.account_id, c.owner_team_id, c.access_mode, c.host_id, c.deleted, min(c.id) AS one,
   array_agg(c.id) AS ids, array_agg(c.created_at) AS created
  FROM candidates AS c GROUP BY c.account_id, c.owner_team_id, c.access_mode, c.host_id, c.deleted, c.leased, c.bound
 ), used AS MATERIALIZED (
  SELECT m.* FROM user_machines AS m WHERE m.deleted_at IS NULL AND m.id = ANY(ARRAY(SELECT g.host_id FROM groups AS g))
 ), host_rights AS MATERIALIZED (
  SELECT m.id, machine_capability_allowed(actor, m.id, 'tunnel_manage') AS manage FROM used AS m
  WHERE m.id IN (SELECT g.host_id FROM groups AS g WHERE g.owner_team_id IS NULL)
 ), team_rights AS MATERIALIZED (
  SELECT t.id, t.team_id, workspace_publisher_host_capability_allowed(actor, t.team_id, t.id, 'tunnel_manage') AS manage
  FROM (SELECT g.host_id AS id, g.owner_team_id AS team_id FROM groups AS g WHERE g.owner_team_id IS NOT NULL
   UNION SELECT m.id, workspace_team FROM used AS m WHERE workspace_team IS NOT NULL) AS t
 )
 SELECT x.id FROM groups AS g JOIN used AS m ON m.id = g.host_id
  LEFT JOIN host_rights AS h ON h.id = m.id
  LEFT JOIN team_rights AS own ON own.id = m.id AND own.team_id = g.owner_team_id
  LEFT JOIN team_rights AS ws ON ws.id = m.id AND ws.team_id = workspace_team
  CROSS JOIN LATERAL unnest(g.ids, g.created) AS x(id, created_at)
 WHERE tunnel_management_decision(actor, g.one, g.account_id, g.owner_team_id, g.access_mode, g.deleted, m.user_id,
   m.owner_team_id, m.configured_capabilities, own.manage, h.manage)
  -- For the workspace's own tunnel that was this very decision.
  AND (NOT workspace_set OR g.owner_team_id = workspace_team OR workspace_tunnel_management_decision(actor, workspace_team, g.one,
   g.account_id, g.owner_team_id, g.access_mode, m.user_id, m.owner_team_id, m.configured_capabilities, ws.manage))
 ORDER BY x.created_at DESC, x.id DESC
 LIMIT row_limit;
END $$;

CREATE FUNCTION paperboat.machine_made_tunnel_open(actor text, team text, tunnel text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $_$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM tunnels t JOIN user_machines m ON m.id = t.created_by_host_id AND m.owner_team_id = $2
   WHERE t.id = $3 AND t.owner_team_id = $2 AND t.created_by_actor_id = m.id AND NOT isempty(workspace_policy_ports($1, $2, m.id, 'tunnel_manage'))));
END
$_$;

CREATE FUNCTION paperboat.machine_tunnel_teams_v1(wanted_machine text) RETURNS TABLE(team_id text)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY SELECT t.owner_team_id FROM user_machines m
 JOIN tunnels t ON t.created_by_host_id=m.id AND t.account_id=m.user_id AND t.owner_team_id IS NOT NULL AND t.owner_team_id IS DISTINCT FROM m.owner_team_id
 WHERE m.id=wanted_machine AND t.deleted_at IS NULL AND t.desired_state='active' AND (t.expires_at IS NULL OR t.expires_at>now())
  AND NOT EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=t.id AND (l.end_reason IS NOT NULL OR l.lease_deadline<=now()))
  AND team_paid_entitled(t.owner_team_id) AND workspace_tunnel_stands(t.account_id,t.owner_team_id,t.id)
 GROUP BY t.owner_team_id ORDER BY min(t.created_at),t.owner_team_id LIMIT 6;
END $$;

CREATE FUNCTION paperboat.manageable_preview_ids(actor text, workspace_set boolean, workspace_team text, q text, state text, owner text, machine text) RETURNS SETOF text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT manageable_preview_ids(actor, workspace_set, workspace_team, q, state, owner, machine, NULL, NULL, NULL);
$$;

CREATE FUNCTION paperboat.manageable_preview_ids(actor text, workspace_set boolean, workspace_team text, q text, state text, owner text, machine text, after_created_at timestamp with time zone, after_id text, row_limit integer) RETURNS SETOF text
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_custom_plan'
    AS $$
#variable_conflict use_column
BEGIN
 -- Without a team only the account's own machines count (hosts below): no preview on one of them, no list.
 IF NOT EXISTS(SELECT 1 FROM team_members AS tm WHERE tm.account_id = actor AND tm.active)
  AND NOT EXISTS(SELECT 1 FROM user_machines AS m JOIN preview_leases AS p ON p.owner_machine_id = m.id
   WHERE m.user_id = actor AND (manageable_preview_ids.state IN ('','ended','owner_disconnected','expired','stopped') OR p.terminal_state='active')) THEN
  RETURN;
 END IF;
 RETURN QUERY
 WITH rules AS (
   -- The allow rules for preview_manage in the account's teams whose subject may be the account (any role: a superset).
   SELECT tm.team_id, r.policy_id, r.target_kind, r.target_id FROM team_members AS tm
   JOIN workspace_policies AS p ON p.team_id = tm.team_id
   JOIN workspace_policy_rules AS r ON r.policy_id = p.id AND r.action = 'preview_manage' AND NOT r.deny
   WHERE tm.account_id = actor AND tm.active
     AND (r.subject_kind IN ('all', 'role') OR (r.subject_kind = 'account' AND r.subject_id = actor)
       OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups AS g
         WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = actor)))
 ), targets AS (
   SELECT r.team_id, r.target_id AS machine_id FROM rules AS r WHERE r.target_kind = 'machine'
   UNION
   SELECT r.team_id, tg.machine_id FROM rules AS r
   JOIN workspace_policy_tags AS tg ON tg.policy_id = r.policy_id AND tg.tag = r.target_id WHERE r.target_kind = 'tag'
 ), hosts AS (
   SELECT m.id FROM user_machines AS m WHERE m.user_id = actor AND m.owner_team_id IS NULL
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN targets AS t ON t.team_id = b.team_id AND t.machine_id = b.resource_id
   WHERE b.resource_kind = 'machine' AND b.active
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN rules AS r ON r.team_id = b.team_id AND r.target_kind = 'all_machines'
   WHERE b.resource_kind = 'machine' AND b.active
 ), candidates AS MATERIALIZED (
  SELECT p.id, p.account_id, p.owner_team_id, p.owner_machine_id, p.access_mode, p.created_at FROM preview_leases AS p
  WHERE NOT EXISTS(SELECT 1 FROM preview_handovers AS h WHERE h.preview_id = p.id)
    AND p.owner_machine_id IN (SELECT m.id FROM hosts JOIN user_machines AS m ON m.id = hosts.id
    WHERE m.deleted_at IS NULL AND (machine='' OR m.id=machine))
    AND (p.account_id = actor OR p.access_mode IN ('private', 'team'))
    AND (q='' OR position(lower(q) in lower(p.id||' '||p.endpoint||' '||p.owner_machine_id))>0)
    AND (state='' OR CASE WHEN p.terminal_state='owner_lost' THEN 'owner_disconnected' WHEN p.terminal_state='expired' THEN 'expired' WHEN p.terminal_state IN ('stopped','failed') THEN 'stopped' WHEN p.allocation_state<>'ready' THEN 'allocating' WHEN p.edge_state<>'ready' OR p.origin_state<>'ready' THEN 'connecting' ELSE 'ready' END=state OR (state='active' AND p.terminal_state='active')
      OR (state='ended' AND p.terminal_state<>'active'))
    -- The states of a live preview, as a condition its index answers: the CASE above hides terminal_state from the planner.
    AND (state IN ('','ended','owner_disconnected','expired','stopped') OR p.terminal_state='active')
    AND (owner='' OR (owner='mine' AND p.account_id=actor) OR (owner='shared' AND p.account_id<>actor) OR p.account_id=owner)
    AND (after_created_at IS NULL OR (p.created_at, p.id) < (after_created_at, after_id))
 ), used AS MATERIALIZED (
  SELECT m.* FROM user_machines AS m WHERE m.deleted_at IS NULL AND m.id IN (SELECT c.owner_machine_id FROM candidates AS c)
 ), host_rights AS MATERIALIZED (
  SELECT m.id, machine_capability_allowed(actor, m.id, 'preview_manage') AS manage FROM used AS m
 ), team_rights AS MATERIALIZED (
  SELECT m.id, t.team_id, workspace_publisher_host_capability_allowed(actor, t.team_id, m.id, 'preview_manage') AS manage
  FROM used AS m CROSS JOIN (SELECT c.owner_team_id AS team_id FROM candidates AS c WHERE c.owner_team_id IS NOT NULL
   UNION SELECT workspace_team WHERE workspace_team IS NOT NULL) AS t
 )
 -- Newest first, decided one row at a time until the page is full (OFFSET 0 keeps the order below the filter).
 SELECT x.id FROM (
  SELECT c.id, c.account_id, c.owner_team_id, c.access_mode, m.user_id AS host_user, m.owner_team_id AS host_team,
   m.configured_capabilities AS host_capabilities, own.manage AS own_manage, h.manage AS host_manage, ws.manage AS ws_manage
  FROM candidates AS c JOIN used AS m ON m.id = c.owner_machine_id
   LEFT JOIN host_rights AS h ON h.id = m.id
   LEFT JOIN team_rights AS own ON own.id = m.id AND own.team_id = c.owner_team_id
   LEFT JOIN team_rights AS ws ON ws.id = m.id AND ws.team_id = workspace_team
  ORDER BY c.created_at DESC, c.id DESC OFFSET 0
 ) AS x
 WHERE preview_management_decision(actor, x.id, x.account_id, x.owner_team_id, x.access_mode, x.host_user, x.host_team,
   x.host_capabilities, x.own_manage, x.host_manage)
  AND (NOT workspace_set OR workspace_preview_management_decision(actor, workspace_team, x.id, x.account_id, x.owner_team_id,
   x.access_mode, x.host_user, x.host_team, x.host_capabilities, x.ws_manage))
 LIMIT row_limit;
END;
$$;

CREATE FUNCTION paperboat.manageable_tunnel_ids(actor text, workspace_set boolean, workspace_team text, q text, state text, owner text, machine text) RETURNS SETOF text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT manageable_tunnel_ids(actor, workspace_set, workspace_team, q, state, owner, machine, NULL, NULL, NULL);
$$;

CREATE FUNCTION paperboat.manageable_tunnel_ids(actor text, workspace_set boolean, workspace_team text, q text, state text, owner text, machine text, after_created_at timestamp with time zone, after_id text, row_limit integer) RETURNS SETOF text
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_custom_plan'
    AS $$
#variable_conflict use_column
BEGIN
 -- Without a team only the account's own machines count (hosts below): no tunnel on one of them, no list.
 IF NOT EXISTS(SELECT 1 FROM team_members AS tm WHERE tm.account_id = actor AND tm.active)
  AND NOT EXISTS(SELECT 1 FROM user_machines AS m JOIN tunnels AS t ON t.created_by_host_id = m.id WHERE m.user_id = actor) THEN
  RETURN;
 END IF;
 RETURN QUERY
 WITH rules AS (
   -- The allow rules for tunnel_manage in the account's teams whose subject may be the account (any role: a superset).
   SELECT tm.team_id, r.policy_id, r.target_kind, r.target_id FROM team_members AS tm
   JOIN workspace_policies AS p ON p.team_id = tm.team_id
   JOIN workspace_policy_rules AS r ON r.policy_id = p.id AND r.action = 'tunnel_manage' AND NOT r.deny
   WHERE tm.account_id = actor AND tm.active
     AND (r.subject_kind IN ('all', 'role') OR (r.subject_kind = 'account' AND r.subject_id = actor)
       OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups AS g
         WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = actor)))
 ), targets AS (
   SELECT r.team_id, r.target_id AS machine_id FROM rules AS r WHERE r.target_kind = 'machine'
   UNION
   SELECT r.team_id, tg.machine_id FROM rules AS r
   JOIN workspace_policy_tags AS tg ON tg.policy_id = r.policy_id AND tg.tag = r.target_id WHERE r.target_kind = 'tag'
 ), hosts AS (
   SELECT m.id FROM user_machines AS m WHERE m.user_id = actor AND m.owner_team_id IS NULL
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN targets AS t ON t.team_id = b.team_id AND t.machine_id = b.resource_id
   WHERE b.resource_kind = 'machine' AND b.active
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN rules AS r ON r.team_id = b.team_id AND r.target_kind = 'all_machines'
   WHERE b.resource_kind = 'machine' AND b.active
 ), candidates AS MATERIALIZED (
  SELECT t.* FROM tunnels AS t
  WHERE t.created_by_host_id IN (SELECT hosts.id FROM hosts)
    AND (t.account_id = actor OR t.access_mode IN ('private', 'team'))
    AND (q='' OR position(lower(q) in lower(t.id||' '||t.name||' '||t.stable_endpoint||' '||t.created_by_host_id))>0)
    AND CASE state
      WHEN '' THEN t.desired_state<>'deleted'
      WHEN 'live' THEN t.desired_state='active' AND (t.expires_at IS NULL OR t.expires_at>now())
      WHEN 'expired' THEN t.desired_state='active' AND t.expires_at<=now()
      ELSE t.desired_state=state END
    AND (owner='' OR (owner='mine' AND t.account_id=actor) OR (owner='shared' AND t.account_id<>actor) OR t.account_id=owner)
    AND (machine='' OR t.created_by_host_id=machine)
    AND (after_created_at IS NULL OR (t.created_at, t.id) < (after_created_at, after_id))
 ), used AS MATERIALIZED (
  SELECT m.* FROM user_machines AS m WHERE m.deleted_at IS NULL AND m.id IN (SELECT t.created_by_host_id FROM candidates AS t)
 ), host_rights AS MATERIALIZED (
  SELECT m.id, machine_capability_allowed(actor, m.id, 'tunnel_manage') AS manage FROM used AS m
 ), team_rights AS MATERIALIZED (
  SELECT m.id, t.team_id, workspace_publisher_host_capability_allowed(actor, t.team_id, m.id, 'tunnel_manage') AS manage
  FROM used AS m CROSS JOIN (SELECT c.owner_team_id AS team_id FROM candidates AS c WHERE c.owner_team_id IS NOT NULL
   UNION SELECT workspace_team WHERE workspace_team IS NOT NULL) AS t
 )
 -- Newest first, decided one row at a time until the page is full (OFFSET 0 keeps the order below the filter);
 -- the permission checks run only for the rows that get that far.
 SELECT x.id FROM (
  SELECT t.id, t.account_id, t.owner_team_id, t.access_mode, t.deleted_at IS NOT NULL AS deleted, m.id AS host_id,
   m.user_id AS host_user, m.owner_team_id AS host_team, m.configured_capabilities AS host_capabilities,
   h.manage AS host_manage, own.manage AS own_team_manage, ws.manage AS ws_team_manage
  FROM candidates AS t JOIN used AS m ON m.id = t.created_by_host_id
   LEFT JOIN host_rights AS h ON h.id = m.id
   LEFT JOIN team_rights AS own ON own.id = m.id AND own.team_id = t.owner_team_id
   LEFT JOIN team_rights AS ws ON ws.id = m.id AND ws.team_id = workspace_team
  ORDER BY t.created_at DESC, t.id DESC OFFSET 0
 ) AS x
 WHERE tunnel_management_decision(actor, x.id, x.account_id, x.owner_team_id, x.access_mode, x.deleted, x.host_user,
   x.host_team, x.host_capabilities, x.own_team_manage, x.host_manage)
  AND (NOT workspace_set OR workspace_tunnel_management_decision(actor, workspace_team, x.id, x.account_id, x.owner_team_id,
   x.access_mode, x.host_user, x.host_team, x.host_capabilities, x.ws_team_manage))
 LIMIT row_limit;
END;
$$;

CREATE FUNCTION paperboat.move_public_ports_v1(wanted_tunnel text, wanted_owner text, pools text[]) RETURNS void
    LANGUAGE plpgsql
    AS $$
DECLARE
 held record;
 switched boolean := EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports c WHERE c.tunnel_id=wanted_tunnel AND c.released_at IS NULL
  AND (position(':' in c.pool)>0)<>(position(':' in pools[1])>0)); -- only pools of own nodes have a ':'
 fresh integer;
BEGIN
 FOR held IN SELECT DISTINCT r.public_tcp_port AS port,t.name FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id
  WHERE r.tunnel_id=wanted_tunnel AND r.protocol IN ('tcp','udp') AND r.desired_state <> 'deleted' ORDER BY 1 LOOP
  CONTINUE WHEN paperboat.claim_public_port_v1(held.port,wanted_tunnel,wanted_owner,pools);
  IF switched THEN
   PERFORM pg_advisory_xact_lock(1885686836); -- as CreateTunnelRoute: held before a number is chosen
   fresh := paperboat.free_public_port_v1(wanted_tunnel,10000,59999,''); -- edgeports.PublicTCPMin and PublicTCPMax
  END IF;
  IF fresh IS NULL THEN
   -- Shown to the user as it is (selfhost.portTaken, tunnelv1.translate).
   RAISE EXCEPTION 'Public port % of tunnel "%" is already used by another tunnel in the region it has to move to. Delete that TCP or UDP route or the tunnel, make this change, then add it again to get a new port.', held.port, held.name
    USING ERRCODE='23505',CONSTRAINT='tunnel_public_ports_owner';
  END IF;
  -- tunnel_public_port_claim_v1 claims the new number and releases the old one in every pool.
  UPDATE paperboat.tunnel_routes SET public_tcp_port=fresh,updated_at=now()
   WHERE tunnel_id=wanted_tunnel AND public_tcp_port=held.port AND protocol IN ('tcp','udp') AND desired_state <> 'deleted';
  fresh := NULL;
 END LOOP;
 IF switched THEN -- nothing leads to the old region any more: its numbers are anybody's at once
  DELETE FROM paperboat.tunnel_public_ports WHERE tunnel_id=wanted_tunnel AND pool<>ALL(pools);
 END IF;
 UPDATE paperboat.tunnel_public_ports SET released_at=now() WHERE tunnel_id=wanted_tunnel AND released_at IS NULL AND pool<>ALL(pools);
END $$;

CREATE FUNCTION paperboat.node_preview_eligible(wanted_node text, wanted_account text, wanted_preview text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.preview_leases p JOIN paperboat.control_tunnel_nodes ingress ON ingress.id=wanted_node WHERE p.id=wanted_preview AND p.account_id=wanted_account
 AND paperboat.node_workspace_edge_eligible(wanted_node,wanted_account,p.owner_team_id)
 AND(paperboat.workspace_edge_mode(wanted_account,p.owner_team_id)='managed-only' OR ((wanted_node IN(SELECT node_id FROM paperboat.publication_edge_nodes('preview',p.id)) OR paperboat.publication_edge_node_draining_held('preview',p.id,wanted_node)) AND EXISTS(SELECT 1 FROM paperboat.preview_domains d WHERE d.preview_id=p.id AND d.account_id=wanted_account AND d.deleted_at IS NULL AND paperboat.workspace_domain_verified(d.workspace_domain_id) AND d.conflict_state='clear' AND paperboat.selfhost_publication_hostname_allowed(d.hostname) AND (ingress.public_ingress_ipv4 IS NOT NULL OR ingress.public_ingress_ipv6 IS NOT NULL))))));
END
$$;

CREATE FUNCTION paperboat.node_serves_runtime_carrier(wanted_node text, wanted_account text, wanted_team text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT EXISTS (SELECT 1 FROM paperboat.control_tunnel_nodes n WHERE n.id=wanted_node
 AND ((n.ready AND n.state='ready') OR (n.state='draining' AND n.drain_deadline>now()))
 AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
 AND n.last_heartbeat_at>now()-interval '30 seconds' AND n.registry_expires_at>now()
 AND (n.drain_deadline IS NULL OR n.drain_deadline>now())
 AND (paperboat.node_edge_eligible_core(n.id,wanted_account,wanted_team) OR paperboat.node_managed_edge_eligible(n.id,wanted_account,wanted_team))));
END
$$;

CREATE FUNCTION paperboat.notify_carrier_route() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'carrier:' || CASE WHEN TG_OP = 'DELETE' THEN OLD.route_id ELSE NEW.route_id END);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.notify_edge_assignment() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'edge:' || CASE WHEN TG_OP = 'DELETE' THEN OLD.edge_node_id ELSE NEW.edge_node_id END);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.notify_route_carrier() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'carrier:' || NEW.id);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.notify_team_tunnel_carriers() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'carrier:' || a.route_id) FROM paperboat.tunnels t JOIN paperboat.runtime_carrier_attachments a ON a.machine_id = t.created_by_host_id
   WHERE t.id = CASE WHEN TG_TABLE_NAME = 'tunnels' THEN to_jsonb(NEW)->>'id' ELSE to_jsonb(NEW)->>'tunnel_id' END AND t.owner_team_id IS NOT NULL;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.own_tunnel_regions_v1(wanted_kind text, wanted_id text) RETURNS TABLE(id text, name text, online boolean, rank bigint)
    LANGUAGE sql STABLE
    AS $$
 SELECT r.id,r.name,r.online,row_number() OVER (ORDER BY array_position(s.regions,r.id) NULLS LAST,r.id)
 FROM (SELECT x.region AS id,coalesce(min(mine.display_name),min(named.display_name),x.region) AS name,
   bool_or(n.state='ready' AND n.ready AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds'
    AND n.public_ingress_failed_at IS NULL) IS TRUE AS online
  FROM paperboat.selfhost_pool_policies p
  JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active' AND i.scope_kind<>'global'
   AND paperboat.selfhost_node_usable_v1(i.id,p.scope_kind,p.scope_id)
  JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
  CROSS JOIN LATERAL (SELECT paperboat.node_region_v1(n.id,p.scope_kind,p.scope_id) AS region) x
  LEFT JOIN paperboat.selfhost_regions mine ON mine.scope_kind=wanted_kind AND mine.scope_id=wanted_id AND mine.slug=x.region
  LEFT JOIN paperboat.selfhost_regions named ON wanted_kind='account' AND named.scope_kind='team' AND named.slug=x.region
   AND EXISTS (SELECT 1 FROM paperboat.selfhost_node_scopes u WHERE u.installation_id=i.id AND u.scope_kind=named.scope_kind AND u.scope_id=named.scope_id)
   AND paperboat.selfhost_scope_visible(named.scope_kind,named.scope_id,wanted_id)
  WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=wanted_kind AND p.scope_id=wanted_id AND x.region IS NOT NULL GROUP BY x.region) r
 LEFT JOIN paperboat.workspace_edge_sets s ON s.scope_kind=wanted_kind AND s.scope_id=wanted_id AND s.mode='self-hosted-only'
$$;

CREATE FUNCTION paperboat.pickable_tunnel_regions_v1(wanted_kind text, wanted_id text) RETURNS TABLE(id text, name text, online boolean, rank bigint)
    LANGUAGE sql STABLE
    AS $$
 SELECT r.id,r.name,r.online,r.rank FROM paperboat.workspace_edge_sets s
 CROSS JOIN LATERAL paperboat.own_tunnel_regions_v1(wanted_kind,wanted_id) r
 WHERE s.scope_kind=wanted_kind AND s.scope_id=wanted_id AND s.mode='self-hosted-only' AND s.chosen AND r.id=ANY(s.regions)
$$;

CREATE FUNCTION paperboat.preview_bound_to_team(team text, preview_id text, preview_account text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=team
  AND b.resource_kind='preview' AND b.resource_id=preview_id AND b.owner_account=preview_account AND b.active);
$$;

CREATE FUNCTION paperboat.preview_managed_route_pending(wanted_preview text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
DECLARE
 lease_account text;
 lease_team text;
BEGIN
 SELECT account_id,owner_team_id INTO lease_account,lease_team FROM paperboat.preview_leases WHERE id=wanted_preview;
 IF NOT FOUND THEN
  RETURN false;
 END IF;
 RETURN paperboat.workspace_edge_mode(lease_account,lease_team)='managed-only' AND (
 NOT EXISTS (SELECT 1 FROM paperboat.preview_routes a WHERE a.preview_id=wanted_preview AND a.account_id=lease_account
  AND a.state='ready' AND a.edge_ready AND a.origin_ready AND a.expires_at>now())
 OR NOT EXISTS (SELECT 1 FROM paperboat.endpoints e JOIN paperboat.endpoint_routes er ON er.endpoint_id=e.id
  WHERE e.preview_lease_id=wanted_preview AND paperboat.endpoint_route_ready(er.id,now(),true)));
END
$$;

CREATE FUNCTION paperboat.preview_management_allowed(actor text, preview text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM preview_leases p JOIN user_machines m ON m.id=p.owner_machine_id WHERE m.deleted_at IS NULL AND p.id=preview
  AND preview_management_decision(actor, p.id, p.account_id, p.owner_team_id, p.access_mode, m.user_id, m.owner_team_id, m.configured_capabilities,
   CASE WHEN p.owner_team_id IS NOT NULL THEN workspace_publisher_host_capability_allowed(actor, p.owner_team_id, m.id, 'preview_manage') END,
   CASE WHEN p.owner_team_id IS NULL AND p.access_mode IN ('private','team') THEN machine_capability_allowed(actor, m.id, 'preview_manage') END)));
END
$$;

CREATE FUNCTION paperboat.preview_management_decision(actor text, preview_id text, preview_account text, preview_team text, access_mode text, host_user text, host_team text, host_capabilities text[], team_host_manage boolean, host_manage boolean) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
 SELECT (preview_team IS NOT NULL AND paperboat.workspace_preview_management_decision(actor, preview_team, preview_id, preview_account, preview_team,
   access_mode, host_user, host_team, host_capabilities, team_host_manage))
  OR (preview_team IS NULL AND ((preview_account=actor AND host_team IS NULL AND host_user=actor)
   OR (access_mode IN ('private','team') AND host_capabilities @> ARRAY['preview_launch']::text[] AND coalesce(host_manage, false))));
$$;

CREATE FUNCTION paperboat.preview_owner_identity_immutable() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF NEW.owner_machine_id IS DISTINCT FROM OLD.owner_machine_id
  OR NEW.owner_session_id IS DISTINCT FROM OLD.owner_session_id
  OR NEW.owner_session_kind IS DISTINCT FROM OLD.owner_session_kind THEN
  RAISE EXCEPTION 'preview owner identity is immutable' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.privately_open_accounts(endpoint_ids text[]) RETURNS SETOF text
    LANGUAGE sql STABLE
    AS $$
 SELECT DISTINCT e.account_id FROM paperboat.endpoints e
 LEFT JOIN paperboat.preview_leases p ON p.id = e.preview_lease_id
 LEFT JOIN paperboat.tunnels t ON t.id = e.tunnel_id
 WHERE e.id = ANY (endpoint_ids) AND (e.access_mode <> 'public' OR p.access_mode <> 'public' OR t.access_mode <> 'public'
  OR EXISTS(SELECT 1 FROM paperboat.browser_viewer_policies v WHERE v.resource_kind = 'tunnel' AND v.resource_id = e.tunnel_id AND v.audience <> 'public'));
$$;

CREATE FUNCTION paperboat.public_link_limited(wanted_kind text, wanted_id text, wanted_route text, wanted_account text, wanted_team text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN EXISTS(SELECT 1 FROM browser_viewer_policies v
  WHERE v.resource_kind=wanted_kind AND v.resource_id=wanted_id AND v.owner_account_id=wanted_account
   AND v.audience<>'public'
   AND EXISTS(SELECT 1 FROM tunnel_routes r JOIN tunnels t ON t.id=r.tunnel_id
    WHERE r.id=wanted_route AND r.tunnel_id=wanted_id AND r.protocol='http' AND t.access_mode<>'team')
   AND NOT (v.audience='owner' AND workspace_navigation_gated(wanted_kind,wanted_id,wanted_account,wanted_team)));
END
$$;

CREATE FUNCTION paperboat.public_port_hold_v1() RETURNS interval
    LANGUAGE sql IMMUTABLE
    AS $$ SELECT interval '24 hours' $$;

CREATE FUNCTION paperboat.publication_edge_node_draining_held(wanted_kind text, wanted_resource text, wanted_node text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
 SELECT EXISTS(SELECT 1 FROM paperboat.tunnels t JOIN paperboat.control_tunnel_nodes n ON n.id=wanted_node
 WHERE wanted_kind='tunnel' AND t.id=wanted_resource
 AND paperboat.node_workspace_edge_eligible(n.id,t.account_id,paperboat.publication_workspace_team(wanted_kind,wanted_resource))
 AND n.state='draining' AND n.drain_deadline>now() AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now()
 AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
 AND n.public_ingress_verified_at IS NOT NULL AND(n.public_ingress_ipv4 IS NOT NULL OR n.public_ingress_ipv6 IS NOT NULL));
$$;

CREATE FUNCTION paperboat.publication_edge_nodes(wanted_kind text, wanted_resource text) RETURNS TABLE(node_id text)
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN QUERY SELECT n.id FROM (SELECT t.account_id,paperboat.publication_workspace_team(wanted_kind,wanted_resource) AS team
   FROM paperboat.tunnels t WHERE wanted_kind='tunnel' AND t.id=wanted_resource) r
 CROSS JOIN paperboat.control_tunnel_nodes n
 WHERE n.ready AND n.state='ready' AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now()
 AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
 AND n.public_ingress_verified_at IS NOT NULL AND(n.public_ingress_ipv4 IS NOT NULL OR n.public_ingress_ipv6 IS NOT NULL)
 AND paperboat.node_workspace_edge_eligible(n.id,r.account_id,r.team);
END
$$;

CREATE FUNCTION paperboat.publication_workspace_team(wanted_kind text, wanted_resource text) RETURNS text
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT CASE WHEN wanted_kind='preview' THEN (SELECT owner_team_id FROM paperboat.preview_leases WHERE id=wanted_resource)
 WHEN wanted_kind='tunnel' THEN (SELECT owner_team_id FROM paperboat.tunnels WHERE id=wanted_resource) END);
END
$$;

CREATE FUNCTION paperboat.publish_endpoint_routes(endpoint_ids text[]) RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF cardinality(endpoint_ids) = 0 THEN RETURN; END IF;
  PERFORM paperboat.publish_tunnel_routes(ARRAY(SELECT DISTINCT account_id FROM paperboat.endpoints WHERE id = ANY (endpoint_ids)));
  PERFORM paperboat.publish_account_topic(ARRAY(SELECT paperboat.privately_open_accounts(endpoint_ids)), 'private_routes');
END $$;

CREATE FUNCTION paperboat.publish_leased_tunnel() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 PERFORM paperboat.publish_machine_topic(ARRAY[NEW.owner_machine_id], 'tunnels');
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_leased_tunnel_health() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF EXISTS (SELECT 1 FROM paperboat.tunnel_leases l WHERE l.tunnel_id = NEW.id AND l.end_reason IS NULL) THEN
  PERFORM paperboat.publish_machine_topic(ARRAY[NEW.created_by_host_id], 'tunnels');
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_machine_preview() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(ARRAY[NEW.owner_machine_id], 'previews');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_peer_policy_inspected() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE kind text; ids text[];
BEGIN
  CASE TG_TABLE_NAME
  WHEN 'preview_leases' THEN kind := 'preview'; ids := ARRAY[coalesce(NEW.id, OLD.id)];
  WHEN 'tunnels' THEN kind := 'tunnel'; ids := ARRAY[coalesce(NEW.id, OLD.id)];
  WHEN 'tunnel_routes' THEN kind := 'tunnel'; ids := ARRAY[NEW.tunnel_id, OLD.tunnel_id];
  END CASE;
  PERFORM paperboat.publish_peer_policy(ARRAY(
    SELECT k FROM paperboat.inspector_credentials c, LATERAL unnest(ARRAY[c.native_machine_id, c.native_cli_session_id]) k
    WHERE c.resource_id = ANY (ids) AND c.resource_kind = kind AND c.revoked_at IS NULL));
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_peer_policy_tunnel() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF TG_TABLE_NAME = 'tunnels' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY['account:' || NEW.account_id, NEW.created_by_host_id]);
  ELSE
    PERFORM paperboat.publish_peer_policy(ARRAY(SELECT k FROM paperboat.tunnels t, LATERAL unnest(ARRAY['account:' || t.account_id, t.created_by_host_id]) k WHERE t.id = NEW.tunnel_id));
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_private_domain() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    d paperboat.workspace_domains := CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
BEGIN
    IF d.account_id IS NULL THEN
        INSERT INTO paperboat.team_topic_bumps(team_id, topic) VALUES ('', 'machine_access');
        PERFORM pg_notify('machine_events', 'team:');
    ELSIF d.owner_team_id IS NULL THEN
        PERFORM paperboat.publish_account_topic(ARRAY[d.account_id], 'machine_access');
    ELSE
        PERFORM paperboat.publish_team_topics(ARRAY[d.owner_team_id], ARRAY['machine_access']);
    END IF;
    RETURN NULL;
END;
$$;

CREATE FUNCTION paperboat.publish_private_routes_account() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN -- tunnels
  PERFORM paperboat.publish_tunnel_routes(ARRAY[NEW.account_id]);
  IF OLD.access_mode <> 'public' OR NEW.access_mode <> 'public'
   OR EXISTS(SELECT 1 FROM paperboat.browser_viewer_policies v WHERE v.resource_kind = 'tunnel' AND v.resource_id = NEW.id AND v.audience <> 'public') THEN
    PERFORM paperboat.publish_account_topic(ARRAY[NEW.account_id], 'private_routes');
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_private_routes_assignments() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM paperboat.publish_endpoint_routes(ARRAY(SELECT DISTINCT endpoint_id FROM new_rows));
  ELSE
    PERFORM paperboat.publish_endpoint_routes(ARRAY(SELECT DISTINCT c.endpoint_id FROM (
      SELECT route_id, edge_node_id, endpoint_id, desired, observed_ready, generation, carrier_session_id, edge_process_epoch FROM new_rows
      EXCEPT SELECT route_id, edge_node_id, endpoint_id, desired, observed_ready, generation, carrier_session_id, edge_process_epoch FROM old_rows) c));
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_private_routes_carriers() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE accounts text[]; machines text[];
BEGIN
  IF TG_OP = 'INSERT' THEN
    SELECT array_agg(DISTINCT account_id), array_agg(DISTINCT machine_id) INTO accounts, machines FROM new_rows;
  ELSE
    SELECT array_agg(DISTINCT c.account_id), array_agg(DISTINCT c.machine_id) INTO accounts, machines FROM (
      SELECT route_id, account_id, machine_id, session_id, edge_process_epoch, admission - 'expires_at' AS admission FROM new_rows
      EXCEPT SELECT route_id, account_id, machine_id, session_id, edge_process_epoch, admission - 'expires_at' FROM old_rows) c;
  END IF;
  IF accounts IS NULL THEN RETURN NULL; END IF;
  PERFORM paperboat.publish_tunnel_routes(accounts);
  -- A carrier serves its machine's private routes only; the machine's public previews are nobody's.
  PERFORM paperboat.publish_account_topic(ARRAY(SELECT paperboat.privately_open_accounts(ARRAY(
    SELECT e.id FROM paperboat.endpoints e WHERE e.agent_machine_id = ANY (machines) AND (e.kind = 'tunnel' OR e.access_mode <> 'public')
     AND e.desired_state = 'active'))), 'private_routes');
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_private_routes_endpoint() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_endpoint_routes(ARRAY[NEW.endpoint_id]);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_private_routes_endpoints() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE changed text[]; open_accounts text[];
BEGIN
  -- the changed rows as they are and as they were: one that just became public was open to machines until now
  SELECT array_agg(DISTINCT c.id), array_agg(DISTINCT c.account_id) FILTER (WHERE c.access_mode <> 'public') INTO changed, open_accounts FROM (
    (SELECT id, account_id, desired_state, access_mode FROM new_rows EXCEPT SELECT id, account_id, desired_state, access_mode FROM old_rows)
    UNION ALL
    (SELECT id, account_id, desired_state, access_mode FROM old_rows EXCEPT SELECT id, account_id, desired_state, access_mode FROM new_rows)) c;
  IF changed IS NULL THEN RETURN NULL; END IF;
  PERFORM paperboat.publish_tunnel_routes(ARRAY(SELECT DISTINCT account_id FROM paperboat.endpoints WHERE id = ANY (changed)));
  PERFORM paperboat.publish_account_topic(ARRAY(SELECT unnest(open_accounts) UNION SELECT paperboat.privately_open_accounts(changed)), 'private_routes');
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_private_routes_leases() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE accounts text[]; open_accounts text[];
BEGIN
  SELECT array_agg(DISTINCT c.account_id), array_agg(DISTINCT c.account_id) FILTER (WHERE c.access_mode <> 'public') INTO accounts, open_accounts FROM (
    (SELECT id, account_id, terminal_state, access_mode FROM new_rows EXCEPT SELECT id, account_id, terminal_state, access_mode FROM old_rows)
    UNION ALL
    (SELECT id, account_id, terminal_state, access_mode FROM old_rows EXCEPT SELECT id, account_id, terminal_state, access_mode FROM new_rows)) c;
  IF accounts IS NULL THEN RETURN NULL; END IF;
  PERFORM paperboat.publish_tunnel_routes(accounts);
  PERFORM paperboat.publish_account_topic(open_accounts, 'private_routes');
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_private_routes_tunnel() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_endpoint_routes(ARRAY(SELECT id FROM paperboat.endpoints WHERE tunnel_id = NEW.tunnel_id));
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_private_routes_viewer_policy() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_tunnel_routes(ARRAY[NEW.owner_account_id]);
  IF NEW.audience <> 'public' OR (TG_OP = 'UPDATE' AND OLD.audience <> 'public')
   OR (NEW.resource_kind = 'tunnel' AND EXISTS(SELECT 1 FROM paperboat.tunnels t WHERE t.id = NEW.resource_id AND t.access_mode <> 'public')) THEN
    PERFORM paperboat.publish_account_topic(ARRAY[NEW.owner_account_id], 'private_routes');
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_tunnel_config() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(paperboat.tunnel_host_ids(NEW.tunnel_id), 'tunnels');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publish_tunnel_routes(account_ids text[]) RETURNS void
    LANGUAGE sql
    AS $$
 WITH bumped AS (
  INSERT INTO paperboat.account_topic_bumps(account_id, topic)
  SELECT u.id, 'tunnel_routes' FROM paperboat.users u WHERE u.id = ANY (account_ids)
  RETURNING account_id)
 SELECT pg_notify('machine_events','app:'||account_id) FROM bumped;
$$;

CREATE FUNCTION paperboat.publish_tunnel_state() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(paperboat.tunnel_host_ids(NEW.id), 'tunnels');
  RETURN NEW;
END $$;

CREATE FUNCTION paperboat.publisher_workspace_immutable() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF NEW.owner_team_id IS DISTINCT FROM OLD.owner_team_id THEN
  RAISE EXCEPTION 'publisher workspace ownership is immutable' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.ready_region_domain_v1(wanted_kind text, wanted_id text, region text) RETURNS text
    LANGUAGE sql STABLE
    AS $$
SELECT d.id FROM (SELECT w.id,rtrim(replace(region,'_','-'),'-')||'.'||w.hostname AS name,w.hostname,w.observed_records FROM paperboat.workspace_domains w
  WHERE w.ownership_state='verified' AND w.purpose='tunnels'
   AND CASE WHEN wanted_kind='team' THEN w.owner_team_id=wanted_id ELSE w.owner_team_id IS NULL AND w.account_id=wanted_id END) d
 JOIN paperboat.edge_dns_publications p ON p.owner_id='tunnel_region:'||paperboat.tunnel_region_label_v1(wanted_kind,wanted_id,region,true)
 WHERE d.observed_records @> to_jsonb(d.name||' CNAME '||p.hostname) AND NOT paperboat.tunnel_region_name_taken_v1(d.name)
 ORDER BY d.hostname LIMIT 1
$$;

CREATE FUNCTION paperboat.reclaim_public_ports_v1(wanted_kind text, wanted_id text) RETURNS void
    LANGUAGE plpgsql
    AS $$
DECLARE
 mine text;
BEGIN
 FOR mine IN SELECT t.id FROM paperboat.tunnels t WHERE ((wanted_kind='team' AND t.owner_team_id=wanted_id)
   OR (wanted_kind='account' AND t.account_id=wanted_id AND t.owner_team_id IS NULL))
  AND EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports c WHERE c.tunnel_id=t.id AND c.released_at IS NULL) ORDER BY t.id LOOP
  PERFORM paperboat.move_public_ports_v1(mine,wanted_kind||':'||wanted_id,paperboat.tunnel_port_pools_v1(mine));
 END LOOP;
END $$;

CREATE FUNCTION paperboat.refuse_domain_purpose_change() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'a workspace domain keeps its purpose' USING ERRCODE = 'check_violation';
END;
$$;

CREATE FUNCTION paperboat.refuse_private_domain_binding() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM paperboat.workspace_domains WHERE id = NEW.workspace_domain_id AND purpose = 'private') THEN
        RAISE EXCEPTION 'a tunnel name cannot use a private domain' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.refuse_region_domain_name_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF EXISTS (SELECT 1 FROM paperboat.workspace_domains w
   CROSS JOIN LATERAL (SELECT CASE WHEN w.owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(w.owner_team_id,w.account_id) AS id) s
   CROSS JOIN LATERAL paperboat.own_tunnel_regions_v1(s.kind,s.id) r
   WHERE w.id=NEW.workspace_domain_id AND NEW.hostname=rtrim(replace(r.id,'_','-'),'-')||'.'||w.hostname)
  AND (TG_TABLE_NAME='preview_domains' OR NOT EXISTS (SELECT 1 FROM paperboat.preview_domains p WHERE p.id=NEW.id)) THEN -- a preview kept as a tunnel keeps its name
  RAISE EXCEPTION '% is the address of your TCP and UDP tunnels in that region. Choose another name.', NEW.hostname
   USING ERRCODE='23505',CONSTRAINT='custom_hostname_region';
 END IF;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.refuse_region_label_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 -- Against operator_region_label_v1: of a name and a region made at the same moment, the second sees the first.
 PERFORM pg_advisory_xact_lock_shared(hashtextextended('tunnel-region-label',0));
 IF paperboat.tunnel_region_label_reserved_v1(split_part(NEW.hostname,'.',1)) THEN
  RAISE EXCEPTION 'managed hostname is the name of a region' USING ERRCODE='23505',CONSTRAINT='managed_hostname_reserved';
 END IF;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.reject_tunnel_config_identity_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.tunnel_id IS DISTINCT FROM OLD.tunnel_id
     OR NEW.generation IS DISTINCT FROM OLD.generation
     OR NEW.previous_generation IS DISTINCT FROM OLD.previous_generation
     OR NEW.content_hash IS DISTINCT FROM OLD.content_hash
     OR NEW.snapshot IS DISTINCT FROM OLD.snapshot
     OR NEW.snapshot_reference IS DISTINCT FROM OLD.snapshot_reference
     OR NEW.created_by_actor_id IS DISTINCT FROM OLD.created_by_actor_id
     OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
    RAISE EXCEPTION 'immutable tunnel configuration generation fields cannot change'
      USING ERRCODE = '55000';
  END IF;
  RETURN NEW;
END;
$$;

CREATE FUNCTION paperboat.release_ended_tunnel_names() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 PERFORM paperboat.release_tunnel_names(OLD.id);
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.release_tunnel_names(gone_tunnel text) RETURNS void
    LANGUAGE sql
    AS $$
 WITH freed AS (
  DELETE FROM paperboat.managed_hostnames m WHERE m.resource_kind = 'tunnel' AND m.resource_id = gone_tunnel
   AND NOT EXISTS (SELECT 1 FROM paperboat.tunnels t WHERE t.id = gone_tunnel AND t.deleted_at IS NULL AND t.summary_code <> 'expired'
    AND (t.stable_endpoint = 'https://' || m.hostname
     OR EXISTS (SELECT 1 FROM paperboat.tunnel_routes r WHERE r.tunnel_id = t.id AND r.deleted_at IS NULL AND r.match_hostname = m.hostname)))
  RETURNING m.hostname)
 INSERT INTO paperboat.tunnel_address_holds AS h (hostname, tunnel_id, kind, until)
 SELECT hostname, gone_tunnel, 'released', now() + interval '2 minutes' FROM freed
 ON CONFLICT (hostname) DO UPDATE SET tunnel_id = EXCLUDED.tunnel_id, operation_id = NULL, kind = 'released', until = EXCLUDED.until, created_at = now()
$$;

CREATE FUNCTION paperboat.remember_managed_runtime_host() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF NEW.kind='runtime_https_wss' AND NEW.managed_public_host IS NULL THEN NEW.managed_public_host=NEW.public_host; END IF;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.reserve_managed_hostname() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $_$
DECLARE host text; kind text; resource text; service_port integer := 0;
BEGIN
 IF TG_TABLE_NAME='tunnels' THEN
  host := substring(NEW.stable_endpoint from 9); kind := 'tunnel'; resource := NEW.id;
  IF EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=NEW.id AND l.owner_machine_id<>NEW.created_by_host_id) THEN
   RAISE EXCEPTION 'the owner of a tunnel lease is the machine of the tunnel' USING ERRCODE='23514';
  END IF;
  IF EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=NEW.id AND l.owner_session_kind='lazy_runtime') THEN
   SELECT 'machine',p.machine_id,substring(p.target_address from ':([0-9]+)$')::integer INTO kind,resource,service_port
   FROM lazy_access_policies p WHERE p.hostname=host AND p.machine_id=NEW.created_by_host_id AND p.account_id=NEW.account_id AND p.deleted_at IS NULL;
   IF NOT FOUND THEN RAISE EXCEPTION 'tunnel hostname has no exact lazy policy' USING ERRCODE='23514'; END IF;
  END IF;
 ELSIF TG_TABLE_NAME='lazy_access_policies' THEN
  host := NEW.hostname; kind := 'machine'; resource := NEW.machine_id;
  service_port := substring(NEW.target_address from ':([0-9]+)$')::integer;
 ELSE
  host := substring(NEW.endpoint from 9); kind := 'preview'; resource := NEW.id;
  IF NEW.owner_session_kind='lazy_runtime' THEN
   SELECT 'machine',p.machine_id,substring(p.target_address from ':([0-9]+)$')::integer INTO kind,resource,service_port
   FROM lazy_access_policies p WHERE p.hostname=host AND p.machine_id=NEW.owner_machine_id AND p.account_id=NEW.account_id AND p.target_address=NEW.target_address AND p.target_scheme=NEW.target_scheme AND p.deleted_at IS NULL;
   IF NOT FOUND THEN RAISE EXCEPTION 'preview hostname has no exact lazy policy' USING ERRCODE='23514'; END IF;
  END IF;
 END IF;
 PERFORM claim_managed_hostname(host,kind,resource,service_port);
 RETURN NEW;
END $_$;

CREATE FUNCTION paperboat.runtime_carrier_current(wanted_route text, require_ready boolean) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN EXISTS (
 SELECT 1 FROM runtime_carrier_attachments a
 JOIN user_machines m ON m.id=a.machine_id
 JOIN control_routes r ON r.id=a.route_id
 JOIN control_environments e ON e.id=r.environment_id
 JOIN control_tunnel_nodes n ON n.id=a.edge_node_id
 JOIN users u ON u.id=a.account_id
 WHERE a.route_id=wanted_route AND (a.ready OR a.expires_at>now()) AND (a.drain_until IS NULL OR (a.ready AND a.drain_until>now()))
 AND m.user_id=a.account_id AND (u.status='active' OR m.owner_team_id IS NOT NULL)
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state='occupied'
 AND m.installation_generation=a.installation_generation AND m.worker_generation>=a.worker_generation
 AND m.public_identity_key=a.public_identity_key
 AND r.environment_id=m.environment_id AND r.desired_revision=a.route_revision
 AND r.kind='runtime_https_wss' AND r.desired_state IN ('attached','replacing') AND e.desired_state='active'
 AND n.process_epoch=a.edge_process_epoch AND (paperboat.node_serves_runtime_carrier(n.id,coalesce((SELECT t.owner_account FROM teams t WHERE t.team_id=m.owner_team_id),a.account_id),m.owner_team_id) OR paperboat.machine_team_carrier_v1(m.id,a.account_id,n.id))
 AND r.public_host=r.managed_public_host
 AND (NOT require_ready OR (a.ready AND n.carriers_reported_at>now()-interval '2 minutes'))
 );
END
$$;

CREATE FUNCTION paperboat.runtime_carrier_valid(wanted_route text, wanted_node text, wanted_epoch text, require_ready boolean) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 RETURN (SELECT EXISTS (
 SELECT 1 FROM runtime_carrier_attachments a
 JOIN user_machines m ON m.id=a.machine_id
 JOIN control_routes r ON r.id=a.route_id
 JOIN control_environments e ON e.id=r.environment_id
 JOIN control_tunnel_nodes n ON n.id=a.edge_node_id
 JOIN users u ON u.id=a.account_id
 WHERE a.route_id=wanted_route AND a.edge_node_id=wanted_node AND a.edge_process_epoch=wanted_epoch
 AND (a.ready OR a.expires_at>now()) AND (a.drain_until IS NULL OR (a.ready AND a.drain_until>now())) AND m.user_id=a.account_id AND (u.status='active' OR m.owner_team_id IS NOT NULL)
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state='occupied'
 AND m.installation_generation=a.installation_generation AND m.worker_generation>=a.worker_generation
 AND m.public_identity_key=a.public_identity_key
 AND r.environment_id=m.environment_id AND r.desired_revision=a.route_revision
 AND r.kind='runtime_https_wss' AND r.desired_state IN ('attached','replacing') AND e.desired_state='active'
 AND n.process_epoch=a.edge_process_epoch AND (paperboat.node_serves_runtime_carrier(n.id,coalesce((SELECT t.owner_account FROM teams t WHERE t.team_id=m.owner_team_id),a.account_id),m.owner_team_id) OR paperboat.machine_team_carrier_v1(m.id,a.account_id,n.id))
 AND r.public_host=r.managed_public_host
 AND (NOT require_ready OR (a.ready AND n.carriers_reported_at>now()-interval '2 minutes'))
 ));
END
$$;

CREATE FUNCTION paperboat.runtime_carriers_valid(wanted_node text, wanted_epoch text, require_ready boolean) RETURNS SETOF text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$ SELECT runtime_carriers_valid(wanted_node, wanted_epoch, require_ready, NULL) $$;

CREATE FUNCTION paperboat.runtime_carriers_valid(wanted_node text, wanted_epoch text, require_ready boolean, wanted_machines text[]) RETURNS SETOF text
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_custom_plan'
    AS $$
BEGIN
 RETURN QUERY WITH node AS MATERIALIZED (
  -- node_serves_runtime_carrier's conditions on the node itself, and whether it is a managed node in use
  SELECT n.allowed_account_ids, n.carriers_reported_at > now() - interval '2 minutes' AS reporting, NOT EXISTS(SELECT 1 FROM selfhost_installations i WHERE i.node_id = n.id AND i.scope_kind <> 'global')
    AND (ma.node_id IS NULL OR (ma.retired_at IS NULL AND region.enabled)) AS managed
  FROM control_tunnel_nodes n LEFT JOIN managed_node_authority ma ON ma.node_id = n.id LEFT JOIN operator_regions region ON region.id = ma.region_id
  WHERE n.id = wanted_node AND n.process_epoch = wanted_epoch
   AND ((n.ready AND n.state = 'ready') OR (n.state = 'draining' AND n.drain_deadline > now()))
   AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
   AND n.last_heartbeat_at > now() - interval '30 seconds' AND n.registry_expires_at > now()
   AND (n.drain_deadline IS NULL OR n.drain_deadline > now())
 ), held AS MATERIALIZED (
  -- named columns: a whole row carries its 2 KB admission, and 10,000 of them went through a temporary file
  SELECT a.route_id,a.account_id,a.machine_id,a.installation_generation,a.worker_generation,a.public_identity_key,a.route_revision
  FROM runtime_carrier_attachments a CROSS JOIN node WHERE a.edge_node_id = wanted_node AND a.edge_process_epoch = wanted_epoch
   AND (a.ready OR a.expires_at > now()) AND (a.drain_until IS NULL OR (a.ready AND a.drain_until>now())) AND (NOT require_ready OR (a.ready AND node.reporting))
   AND (wanted_machines IS NULL OR a.machine_id = ANY(wanted_machines))
 ), joined AS (
  -- Joined by key alone, conditions after (OFFSET 0): with them inside, the planner expected one row and looked up each of
  -- 10,000 carriers in every table.
  SELECT a.*, m.owner_team_id, m.user_id, m.revoked_at, m.deleted_at, m.seat_state, m.environment_id AS machine_environment_id,
   m.installation_generation AS machine_installation, m.worker_generation AS machine_worker, m.public_identity_key AS machine_key,
   r.environment_id, r.desired_revision, r.kind, r.desired_state AS route_state, r.public_host, r.managed_public_host,
   e.desired_state AS environment_state, u.status
  FROM held a
  JOIN user_machines m ON m.id = a.machine_id
  JOIN control_routes r ON r.id = a.route_id
  JOIN control_environments e ON e.id = r.environment_id
  JOIN users u ON u.id = a.account_id
  OFFSET 0
 ), carrier AS MATERIALIZED (
  SELECT j.route_id, j.machine_id, j.account_id, j.owner_team_id
  FROM joined j
  WHERE j.user_id = j.account_id AND (j.status = 'active' OR j.owner_team_id IS NOT NULL)
   AND j.revoked_at IS NULL AND j.deleted_at IS NULL AND j.seat_state = 'occupied'
   AND j.machine_installation = j.installation_generation AND j.machine_worker >= j.worker_generation
   AND j.machine_key = j.public_identity_key
   AND j.environment_id = j.machine_environment_id AND j.desired_revision = j.route_revision
   AND j.kind = 'runtime_https_wss' AND j.route_state IN ('attached','replacing') AND j.environment_state = 'active'
   AND j.public_host = j.managed_public_host
 )
 -- node_managed_edge_eligible for a managed node; anything else asks the function, once per workspace, and then for each machine whether
 -- the node is of a team it runs a tunnel for
 SELECT x.route FROM (SELECT c.account_id, c.owner_team_id, array_agg(c.route_id) AS routes, array_agg(c.machine_id) AS machines
   FROM carrier c GROUP BY c.account_id, c.owner_team_id) w CROSS JOIN node
 CROSS JOIN LATERAL (SELECT coalesce((SELECT t.owner_account FROM teams t WHERE t.team_id = w.owner_team_id), w.account_id) AS account OFFSET 0) stands
 CROSS JOIN LATERAL (SELECT CASE WHEN node.managed AND (node.allowed_account_ids IS NULL OR stands.account = ANY(node.allowed_account_ids))
    AND (w.owner_team_id IS NULL OR EXISTS(SELECT 1 FROM teams t WHERE t.team_id = w.owner_team_id AND t.deleted_at IS NULL AND NOT t.suspended)) THEN true
   ELSE node_serves_runtime_carrier(wanted_node, stands.account, w.owner_team_id) END AS serves OFFSET 0) own
 CROSS JOIN LATERAL unnest(w.routes, w.machines) x(route, machine)
 WHERE own.serves OR machine_team_carrier_v1(x.machine, w.account_id, wanted_node);
END
$$;

CREATE FUNCTION paperboat.selfhost_publication_hostname_allowed(wanted_hostname text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT wanted_hostname IS NOT NULL AND NOT EXISTS (
 SELECT 1 FROM paperboat.tunnel_platform_certificate_targets platform
 WHERE lower(wanted_hostname)=lower(platform.hostname)
 OR (left(platform.hostname,2)='*.' AND (lower(wanted_hostname)=lower(substring(platform.hostname from 3))
 OR right(lower(wanted_hostname),length(platform.hostname)-1)=lower(substring(platform.hostname from 2))))
 ) AND NOT EXISTS (
 SELECT 1 FROM paperboat.control_tunnel_nodes node
 WHERE lower(node.endpoint_host)=lower(wanted_hostname)
 AND NOT EXISTS (SELECT 1 FROM paperboat.selfhost_installations installation WHERE installation.node_id=node.id AND installation.scope_kind<>'global')
 ));
END
$$;

CREATE FUNCTION paperboat.snapshot_inspector_usage_authority() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 INSERT INTO paperboat.native_usage_authorities(access_session_id,machine_id,installation_generation,workspace_id,resource_kind,resource_id,resource_name,machine_name,capabilities,admitted_at,expires_at,retain_until,actor_account_id)
 SELECT NEW.credential_id,m.id,m.installation_generation,
 coalesce('team:'||coalesce(p.owner_team_id,t.owner_team_id),'personal:'||coalesce(p.account_id,t.account_id)),
 NEW.resource_kind,NEW.resource_id,coalesce(p.endpoint,t.name),m.alias,ARRAY['inspector'],NEW.issued_at,NEW.expires_at,NEW.expires_at+interval '7 days',NEW.account_id
 FROM paperboat.user_machines m
 LEFT JOIN paperboat.preview_leases p ON NEW.resource_kind='preview' AND p.id=NEW.resource_id AND p.owner_machine_id=m.id
 LEFT JOIN paperboat.tunnels t ON NEW.resource_kind='tunnel' AND t.id=NEW.resource_id AND t.created_by_host_id=m.id
 WHERE p.id IS NOT NULL OR t.id IS NOT NULL ON CONFLICT(access_session_id) DO NOTHING;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.stop_permanent_preview(wanted text) RETURNS void
    LANGUAGE sql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 UPDATE preview_leases SET allocation_state='released', edge_state='released', terminal_state='stopped', stopped_at=now()
 WHERE id = wanted AND terminal_state = 'active';
 DELETE FROM preview_domains WHERE preview_id = wanted; -- the tunnel has them
$$;

CREATE FUNCTION paperboat.tunnel_access_changed(tunnel_ids text[]) RETURNS void
    LANGUAGE sql
    AS $$
 WITH held AS (
  SELECT x.route_id, x.edge_node_id FROM paperboat.endpoint_edge_assignments x JOIN paperboat.endpoints e ON e.id = x.endpoint_id
  WHERE e.tunnel_id = ANY (tunnel_ids) AND x.desired = 'active' ORDER BY x.route_id, x.edge_node_id FOR UPDATE OF x)
 UPDATE paperboat.endpoint_edge_assignments x SET changed_at = clock_timestamp() FROM held
 WHERE x.route_id = held.route_id AND x.edge_node_id = held.edge_node_id;
$$;

CREATE FUNCTION paperboat.tunnel_certificate_issuance_lock_target_guard_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM tunnel_domains WHERE id = NEW.domain_id)
     AND NOT EXISTS (SELECT 1 FROM preview_domains WHERE id = NEW.domain_id)
     AND NOT EXISTS (SELECT 1 FROM workspace_domains WHERE id = NEW.domain_id)
     AND NOT EXISTS (SELECT 1 FROM tunnel_platform_certificate_targets WHERE id = NEW.domain_id) THEN
    RAISE EXCEPTION 'certificate issuance lock target does not exist';
  END IF;
  RETURN NEW;
END
$$;

CREATE FUNCTION paperboat.tunnel_certificate_target_guard_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.target_kind = 'platform_wildcard' THEN
    IF NOT EXISTS (
      SELECT 1
      FROM tunnel_platform_certificate_targets AS platform
      WHERE platform.id = NEW.domain_id
        AND platform.account_id = NEW.account_id
        AND platform.hostname = NEW.hostname
        AND platform.generation = NEW.domain_generation
        AND NEW.tunnel_id IS NULL
        AND NEW.route_id IS NULL
        AND NEW.leaf_hostname IS NULL
    ) THEN
      RAISE EXCEPTION 'certificate platform target does not match target projection';
    END IF;
  ELSIF NEW.target_kind = 'durable_route' THEN
    IF NOT EXISTS (
      SELECT 1 FROM tunnel_domains AS d
      WHERE d.id = NEW.domain_id
        AND d.account_id = NEW.account_id
        AND d.tunnel_id = NEW.tunnel_id
    ) THEN
      RAISE EXCEPTION 'certificate durable target does not match domain';
    END IF;
  ELSIF NEW.target_kind = 'preview_lease' THEN
    IF NOT EXISTS (
      SELECT 1 FROM preview_domains AS d
      WHERE d.id = NEW.domain_id
        AND d.account_id = NEW.account_id
        AND d.preview_id = NEW.preview_id
    ) THEN
      RAISE EXCEPTION 'certificate preview target does not match domain';
    END IF;
  END IF;
  RETURN NEW;
END
$$;

CREATE FUNCTION paperboat.tunnel_certificate_user_account_fill_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.target_kind <> 'platform_wildcard' AND NEW.user_account_id IS NULL THEN
    NEW.user_account_id := NEW.account_id;
  END IF;
  RETURN NEW;
END
$$;

CREATE FUNCTION paperboat.tunnel_domain_certificate_serves(state text, reference text, expires_at timestamp with time zone) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$ SELECT reference IS NOT NULL AND expires_at > now() AND state IN ('ready','renewing','failed') $$;

CREATE FUNCTION paperboat.tunnel_end_allowed(actor text, selected boolean, selected_team text, tunnel text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $_$
#variable_conflict use_column
BEGIN
 RETURN (SELECT (tunnel_management_allowed($1, $4) AND (NOT $2 OR workspace_tunnel_management_allowed($1, $3, $4)))
  OR EXISTS(SELECT 1 FROM tunnels t JOIN user_machines m ON m.id = t.created_by_host_id AND m.owner_team_id = t.owner_team_id
   JOIN team_resource_bindings b ON b.team_id = m.owner_team_id AND b.resource_kind = 'machine' AND b.resource_id = m.id AND b.active -- a revoked machine left it
   WHERE t.id = $4 AND (NOT $2 OR t.owner_team_id = $3) AND (m.id = $1 OR machine_management_allowed($1, m.id))));
END
$_$;

CREATE FUNCTION paperboat.tunnel_entry_v1(wanted_tunnel text) RETURNS TABLE(id text, host text, name text, online boolean)
    LANGUAGE sql STABLE
    AS $$
 SELECT t.region,CASE WHEN NOT t.own THEN paperboat.tunnel_region_host_v1(t.kind,t.id,t.region,false,t.base)
   ELSE coalesce((SELECT rtrim(replace(t.region,'_','-'),'-')||'.'||w.hostname FROM paperboat.tunnel_entry_domains e
    JOIN paperboat.workspace_domains w ON w.id=e.domain_id WHERE e.tunnel_id=wanted_tunnel),'') END,
  CASE WHEN t.own THEN coalesce((SELECT r.name FROM paperboat.own_tunnel_regions_v1(t.kind,t.id) r WHERE r.id=t.region),
    (SELECT r.display_name FROM paperboat.selfhost_regions r WHERE r.scope_kind=t.kind AND r.scope_id=t.id AND r.slug=t.region),t.region)
   ELSE coalesce((SELECT o.display_name FROM paperboat.operator_regions o WHERE o.id=t.region),t.region) END,
  EXISTS (SELECT 1 FROM paperboat.control_tunnel_nodes n WHERE n.roles @> ARRAY['edge']::text[]
   AND n.state IN ('ready','draining') AND n.last_heartbeat_at>now()-interval '15 seconds' AND (n.drain_deadline IS NULL OR n.drain_deadline>now()) AND n.public_ingress_failed_at IS NULL
   AND CASE WHEN t.own THEN EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids)
      WHERE p.capability='tunnel' AND p.scope_kind=t.kind AND p.scope_id=t.id AND i.node_id=n.id AND i.state='active' AND paperboat.node_region_v1(n.id,t.kind,t.id)=t.region
       AND paperboat.selfhost_node_usable_v1(i.id,t.kind,t.id))
     ELSE n.region=t.region AND EXISTS (SELECT 1 FROM paperboat.managed_node_authority m JOIN paperboat.operator_regions o ON o.id=m.region_id AND o.enabled
      WHERE m.node_id=n.id AND m.retired_at IS NULL) END)
 FROM (SELECT x.entry_region AS region,substring(x.stable_endpoint from position('.' in x.stable_endpoint)+1) AS base,s.kind,s.id,EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p
   WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=s.kind AND p.scope_id=s.id) AS own
  FROM paperboat.tunnels x CROSS JOIN LATERAL (SELECT CASE WHEN x.owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(x.owner_team_id,x.account_id) AS id) s
  WHERE x.id=wanted_tunnel AND x.entry_region IS NOT NULL AND EXISTS (SELECT 1 FROM paperboat.tunnel_routes r
   WHERE r.tunnel_id=x.id AND r.protocol IN ('tcp','udp') AND (r.deleted_at IS NULL OR x.desired_state='deleted'))) t
$$;

CREATE FUNCTION paperboat.tunnel_has_name(wanted_tunnel text, wanted_name text) RETURNS TABLE(custom boolean)
    LANGUAGE sql STABLE
    AS $$
 -- The name of a machine's own private tunnel is its machine's.
 SELECT false FROM paperboat.managed_hostnames m WHERE m.hostname = wanted_name AND (m.resource_kind = 'tunnel' AND m.resource_id = wanted_tunnel
  OR m.resource_kind <> 'tunnel' AND EXISTS (SELECT 1 FROM paperboat.tunnels t WHERE t.id = wanted_tunnel AND t.stable_endpoint = 'https://' || wanted_name))
 UNION ALL
 SELECT false FROM paperboat.tunnel_address_holds h WHERE h.hostname = wanted_name AND h.tunnel_id = wanted_tunnel AND h.kind = 'incoming'
 UNION ALL
 SELECT true FROM paperboat.tunnel_domains d JOIN paperboat.workspace_domains wd ON wd.id = d.workspace_domain_id AND wd.ownership_state = 'verified'
  WHERE d.hostname = wanted_name AND d.tunnel_id = wanted_tunnel AND d.deleted_at IS NULL AND d.conflict_state = 'clear'
$$;

CREATE FUNCTION paperboat.tunnel_host_allowed(actor text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $_$
#variable_conflict use_column
BEGIN
 RETURN (SELECT machine_capability_allowed($1, $2, 'tunnel_manage') OR ($1 = $2 AND EXISTS(
  SELECT 1 FROM user_machines m WHERE m.id = $2 AND m.owner_team_id IS NOT NULL AND team_host_acts(m.owner_team_id, m.id, false))));
END
$_$;

CREATE FUNCTION paperboat.tunnel_host_ids(wanted_tunnel text) RETURNS text[]
    LANGUAGE sql STABLE
    AS $$
 SELECT coalesce(array_agg(DISTINCT host_id), '{}'::text[]) FROM (
  SELECT created_by_host_id AS host_id FROM paperboat.tunnels WHERE id = wanted_tunnel
 ) hosts
$$;

CREATE FUNCTION paperboat.tunnel_lease_owner_immutable() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 RAISE EXCEPTION 'the owner of a tunnel lease is immutable' USING ERRCODE = '23514';
END $$;

CREATE FUNCTION paperboat.tunnel_maker(tunnel text) RETURNS text
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $_$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN m.owner_team_id IS NULL THEN t.account_id
   WHEN EXISTS(SELECT 1 FROM team_members p WHERE p.team_id = m.owner_team_id AND p.account_id = t.created_by_actor_id AND p.active) THEN t.created_by_actor_id
   ELSE '' END
  FROM tunnels t LEFT JOIN user_machines m ON m.id = t.created_by_host_id WHERE t.id = $1);
END
$_$;

CREATE FUNCTION paperboat.tunnel_management_allowed(actor text, tunnel text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS(SELECT 1 FROM tunnels t JOIN user_machines m ON m.id=t.created_by_host_id WHERE m.deleted_at IS NULL AND t.id=tunnel
  AND tunnel_management_decision(actor, t.id, t.account_id, t.owner_team_id, t.access_mode, t.deleted_at IS NOT NULL, m.user_id, m.owner_team_id,
   m.configured_capabilities,
   CASE WHEN t.owner_team_id IS NOT NULL THEN workspace_publisher_host_capability_allowed(actor, t.owner_team_id, m.id, 'tunnel_manage') END,
   CASE WHEN t.owner_team_id IS NULL AND t.access_mode IN ('private','team') THEN machine_capability_allowed(actor, m.id, 'tunnel_manage') END));
$$;

CREATE FUNCTION paperboat.tunnel_management_decision(actor text, tunnel_id text, tunnel_account text, tunnel_team text, access_mode text, deleted boolean, host_user text, host_team text, host_capabilities text[], team_host_manage boolean, host_manage boolean) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $_$
#variable_conflict use_column
BEGIN
 RETURN (SELECT (tunnel_team IS NOT NULL AND workspace_tunnel_management_decision(actor, tunnel_team, $2, tunnel_account, tunnel_team,
   access_mode, host_user, host_team, host_capabilities, team_host_manage))
  OR (tunnel_team IS NULL AND ((tunnel_account=actor AND host_team IS NULL AND host_user=actor
    AND (host_capabilities @> ARRAY['tunnel_host']::text[] OR EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=$2)))
   OR (access_mode IN ('private','team') AND NOT deleted AND host_capabilities @> ARRAY['tunnel_host']::text[]
    AND coalesce(host_manage, false)))));
END
$_$;

CREATE FUNCTION paperboat.tunnel_page(actor text, workspace_set boolean, workspace_team text, q text, state text, lifetime text, owner text, machine text, token text, service text, after_paused boolean, after_created_at timestamp with time zone, after_id text, row_limit integer) RETURNS TABLE(live bigint, paused bigint, total bigint, ids text[], owners text[])
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_custom_plan'
    AS $$
#variable_conflict use_column
BEGIN
 -- Without a team only the account's own machines count (hosts below): no tunnel on one of them, no list.
 IF NOT EXISTS(SELECT 1 FROM team_members AS tm WHERE tm.account_id = actor AND tm.active)
  AND NOT EXISTS(SELECT 1 FROM user_machines AS m JOIN tunnels AS t ON t.created_by_host_id = m.id
   WHERE m.user_id = actor AND (tunnel_page.state IN ('all','ended','stopped','expired','owner_disconnected','deleted') OR t.deleted_at IS NULL)) THEN
  RETURN QUERY SELECT 0::bigint, 0::bigint, 0::bigint, '{}'::text[], '{}'::text[];
  RETURN;
 END IF;
 RETURN QUERY
 WITH admin_of AS MATERIALIZED (
   -- The teams whose owner or admin the account is: it ends any tunnel on their machines (tunnel_end_allowed), so none of the
   -- rights below is asked for those.
   SELECT tm.team_id FROM team_members AS tm JOIN teams AS tt ON tt.team_id = tm.team_id AND tt.deleted_at IS NULL AND NOT tt.suspended
   WHERE tm.account_id = actor AND tm.active AND (tm.role = 'admin' OR tt.owner_account = actor) AND team_member_sso_ok(tm.team_id, actor)
 ), rules AS (
   -- The allow rules for tunnel_manage in the account's teams whose subject may be the account (any role: a superset).
   SELECT tm.team_id, r.policy_id, r.target_kind, r.target_id FROM team_members AS tm
   JOIN workspace_policies AS p ON p.team_id = tm.team_id
   JOIN workspace_policy_rules AS r ON r.policy_id = p.id AND r.action = 'tunnel_manage' AND NOT r.deny
   WHERE tm.account_id = actor AND tm.active
     AND (r.subject_kind IN ('all', 'role') OR (r.subject_kind = 'account' AND r.subject_id = actor)
       OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups AS g
         WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = actor)))
 ), targets AS (
   SELECT r.team_id, r.target_id AS machine_id FROM rules AS r WHERE r.target_kind = 'machine'
   UNION
   SELECT r.team_id, tg.machine_id FROM rules AS r
   JOIN workspace_policy_tags AS tg ON tg.policy_id = r.policy_id AND tg.tag = r.target_id WHERE r.target_kind = 'tag'
 ), managed AS (
   SELECT m.id FROM user_machines AS m WHERE m.user_id = actor AND m.owner_team_id IS NULL
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN targets AS t ON t.team_id = b.team_id AND t.machine_id = b.resource_id
   WHERE b.resource_kind = 'machine' AND b.active
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN rules AS r ON r.team_id = b.team_id AND r.target_kind = 'all_machines'
   WHERE b.resource_kind = 'machine' AND b.active
 ), hosts AS (
   SELECT m.id FROM managed AS m
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN admin_of AS a ON a.team_id = b.team_id
   WHERE b.resource_kind = 'machine' AND b.active
 ), candidates AS MATERIALIZED (
  SELECT t.id, t.account_id, coalesce(t.owner_team_id, '') AS team, t.access_mode, t.created_by_host_id AS host_id, t.created_at,
   t.deleted_at IS NOT NULL AS deleted, l.tunnel_id IS NOT NULL AS leased, runs.live, runs.paused,
   CASE state WHEN 'current' THEN runs.live OR runs.paused WHEN 'live' THEN runs.live WHEN 'paused' THEN runs.paused ELSE true END AS wanted,
   -- Not EXISTS: the planner would hash every tunnel shared with the workspace for the few that have no team.
   coalesce(CASE WHEN workspace_team IS NOT NULL AND t.owner_team_id IS NULL THEN (SELECT b.active FROM team_resource_bindings AS b
    WHERE b.team_id = workspace_team AND b.resource_kind = 'tunnel' AND b.resource_id = t.id AND b.owner_account = t.account_id AND b.active LIMIT 1) END, false) AS bound
  FROM tunnels AS t LEFT JOIN tunnel_leases AS l ON l.tunnel_id = t.id
   CROSS JOIN LATERAL (SELECT CASE WHEN t.owner_team_id IS NULL THEN t.account_id ELSE t.created_by_actor_id END AS maker) AS made
   CROSS JOIN LATERAL (SELECT t.desired_state='active' AND (t.expires_at IS NULL OR t.expires_at>now()) AS live,
    t.desired_state='paused' AND (t.expires_at IS NULL OR t.expires_at>now()) AS paused) AS runs
  WHERE t.created_by_host_id IN (SELECT hosts.id FROM hosts)
    -- A team's owner or admin as such gets only the team's own tunnels.
    AND (t.owner_team_id IS NOT NULL OR ((t.account_id = actor OR t.access_mode IN ('private', 'team')) AND t.created_by_host_id IN (SELECT m.id FROM managed AS m)))
    -- What workspace_tunnel_management_decision asks of the tunnel's own row, before any permission is looked up.
    AND (NOT workspace_set OR CASE WHEN workspace_team IS NULL THEN t.owner_team_id IS NULL AND t.account_id = actor
     ELSE t.owner_team_id = workspace_team OR t.owner_team_id IS NULL END)
    AND (q='' OR position(lower(q) in lower(t.id||' '||t.name||' '||t.stable_endpoint||' '||t.created_by_host_id))>0)
    AND (lifetime='' OR (lifetime='temporary') = (l.tunnel_id IS NOT NULL))
    -- The states of a live tunnel, as a condition its index answers: the CASE below hides deleted_at from the planner.
    AND (state IN ('all','ended','stopped','expired','owner_disconnected','deleted') OR t.deleted_at IS NULL)
    AND CASE state
     WHEN '' THEN true
     WHEN 'current' THEN true
     WHEN 'live' THEN true
     WHEN 'paused' THEN true
     WHEN 'all' THEN t.deleted_at IS NULL OR l.tunnel_id IS NOT NULL
     WHEN 'expired' THEN l.end_reason='expired' OR (t.deleted_at IS NULL AND t.expires_at<=now())
     WHEN 'ended' THEN l.end_reason IS NOT NULL OR (t.deleted_at IS NULL AND t.expires_at<=now())
     WHEN 'stopped' THEN l.end_reason IN ('stopped','failed')
     WHEN 'owner_disconnected' THEN l.end_reason='owner_lost'
     WHEN 'connecting' THEN l.tunnel_id IS NOT NULL AND t.desired_state='active' AND t.summary_code<>'ready'
     WHEN 'ready' THEN l.tunnel_id IS NOT NULL AND t.desired_state='active' AND t.summary_code='ready'
     WHEN 'deleted' THEN t.deleted_at IS NOT NULL AND l.tunnel_id IS NULL
     ELSE t.desired_state=state END
    AND (owner='' OR CASE owner WHEN 'mine' THEN made.maker=actor WHEN 'shared' THEN made.maker<>actor ELSE made.maker=owner END)
    AND (machine='' OR t.created_by_host_id=machine)
    AND (service='' OR EXISTS(SELECT 1 FROM tunnel_routes AS r WHERE r.tunnel_id=t.id AND r.service_id=service AND r.deleted_at IS NULL))
    AND (token IS NULL OR api_token_scope_sees_item(token, 'tunnel', t.id))
 ), groups AS MATERIALIZED (
  -- The decisions below read of a tunnel its owner, team, access, machine and whether it is deleted, temporary or shared with
  -- the workspace: tunnels alike in all of these get one decision, on any one of them.
  SELECT c.account_id, c.team, nullif(c.team, '') AS owner_team_id, c.access_mode, c.host_id, c.deleted, c.leased, c.bound, min(c.id) AS one,
   count(*) FILTER (WHERE c.live) AS live, count(*) FILTER (WHERE c.paused) AS paused, count(*) FILTER (WHERE c.wanted) AS total
  FROM candidates AS c GROUP BY c.account_id, c.team, c.access_mode, c.host_id, c.deleted, c.leased, c.bound
 ), judged AS MATERIALIZED (
  SELECT g.*, m.user_id AS host_user, m.owner_team_id AS host_team, m.configured_capabilities AS host_capabilities, a.team_id IS NOT NULL AS admins
  FROM groups AS g JOIN user_machines AS m ON m.deleted_at IS NULL AND m.id = g.host_id
  LEFT JOIN admin_of AS a ON a.team_id = m.owner_team_id AND a.team_id = g.owner_team_id AND (NOT workspace_set OR a.team_id = workspace_team)
 ), host_rights AS MATERIALIZED (
  SELECT h.id, machine_capability_allowed(actor, h.id, 'tunnel_manage') AS manage
  FROM (SELECT DISTINCT j.host_id AS id FROM judged AS j WHERE j.owner_team_id IS NULL) AS h
 ), team_rights AS MATERIALIZED (
  SELECT t.id, t.team_id, workspace_publisher_host_capability_allowed(actor, t.team_id, t.id, 'tunnel_manage') AS manage
  FROM (SELECT j.host_id AS id, j.owner_team_id AS team_id FROM judged AS j WHERE j.owner_team_id IS NOT NULL AND NOT j.admins
   UNION SELECT j.host_id, workspace_team FROM judged AS j WHERE workspace_team IS NOT NULL AND NOT j.admins) AS t
 ), allowed AS MATERIALIZED (
  SELECT g.* FROM judged AS g
  LEFT JOIN host_rights AS h ON h.id = g.host_id
  LEFT JOIN team_rights AS own ON own.id = g.host_id AND own.team_id = g.owner_team_id
  LEFT JOIN team_rights AS ws ON ws.id = g.host_id AND ws.team_id = workspace_team
  WHERE g.admins OR (tunnel_management_decision(actor, g.one, g.account_id, g.owner_team_id, g.access_mode, g.deleted, g.host_user,
    g.host_team, g.host_capabilities, own.manage, h.manage)
   -- For the workspace's own tunnel that was this very decision.
   AND (NOT workspace_set OR g.owner_team_id = workspace_team OR workspace_tunnel_management_decision(actor, workspace_team, g.one,
    g.account_id, g.owner_team_id, g.access_mode, g.host_user, g.host_team, g.host_capabilities, ws.manage)))
 ), page AS MATERIALIZED (
  -- 'current' is what runs, then what is paused. IS TRUE keeps the lookup hashed: as a join it may compare every pair.
  SELECT c.id, c.account_id, c.created_at, state = 'current' AND c.paused AS later FROM candidates AS c
  WHERE c.wanted AND ((c.host_id, c.account_id, c.team, c.access_mode, c.deleted, c.leased, c.bound)
     IN (SELECT a.host_id, a.account_id, a.team, a.access_mode, a.deleted, a.leased, a.bound FROM allowed AS a)) IS TRUE
   AND (after_id IS NULL OR (state = 'current' AND c.paused) > after_paused
    OR ((state = 'current' AND c.paused) = after_paused AND (c.created_at, c.id) < (after_created_at, after_id)))
  ORDER BY later, c.created_at DESC, c.id DESC LIMIT row_limit
 )
 SELECT coalesce(sum(a.live), 0)::bigint, coalesce(sum(a.paused), 0)::bigint, coalesce(sum(a.total), 0)::bigint,
  ARRAY(SELECT p.id FROM page AS p ORDER BY p.later, p.created_at DESC, p.id DESC),
  ARRAY(SELECT p.account_id FROM page AS p ORDER BY p.later, p.created_at DESC, p.id DESC)
 FROM allowed AS a;
END $$;

CREATE FUNCTION paperboat.tunnel_path_prefix_valid(prefix text) RETURNS boolean
    LANGUAGE sql IMMUTABLE
    AS $_$
 SELECT COALESCE(prefix, '') = '' OR prefix LIKE '/%' AND prefix !~ '//|[?#\r\n]|/\.\.?(/|$)'
$_$;

CREATE FUNCTION paperboat.tunnel_port_pools_v1(wanted_tunnel text) RETURNS text[]
    LANGUAGE plpgsql
    AS $$
DECLARE
 wanted record;
 policy record;
 own boolean;
 stays boolean := false; -- its numbers are claimed in its own region already
 chosen text;
 domain text;
 waiting text;
 moved boolean;
 pools text[];
BEGIN
 SELECT t.entry_region,CASE WHEN t.owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(t.owner_team_id,t.account_id) AS id
  INTO wanted FROM paperboat.tunnels t WHERE t.id=wanted_tunnel;
 -- Share-locked: a change of the workspace's edges waits for the claims made under the old answer (and then sees them), or
 -- is waited for.
 SELECT mode,installation_ids INTO policy FROM paperboat.selfhost_pool_policies
  WHERE capability='tunnel' AND scope_kind=wanted.kind AND scope_id=wanted.id FOR SHARE;
 own := FOUND AND policy.mode='self-hosted-only';
 IF own THEN
  stays := EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports c WHERE c.tunnel_id=wanted_tunnel AND c.released_at IS NULL
   AND c.pool=wanted.kind||':'||wanted.id||':'||wanted.entry_region);
  IF stays THEN
   chosen := wanted.entry_region;
  ELSE
   SELECT r.id INTO chosen FROM paperboat.own_tunnel_regions_v1(wanted.kind,wanted.id) r WHERE r.id=wanted.entry_region;
  END IF;
 ELSE
  SELECT o.id INTO chosen FROM paperboat.operator_regions o WHERE o.id=wanted.entry_region;
 END IF;
 IF chosen IS NULL THEN
  SELECT d.id INTO chosen FROM paperboat.default_tunnel_region_v1(wanted.kind,wanted.id) d;
 END IF;
 moved := chosen IS DISTINCT FROM wanted.entry_region;
 IF NOT own THEN
  DELETE FROM paperboat.tunnel_entry_domains WHERE tunnel_id=wanted_tunnel;
 ELSIF chosen IS NULL THEN
  RAISE EXCEPTION USING ERRCODE='23514',CONSTRAINT='tunnel_region_domain',
   MESSAGE='TCP and UDP tunnels on your own nodes need a node there. Add one first.';
 ELSIF NOT stays AND (moved OR NOT EXISTS (SELECT 1 FROM paperboat.tunnel_entry_domains e WHERE e.tunnel_id=wanted_tunnel)) THEN
  domain := paperboat.ready_region_domain_v1(wanted.kind,wanted.id,chosen);
  IF domain IS NULL THEN
   SELECT w.hostname INTO waiting FROM paperboat.workspace_domains w WHERE w.purpose='tunnels'
    AND CASE WHEN wanted.kind='team' THEN w.owner_team_id=wanted.id ELSE w.owner_team_id IS NULL AND w.account_id=wanted.id END
    ORDER BY w.ownership_state='verified' DESC,w.hostname LIMIT 1;
   -- Shown to the user as it is (tunnelv1.translate, selfhost.portTaken).
   RAISE EXCEPTION USING ERRCODE='23514',CONSTRAINT='tunnel_region_domain',MESSAGE=CASE WHEN waiting IS NULL
    THEN 'TCP and UDP tunnels on your own nodes need a domain of your own. Add one on the Domains page first.'
    ELSE 'TCP and UDP tunnels on your own nodes need the DNS record of '||rtrim(replace(chosen,'_','-'),'-')||'.'||waiting||'. Set it as the Domains page shows, then try again.' END;
  END IF;
  INSERT INTO paperboat.tunnel_entry_domains(tunnel_id,domain_id) VALUES(wanted_tunnel,domain) ON CONFLICT (tunnel_id) DO UPDATE SET domain_id=excluded.domain_id;
 END IF;
 IF moved THEN
  UPDATE paperboat.tunnels SET entry_region=chosen WHERE id=wanted_tunnel;
 END IF;
 IF NOT own THEN
  pools := ARRAY[coalesce(chosen,'-')];
 ELSE
  pools := ARRAY(SELECT wanted.kind||':'||wanted.id||':'||coalesce(chosen,'') UNION SELECT 'node:'||u.installation_id
  FROM paperboat.selfhost_node_scopes u WHERE u.installation_id=ANY(policy.installation_ids) AND u.region=chosen
   AND ((u.scope_kind=wanted.kind AND u.scope_id=wanted.id) OR (wanted.kind='account' AND u.scope_kind='team'
    AND EXISTS (SELECT 1 FROM paperboat.team_members m WHERE m.team_id=u.scope_id AND m.account_id=wanted.id))) ORDER BY 1); -- also a team they left: they may come back
 END IF;
 IF moved THEN
  PERFORM paperboat.move_public_ports_v1(wanted_tunnel,wanted.kind||':'||wanted.id,pools); -- all its numbers go with it, or none
 END IF;
 RETURN pools;
END $$;

CREATE FUNCTION paperboat.tunnel_public_allowed(actor text, team text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $_$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN $2 IS NOT NULL AND $1 = $3 THEN team_host_acts($2, $3, true)
  ELSE workspace_publisher_host_capability_allowed($1, $2, $3, 'tunnel_manage') AND NOT tunnel_public_denied($1, $2, $3)
   AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id = $3 AND (m.owner_team_id = $2 OR (m.owner_team_id IS NULL AND m.user_id = $1))) END);
END
$_$;

CREATE FUNCTION paperboat.tunnel_public_denied(actor text, team text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $_$
#variable_conflict use_column
BEGIN
 RETURN (SELECT machine_policy_denies($1, $3, 'public_tunnel') OR ($2 IS NOT NULL AND workspace_rule_denies($1, $2, $3, 'public_tunnel')));
END
$_$;

CREATE FUNCTION paperboat.tunnel_public_listener_capacity_guard_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF NEW.protocol IN ('tcp','udp') AND (NEW.public_tcp_listener_id IS NULL OR NEW.public_tcp_port IS NULL) THEN
 RAISE EXCEPTION 'public listener capacity is exhausted' USING ERRCODE='23514',CONSTRAINT='tunnel_routes_public_listener_capacity_check';
 END IF;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.tunnel_public_port_claim_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
 scope record;
BEGIN
 IF TG_OP <> 'DELETE' AND NEW.protocol IN ('tcp','udp') AND NEW.desired_state <> 'deleted' THEN
  SELECT CASE WHEN owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(owner_team_id,account_id) AS id
   INTO scope FROM paperboat.tunnels WHERE id=NEW.tunnel_id;
  IF NOT paperboat.claim_public_port_v1(NEW.public_tcp_port,NEW.tunnel_id,scope.kind||':'||scope.id,
   paperboat.tunnel_port_pools_v1(NEW.tunnel_id)) THEN
   RAISE EXCEPTION 'Public port % is already used by another tunnel. Delete this TCP or UDP route and add it again to get a new port.', NEW.public_tcp_port
    USING ERRCODE='23505',CONSTRAINT='tunnel_public_ports_owner';
  END IF;
 END IF;
 IF TG_OP <> 'INSERT' AND OLD.protocol IN ('tcp','udp') AND OLD.desired_state <> 'deleted' THEN
  -- Two statements: the second one's snapshot is taken after the lock, so it sees a route committed meanwhile.
  PERFORM 1 FROM paperboat.tunnel_public_ports WHERE port=OLD.public_tcp_port AND tunnel_id=OLD.tunnel_id ORDER BY pool FOR UPDATE;
  UPDATE paperboat.tunnel_public_ports claim SET released_at=now() WHERE claim.port=OLD.public_tcp_port AND claim.tunnel_id=OLD.tunnel_id
   AND claim.released_at IS NULL AND NOT EXISTS (SELECT 1 FROM paperboat.tunnel_routes r WHERE r.tunnel_id=OLD.tunnel_id
    AND r.public_tcp_port=OLD.public_tcp_port AND r.protocol IN ('tcp','udp') AND r.desired_state <> 'deleted');
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.tunnel_region_host_v1(wanted_kind text, wanted_id text, region text, own boolean, base text) RETURNS text
    LANGUAGE sql STABLE
    AS $$
SELECT CASE WHEN NOT own THEN paperboat.tunnel_region_label_v1(wanted_kind,wanted_id,region,false)||'.'||base
 ELSE coalesce((SELECT rtrim(replace(region,'_','-'),'-')||'.'||w.hostname FROM paperboat.workspace_domains w
  WHERE w.id=paperboat.ready_region_domain_v1(wanted_kind,wanted_id,region)),'') END
$$;

CREATE FUNCTION paperboat.tunnel_region_label_reserved_v1(label text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $_$
SELECT label ~ '^own-(.*-[0-9a-f]{8}|[0-9a-f]{32})$' OR EXISTS (SELECT 1 FROM paperboat.operator_regions WHERE replace(id,'_','-')=label)
$_$;

CREATE FUNCTION paperboat.tunnel_region_label_v1(wanted_kind text, wanted_id text, region text, own boolean) RETURNS text
    LANGUAGE sql IMMUTABLE
    AS $$
SELECT CASE WHEN own THEN 'own-'||left(replace(region,'_','-'),50)||'-'||left(md5(wanted_kind||':'||wanted_id||':'||region),8) ELSE replace(region,'_','-') END
$$;

CREATE FUNCTION paperboat.tunnel_region_name_taken_v1(wanted text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
SELECT EXISTS (SELECT 1 FROM paperboat.tunnel_domains x WHERE x.hostname=wanted AND x.deleted_at IS NULL)
 OR EXISTS (SELECT 1 FROM paperboat.preview_domains x WHERE x.hostname=wanted AND x.deleted_at IS NULL)
$$;

CREATE FUNCTION paperboat.tunnel_route_service(route text) RETURNS TABLE(address text, stands boolean)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $_$
 SELECT a.address, a.address IS NOT NULL AND tunnel_service_stands(r.service_id, t.account_id, t.owner_team_id, t.created_by_host_id, a.address)
 FROM tunnel_routes r JOIN tunnels t ON t.id = r.tunnel_id
 CROSS JOIN LATERAL (SELECT tunnel_service_address(r.service_id, t.created_by_host_id, substring(r.origin_address FROM ':([0-9]{1,5})$')::integer) AS address) a
 WHERE r.id = route
$_$;

CREATE FUNCTION paperboat.tunnel_service_address(service text, machine text, port integer) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN n.kind = 'port' THEN 'localhost' WHEN strpos(n.target, ':') > 0 THEN '[' || n.target || ']' ELSE n.target END || ':' || tunnel_service_address.port
 FROM machine_port_names n WHERE n.id = service AND n.machine_id = machine AND tunnel_service_address.port BETWEEN 1 AND 65535
  AND (n.kind = 'host' OR (n.kind IN ('port', 'host_port') AND n.port = tunnel_service_address.port))
$$;

CREATE FUNCTION paperboat.tunnel_service_offered(service text, actor text, team text, machine text, address text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $_$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN $3 IS NOT NULL AND $2 = $4 THEN EXISTS(SELECT 1 FROM team_members p JOIN users u ON u.id = p.account_id AND u.status = 'active'
   WHERE p.team_id = $3 AND p.active AND NOT isempty(workspace_policy_ports(p.account_id, $3, $4, 'tunnel_manage')) AND tunnel_service_reached($1, p.account_id, $3, $4, $5))
  ELSE tunnel_service_reached($1, $2, $3, $4, $5) END);
END
$_$;

CREATE FUNCTION paperboat.tunnel_service_reached(service text, actor text, team text, machine text, address text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $_$
 SELECT EXISTS(SELECT 1 FROM machine_port_names n CROSS JOIN LATERAL (SELECT substring(tunnel_service_reached.address FROM ':([0-9]{1,5})$')::integer AS port) a
  WHERE n.id = service AND n.owner_team_id IS NOT DISTINCT FROM team AND coalesce(n.owner_account_id, actor) = actor
   AND tunnel_service_address(service, machine, a.port) = tunnel_service_reached.address
   AND CASE WHEN n.kind = 'port' THEN EXISTS(SELECT 1 FROM machine_service_authorities(actor, machine, a.port) g WHERE g.team_id IS NOT DISTINCT FROM team)
    ELSE EXISTS(SELECT 1 FROM machine_lan_service_authorities(actor, machine, service, a.port) g WHERE g.team_id IS NOT DISTINCT FROM team) END)
$_$;

CREATE FUNCTION paperboat.tunnel_service_stands(service text, actor text, team text, machine text, address text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $_$
 SELECT CASE WHEN EXISTS(SELECT 1 FROM user_machines m WHERE m.id = machine AND m.owner_team_id = team)
  THEN EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = service AND n.owner_team_id = team
   AND tunnel_service_address(service, machine, substring(tunnel_service_stands.address FROM ':([0-9]{1,5})$')::integer) = tunnel_service_stands.address)
  ELSE tunnel_service_reached(service, actor, team, machine, tunnel_service_stands.address) END
$_$;

CREATE FUNCTION paperboat.tunnel_stays_deleted() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 RAISE EXCEPTION 'a deleted tunnel cannot be used again' USING ERRCODE = '23514';
END $$;

CREATE FUNCTION paperboat.workspace_domain_bindings_follow_state() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    UPDATE paperboat.tunnel_domains SET generation = generation + 1, updated_at = now()
    WHERE workspace_domain_id = NEW.id AND deleted_at IS NULL;
    UPDATE paperboat.preview_domains SET generation = generation + 1, updated_at = now()
    WHERE workspace_domain_id = NEW.id AND deleted_at IS NULL;
    RETURN NULL;
END;
$$;

CREATE FUNCTION paperboat.workspace_domain_bindings_withdraw() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    UPDATE paperboat.tunnel_domains SET
        certificate_state = CASE WHEN certificate_state = 'not_applicable' THEN 'not_applicable' ELSE 'revoked' END,
        conflict_state = 'quarantined', quarantine_until = now(), -- already over: the next owner may bind at once
        deleted_at = now(), generation = generation + 1, updated_at = now()
    WHERE workspace_domain_id = OLD.id AND deleted_at IS NULL;
    UPDATE paperboat.preview_domains SET
        certificate_state = CASE WHEN certificate_state = 'not_applicable' THEN 'not_applicable' ELSE 'revoked' END,
        conflict_state = 'quarantined', quarantine_until = now(), -- already over: the next owner may bind at once
        deleted_at = now(), generation = generation + 1, updated_at = now()
    WHERE workspace_domain_id = OLD.id AND deleted_at IS NULL;
    RETURN OLD;
END;
$$;

CREATE FUNCTION paperboat.workspace_domain_verified(wanted_id text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
 SELECT EXISTS(SELECT 1 FROM paperboat.workspace_domains WHERE id=wanted_id AND ownership_state='verified');
$$;

CREATE FUNCTION paperboat.workspace_preview_management_allowed(actor text, team text, preview text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS(SELECT 1 FROM preview_leases p JOIN user_machines m ON m.id=p.owner_machine_id WHERE m.deleted_at IS NULL AND p.id=preview
  AND workspace_preview_management_decision(actor, team, p.id, p.account_id, p.owner_team_id, p.access_mode, m.user_id, m.owner_team_id,
   m.configured_capabilities, CASE WHEN team IS NOT NULL THEN workspace_publisher_host_capability_allowed(actor, team, m.id, 'preview_manage') END));
$$;

CREATE FUNCTION paperboat.workspace_preview_management_decision(actor text, team text, preview_id text, preview_account text, preview_team text, access_mode text, host_user text, host_team text, host_capabilities text[], host_manage boolean) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
 SELECT (CASE WHEN team IS NULL THEN preview_team IS NULL AND preview_account=actor AND host_team IS NULL AND host_user=actor
  ELSE (host_capabilities @> ARRAY['preview_launch']::text[] OR (preview_account=actor AND host_user=actor AND host_team IS NULL))
   AND (access_mode IN ('private','team') OR (preview_account=actor AND host_user=actor AND host_team IS NULL))
   AND (preview_team=team OR (preview_team IS NULL AND paperboat.preview_bound_to_team(team, preview_id, preview_account))) END)
  AND (team IS NULL OR coalesce(host_manage, false));
$$;

CREATE FUNCTION paperboat.workspace_private_domain(wanted_reference text) RETURNS TABLE(hostname text, ready boolean)
    LANGUAGE sql STABLE
    AS $$
 SELECT d.hostname, d.private_ready FROM paperboat.workspace_domains d
 WHERE d.challenge_reference=wanted_reference AND d.purpose='private' AND d.verified_at IS NOT NULL;
$$;

CREATE FUNCTION paperboat.workspace_tunnel_management_allowed(actor text, team text, tunnel text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS(SELECT 1 FROM tunnels t JOIN user_machines m ON m.id=t.created_by_host_id WHERE m.deleted_at IS NULL AND t.id=tunnel
  AND workspace_tunnel_management_decision(actor, team, t.id, t.account_id, t.owner_team_id, t.access_mode, m.user_id, m.owner_team_id,
   m.configured_capabilities, CASE WHEN team IS NOT NULL THEN workspace_publisher_host_capability_allowed(actor, team, m.id, 'tunnel_manage') END));
$$;

CREATE FUNCTION paperboat.workspace_tunnel_management_decision(actor text, team text, tunnel_id text, tunnel_account text, tunnel_team text, access_mode text, host_user text, host_team text, host_capabilities text[], host_manage boolean) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $_$
#variable_conflict use_column
BEGIN
 RETURN (SELECT (CASE WHEN team IS NULL THEN tunnel_team IS NULL AND tunnel_account=actor AND host_team IS NULL AND host_user=actor
   AND (host_capabilities @> ARRAY['tunnel_host']::text[] OR EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=$3))
  ELSE (host_capabilities @> ARRAY['tunnel_host']::text[] OR (tunnel_account=actor AND host_user=actor AND host_team IS NULL))
   AND (access_mode IN ('private','team') OR host_team=team OR (tunnel_account=actor AND host_user=actor AND host_team IS NULL))
   AND (tunnel_team=team OR (tunnel_team IS NULL AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=team
    AND b.resource_kind='tunnel' AND b.resource_id=$3 AND b.owner_account=tunnel_account AND b.active))) END)
  AND (team IS NULL OR coalesce(host_manage, false)));
END
$_$;

CREATE FUNCTION paperboat.workspace_tunnel_stands(maker text, team text, tunnel text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $_$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN $2 IS NULL THEN workspace_tunnel_management_allowed($1,NULL,$3)
   AND NOT EXISTS(SELECT 1 FROM tunnels x WHERE x.id=$3 AND x.access_mode='public' AND tunnel_public_denied($1,NULL,x.created_by_host_id))
  WHEN EXISTS(SELECT 1 FROM tunnels x JOIN user_machines m ON m.id=x.created_by_host_id WHERE x.id=$3 AND m.owner_team_id=$2) THEN EXISTS(
   SELECT 1 FROM tunnels x JOIN user_machines m ON m.id=x.created_by_host_id AND m.deleted_at IS NULL AND m.revoked_at IS NULL
   JOIN teams t ON t.team_id=m.owner_team_id AND t.deleted_at IS NULL AND NOT t.suspended
   JOIN team_resource_bindings b ON b.team_id=t.team_id AND b.resource_kind='machine' AND b.resource_id=m.id AND b.active
   WHERE x.id=$3 AND t.team_id=$2 AND x.owner_team_id=$2 AND team_paid_entitled($2)
    AND (EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=x.id AND l.owner_session_kind='lazy_runtime')
     OR (m.configured_capabilities @> ARRAY['tunnel_host']::text[] AND team_host_acts($2,m.id,x.access_mode='public'))))
  ELSE EXISTS(
  SELECT 1 FROM tunnels x JOIN user_machines m ON m.id=x.created_by_host_id AND m.deleted_at IS NULL AND m.revoked_at IS NULL
  JOIN teams t ON t.team_id=$2 AND t.deleted_at IS NULL AND NOT t.suspended
  JOIN team_members member ON member.team_id=t.team_id AND member.account_id=$1 AND member.active
  WHERE x.id=$3 AND EXISTS(SELECT 1 FROM users u WHERE u.id=$1 AND u.status='active')
   AND NOT machine_policy_denies($1,m.id,'tunnel_manage')
   AND (x.access_mode<>'public' OR NOT tunnel_public_denied($1,$2,m.id))
   AND workspace_tunnel_management_decision($1,$2,x.id,x.account_id,x.owner_team_id,x.access_mode,m.user_id,m.owner_team_id,m.configured_capabilities,
    (m.user_id=$1 AND m.owner_team_id IS NULL) OR (team_paid_entitled($2)
     AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=$2 AND b.resource_kind='machine' AND b.resource_id=m.id AND b.active
      AND (m.owner_team_id=$2 OR (m.owner_team_id IS NULL AND b.owner_account=m.user_id)))
     AND NOT isempty(workspace_policy_ports($1,$2,m.id,'tunnel_manage'))))) END);
END
$_$;

-- Views

CREATE VIEW paperboat.current_tunnel_route_viewer_policy AS
  SELECT
    r.id AS route_id,
    CASE
      WHEN p.audience IS NOT NULL AND t.access_mode <> 'public' THEN 'private'
      ELSE t.access_mode
    END::text AS effective_access_mode,
    COALESCE(p.generation, t.access_generation)::bigint AS viewer_policy_generation
  FROM paperboat.tunnel_routes r
  JOIN paperboat.tunnels t ON t.id = r.tunnel_id
  LEFT JOIN paperboat.browser_viewer_policies p
    ON p.resource_kind = 'tunnel'
   AND p.resource_id = t.id
   AND p.owner_account_id = t.account_id
   AND r.protocol = 'http'
   AND t.access_mode <> 'team';

CREATE VIEW paperboat.inspector_native_admissions AS
 SELECT i.credential_id,
    i.account_id,
    i.owner_account_id,
    i.native_cli_session_id,
    i.native_machine_id,
    i.expires_at
   FROM ((((paperboat.inspector_credentials i
     JOIN paperboat.cli_client_sessions c ON (((c.id = i.native_cli_session_id) AND (c.user_id = i.account_id) AND (c.state = 'active'::text) AND (c.revoked_at IS NULL))))
     JOIN paperboat.user_machines m ON (((m.id = i.native_machine_id) AND (m.user_id = i.owner_account_id) AND (m.installation_generation = i.native_machine_generation) AND (m.deleted_at IS NULL) AND (m.revoked_at IS NULL))))
     JOIN paperboat.users actor ON (((actor.id = i.account_id) AND (actor.status = 'active'::text))))
     JOIN paperboat.users owner ON (((owner.id = i.owner_account_id) AND ((owner.status = 'active'::text) OR (m.owner_team_id IS NOT NULL)))))
  WHERE ((i.revoked_at IS NULL) AND (((i.team_id IS NULL) AND (i.account_id = i.owner_account_id)) OR (EXISTS ( SELECT 1
           FROM (((paperboat.teams t
             JOIN paperboat.team_members tm ON (((tm.team_id = t.team_id) AND (tm.account_id = i.account_id))))
             JOIN paperboat.team_resource_bindings b ON (((b.team_id = t.team_id) AND (b.resource_kind = i.resource_kind) AND (b.resource_id = i.resource_id))))
             JOIN paperboat.workspace_policies w ON ((w.team_id = t.team_id)))
          WHERE ((t.team_id = i.team_id) AND (t.deleted_at IS NULL) AND (t.generation = i.team_generation) AND tm.active AND (tm.membership_generation = i.membership_generation) AND b.active AND (b.owner_account = i.owner_account_id) AND (b.generation = i.binding_generation) AND (w.version = i.grant_generation) AND paperboat.workspace_policy_resource_allowed(i.account_id, t.team_id, i.resource_kind, i.resource_id, i.action))))) AND ((i.resource_kind = 'tunnel'::text) AND (EXISTS ( SELECT 1
           FROM (paperboat.tunnels t
             JOIN paperboat.tunnel_routes r ON ((r.tunnel_id = t.id)))
          WHERE ((t.id = i.resource_id) AND (t.account_id = i.owner_account_id) AND (t.desired_state = 'active'::text) AND (t.deleted_at IS NULL) AND ((t.expires_at IS NULL) OR (t.expires_at > now())) AND (r.id = i.route_id) AND (r.generation = i.route_generation) AND (r.generation = i.target_generation) AND (r.generation = i.resource_generation) AND (r.desired_state = 'active'::text) AND (r.deleted_at IS NULL) AND (t.created_by_host_id = i.native_machine_id)
           AND (NOT EXISTS ( SELECT 1 FROM paperboat.tunnel_leases l WHERE l.tunnel_id = t.id AND (l.end_reason IS NOT NULL OR l.lease_deadline <= now()))))))));

CREATE VIEW paperboat.leased_tunnels AS
 SELECT t.id, t.name, t.stable_endpoint AS endpoint, t.account_id, t.owner_team_id, t.created_by_actor_id AS actor_id,
  l.owner_machine_id, l.owner_session_id, l.owner_session_kind,
  r.id AS tunnel_route_id, r.origin_scheme AS target_scheme, r.origin_address AS target_address, r.host_override AS host_header,
  t.access_mode, l.lease_deadline, t.expires_at AS user_deadline, l.last_renewed_at, t.summary_code,
  coalesce(l.end_reason, 'active')::text AS terminal_state, t.created_at, t.deleted_at AS stopped_at, t.generation
 FROM paperboat.tunnel_leases l
 JOIN paperboat.tunnels t ON t.id = l.tunnel_id
 JOIN paperboat.tunnel_routes r ON r.id = 'rte_' || t.id || '_default';

CREATE VIEW paperboat.preview_routes AS
 SELECT p.id AS preview_id,
    p.account_id,
    x.route_id AS operation_id,
    p.owner_machine_id,
    p.owner_session_id,
    p.owner_machine_id AS host_id,
    COALESCE((ra.admission -> 'binding'::text) ->> 'tunnel_id'::text, ''::text)::text AS tunnel_id,
    COALESCE((ra.admission -> 'binding'::text) ->> 'connector_id'::text, ''::text)::text AS connector_id,
    ra.session_id AS connector_session_id,
    ra.worker_generation AS process_generation,
    COALESCE(((ra.admission -> 'binding'::text) ->> 'config_generation'::text)::bigint, 0::bigint)::bigint AS config_generation,
    x.route_id,
    r.revision AS route_generation,
    1::bigint AS lease_generation,
    COALESCE(ra.admission ->> 'config_content_hash'::text, ''::text)::text AS config_content_hash,
    x.edge_node_id,
    x.edge_process_epoch,
    x.generation AS attachment_generation,
    ra.public_identity_key AS machine_identity_public_key,
    COALESCE(ARRAY( SELECT jsonb_array_elements_text(ra.admission -> 'edge_endpoints'::text) AS jsonb_array_elements_text), '{}'::text[])::text[] AS edge_endpoints,
    COALESCE((ra.admission -> 'binding'::text) ->> 'edge_carrier_server_spki_sha256'::text, ''::text)::text AS edge_carrier_server_spki_sha256,
    COALESCE((ra.admission -> 'binding'::text) ->> 'edge_carrier_server_certificate_chain_pem'::text, ''::text)::text AS edge_carrier_server_certificate_chain_pem,
        CASE
            WHEN p.ready_at IS NOT NULL THEN 'ready'::text
            ELSE 'edge_ready'::text
        END AS state,
    true AS edge_ready,
    p.ready_at IS NOT NULL AS origin_ready,
    LEAST(ra.expires_at, now() + '00:10:00'::interval)::timestamptz AS expires_at,
    true AS endpoint
   FROM paperboat.endpoint_edge_assignments x
     JOIN paperboat.endpoint_routes r ON r.id = x.route_id
     JOIN paperboat.endpoints e ON e.id = x.endpoint_id AND e.kind = 'preview'::text AND e.desired_state = 'active'::text
     JOIN paperboat.preview_leases p ON p.id = e.preview_lease_id
     JOIN paperboat.runtime_carrier_attachments ra ON ra.machine_id = e.agent_machine_id AND ra.edge_node_id = x.edge_node_id AND ra.edge_process_epoch = x.edge_process_epoch AND ra.session_id = x.carrier_session_id
     JOIN paperboat.control_tunnel_nodes n ON n.id = x.edge_node_id AND n.process_epoch = x.edge_process_epoch AND n.last_heartbeat_at > (now() - '00:00:30'::interval)
  WHERE x.desired = 'active'::text AND x.observed_ready AND n.carriers_reported_at > (now() - '00:02:00'::interval) AND ra.expires_at > now() AND (EXISTS ( SELECT 1
           FROM paperboat.user_machines m
          WHERE m.id = e.agent_machine_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL));

CREATE VIEW paperboat.shared_443_names_v1 AS
 SELECT ('route:'::text || r.id) AS owner,
    (r.protocol = 'tls'::text) AS passthrough,
    lower(rtrim(COALESCE(r.match_hostname, ('*.'::text || r.wildcard_suffix), SUBSTRING(t.stable_endpoint FROM 9)), '.'::text)) AS hostname
   FROM (paperboat.tunnel_routes r
     JOIN paperboat.tunnels t ON ((t.id = r.tunnel_id)))
  WHERE ((r.protocol = ANY (ARRAY['http'::text, 'tls'::text])) AND (r.desired_state <> 'deleted'::text) AND (t.desired_state <> 'deleted'::text))
UNION ALL
 SELECT ('domain:'::text || d.id) AS owner,
    (r.protocol = 'tls'::text) AS passthrough,
    lower(rtrim(d.hostname, '.'::text)) AS hostname
   FROM ((paperboat.tunnel_domains d
     JOIN paperboat.tunnel_routes r ON ((r.id = d.route_id)))
     JOIN paperboat.tunnels t ON ((t.id = r.tunnel_id)))
  WHERE ((d.deleted_at IS NULL) AND (r.protocol = ANY (ARRAY['http'::text, 'tls'::text])) AND (r.desired_state <> 'deleted'::text) AND (t.desired_state <> 'deleted'::text))
UNION ALL
 SELECT ('preview:'::text || preview_leases.id) AS owner,
    false AS passthrough,
    lower(rtrim(SUBSTRING(preview_leases.endpoint FROM 9), '.'::text)) AS hostname
   FROM paperboat.preview_leases
  WHERE (preview_leases.terminal_state = 'active'::text)
UNION ALL
 SELECT ('preview-domain:'::text || d.id) AS owner,
    false AS passthrough,
    lower(rtrim(d.hostname, '.'::text)) AS hostname
   FROM (paperboat.preview_domains d
     JOIN paperboat.preview_leases p ON ((p.id = d.preview_id)))
  WHERE ((d.deleted_at IS NULL) AND (p.terminal_state = 'active'::text))
UNION ALL
 SELECT ('node:'::text || control_tunnel_nodes.id) AS owner,
    false AS passthrough,
    lower(rtrim(control_tunnel_nodes.endpoint_host, '.'::text)) AS hostname
   FROM paperboat.control_tunnel_nodes
  WHERE (control_tunnel_nodes.endpoint_host IS NOT NULL);

CREATE VIEW paperboat.tunnel_route_ready_edges_v1 AS
 SELECT e.account_id,
    e.tunnel_id,
    er.tunnel_route_id AS route_id,
    ea.edge_node_id,
    ea.edge_process_epoch,
    ea.generation AS assignment_generation
   FROM paperboat.endpoint_edge_assignments ea
     JOIN paperboat.endpoint_routes er ON er.id = ea.route_id
     JOIN paperboat.endpoints e ON e.id = er.endpoint_id
  WHERE e.kind = 'tunnel'::text AND e.desired_state = 'active'::text AND ea.desired = 'active'::text AND ea.observed_ready;

-- Triggers

CREATE TRIGGER carry_owner_fingerprint BEFORE INSERT OR UPDATE ON paperboat.browser_access_sessions FOR EACH ROW EXECUTE FUNCTION paperboat.carry_owner_fingerprint();
CREATE TRIGGER carry_owner_fingerprint BEFORE INSERT OR UPDATE ON paperboat.browser_access_transactions FOR EACH ROW EXECUTE FUNCTION paperboat.carry_owner_fingerprint();
CREATE TRIGGER browser_viewer_policies_private_routes AFTER INSERT OR UPDATE OF audience, generation ON paperboat.browser_viewer_policies FOR EACH ROW EXECUTE FUNCTION paperboat.publish_private_routes_viewer_policy();
CREATE TRIGGER viewer_policy_deleted_tells_edges AFTER DELETE ON paperboat.browser_viewer_policies REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.tunnel_viewers_changed();
CREATE TRIGGER viewer_policy_ends_preview_handover AFTER INSERT OR DELETE OR UPDATE ON paperboat.browser_viewer_policies FOR EACH ROW EXECUTE FUNCTION paperboat.end_preview_handover();
CREATE TRIGGER viewer_policy_tells_edges AFTER UPDATE ON paperboat.browser_viewer_policies REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.tunnel_viewers_changed();
CREATE TRIGGER control_routes_notify_carrier AFTER UPDATE OF environment_id, kind, desired_state, desired_revision, public_host, managed_public_host ON paperboat.control_routes FOR EACH ROW WHEN (((new.kind = 'runtime_https_wss'::text) AND ((old.environment_id, old.kind, old.desired_state, old.desired_revision, old.public_host, old.managed_public_host) IS DISTINCT FROM (new.environment_id, new.kind, new.desired_state, new.desired_revision, new.public_host, new.managed_public_host)))) EXECUTE FUNCTION paperboat.notify_route_carrier();
CREATE TRIGGER remember_managed_runtime_host BEFORE INSERT ON paperboat.control_routes FOR EACH ROW EXECUTE FUNCTION paperboat.remember_managed_runtime_host();
CREATE TRIGGER endpoint_edge_assignments_changed BEFORE INSERT OR UPDATE ON paperboat.endpoint_edge_assignments FOR EACH ROW EXECUTE FUNCTION paperboat.endpoint_assignment_changed();
CREATE TRIGGER endpoint_edge_assignments_notify_delete AFTER DELETE ON paperboat.endpoint_edge_assignments FOR EACH ROW EXECUTE FUNCTION paperboat.notify_edge_assignment();
CREATE TRIGGER endpoint_edge_assignments_notify_insert AFTER INSERT ON paperboat.endpoint_edge_assignments FOR EACH ROW EXECUTE FUNCTION paperboat.notify_edge_assignment();
CREATE TRIGGER endpoint_edge_assignments_notify_update AFTER UPDATE ON paperboat.endpoint_edge_assignments FOR EACH ROW WHEN ((old.changed_at IS DISTINCT FROM new.changed_at)) EXECUTE FUNCTION paperboat.notify_edge_assignment();
CREATE TRIGGER endpoint_edge_assignments_private_routes_insert AFTER INSERT ON paperboat.endpoint_edge_assignments REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_private_routes_assignments();
CREATE TRIGGER endpoint_edge_assignments_private_routes_update AFTER UPDATE ON paperboat.endpoint_edge_assignments REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_private_routes_assignments();
CREATE TRIGGER endpoint_routes_changed AFTER UPDATE OF hostname, revision ON paperboat.endpoint_routes FOR EACH ROW WHEN (((old.hostname, old.revision) IS DISTINCT FROM (new.hostname, new.revision))) EXECUTE FUNCTION paperboat.endpoint_route_changed();
CREATE TRIGGER endpoint_routes_private_routes AFTER UPDATE OF hostname, revision ON paperboat.endpoint_routes FOR EACH ROW WHEN (((old.hostname, old.revision) IS DISTINCT FROM (new.hostname, new.revision))) EXECUTE FUNCTION paperboat.publish_private_routes_endpoint();
CREATE TRIGGER endpoints_changed AFTER UPDATE OF desired_state, access_mode ON paperboat.endpoints FOR EACH ROW WHEN (((old.desired_state, old.access_mode) IS DISTINCT FROM (new.desired_state, new.access_mode))) EXECUTE FUNCTION paperboat.endpoint_changed();
CREATE TRIGGER endpoints_private_routes AFTER UPDATE ON paperboat.endpoints REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_private_routes_endpoints();
CREATE TRIGGER inspector_usage_admission AFTER INSERT ON paperboat.inspector_credentials FOR EACH ROW EXECUTE FUNCTION paperboat.snapshot_inspector_usage_authority();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE OR UPDATE ON paperboat.inspector_credentials FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER lazy_hostname_reservation BEFORE INSERT ON paperboat.lazy_access_policies FOR EACH ROW EXECUTE FUNCTION paperboat.reserve_managed_hostname();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE OR UPDATE ON paperboat.lazy_access_policies FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER managed_hostname_new_holder AFTER INSERT ON paperboat.managed_hostnames FOR EACH ROW WHEN ((new.resource_kind = 'tunnel'::text)) EXECUTE FUNCTION paperboat.forget_name_refusals();
CREATE TRIGGER managed_hostname_region_label BEFORE INSERT OR UPDATE OF hostname ON paperboat.managed_hostnames FOR EACH ROW WHEN ((new.resource_kind = ANY (ARRAY['tunnel'::text, 'preview'::text]))) EXECUTE FUNCTION paperboat.refuse_region_label_v1();
CREATE TRIGGER preview_domain_region_name BEFORE INSERT ON paperboat.preview_domains FOR EACH ROW WHEN ((new.deleted_at IS NULL)) EXECUTE FUNCTION paperboat.refuse_region_domain_name_v1();
CREATE TRIGGER preview_domains_global_hostname_claim_v1 BEFORE INSERT OR UPDATE OF hostname, account_id, deleted_at, quarantine_until ON paperboat.preview_domains FOR EACH ROW EXECUTE FUNCTION paperboat.enforce_preview_tunnel_domain_hostname_claim_v1();
CREATE TRIGGER shared_443_check AFTER INSERT OR DELETE OR UPDATE OF hostname, deleted_at, preview_id ON paperboat.preview_domains FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_lock BEFORE INSERT OR DELETE OR UPDATE OF hostname, deleted_at, preview_id ON paperboat.preview_domains FOR EACH STATEMENT EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER peer_policy_inspected AFTER DELETE ON paperboat.preview_leases FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_inspected();
CREATE TRIGGER peer_policy_inspected_update AFTER UPDATE ON paperboat.preview_leases FOR EACH ROW WHEN ((((old.terminal_state, old.user_deadline, old.account_id) IS DISTINCT FROM (new.terminal_state, new.user_deadline, new.account_id)) OR (new.lease_deadline < old.lease_deadline))) EXECUTE FUNCTION paperboat.publish_peer_policy_inspected();
CREATE TRIGGER preview_hostname_reservation BEFORE INSERT ON paperboat.preview_leases FOR EACH ROW EXECUTE FUNCTION paperboat.reserve_managed_hostname();
CREATE TRIGGER preview_leases_access_keys_delete AFTER DELETE ON paperboat.preview_leases FOR EACH ROW EXECUTE FUNCTION paperboat.delete_access_keys('preview');
CREATE TRIGGER preview_leases_access_keys_end AFTER UPDATE OF terminal_state ON paperboat.preview_leases FOR EACH ROW WHEN (((old.terminal_state = 'active'::text) AND (new.terminal_state <> 'active'::text))) EXECUTE FUNCTION paperboat.delete_access_keys('preview');
CREATE TRIGGER preview_leases_endpoint_changed AFTER UPDATE OF terminal_state ON paperboat.preview_leases FOR EACH ROW WHEN ((old.terminal_state IS DISTINCT FROM new.terminal_state)) EXECUTE FUNCTION paperboat.endpoint_lease_changed();
CREATE TRIGGER preview_leases_private_routes AFTER UPDATE ON paperboat.preview_leases REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_private_routes_leases();
CREATE TRIGGER preview_leases_publish_insert AFTER INSERT ON paperboat.preview_leases FOR EACH ROW EXECUTE FUNCTION paperboat.publish_machine_preview();
CREATE TRIGGER preview_leases_publish_update AFTER UPDATE OF terminal_state, access_mode, target_scheme, target_address ON paperboat.preview_leases FOR EACH ROW WHEN (((old.terminal_state IS DISTINCT FROM new.terminal_state) OR (old.access_mode IS DISTINCT FROM new.access_mode) OR (old.target_scheme IS DISTINCT FROM new.target_scheme) OR (old.target_address IS DISTINCT FROM new.target_address))) EXECUTE FUNCTION paperboat.publish_machine_preview();
CREATE TRIGGER preview_leases_viewer_policies_delete AFTER DELETE ON paperboat.preview_leases FOR EACH ROW EXECUTE FUNCTION paperboat.delete_preview_viewer_policies();
CREATE TRIGGER preview_owner_identity_immutable BEFORE UPDATE ON paperboat.preview_leases FOR EACH ROW EXECUTE FUNCTION paperboat.preview_owner_identity_immutable();
CREATE TRIGGER preview_workspace_immutable BEFORE UPDATE OF owner_team_id ON paperboat.preview_leases FOR EACH ROW EXECUTE FUNCTION paperboat.publisher_workspace_immutable();
CREATE TRIGGER shared_443_active_again_1_lock AFTER UPDATE ON paperboat.preview_leases FOR EACH ROW WHEN (((old.terminal_state <> 'active'::text) AND (new.terminal_state = 'active'::text))) EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER shared_443_active_again_2_check AFTER UPDATE ON paperboat.preview_leases FOR EACH ROW WHEN (((old.terminal_state <> 'active'::text) AND (new.terminal_state = 'active'::text))) EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_check AFTER UPDATE OF endpoint ON paperboat.preview_leases FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_check_insert AFTER INSERT ON paperboat.preview_leases REFERENCING NEW TABLE AS inserted_previews FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_inserted_preview_443_names();
CREATE TRIGGER shared_443_lock BEFORE INSERT OR UPDATE OF endpoint ON paperboat.preview_leases FOR EACH STATEMENT EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER carry_lease_session_id BEFORE INSERT OR UPDATE ON paperboat.runtime_carrier_attachments FOR EACH ROW EXECUTE FUNCTION paperboat.carry_lease_session_id();
CREATE TRIGGER runtime_carrier_attachments_endpoint_changed AFTER UPDATE OF admission ON paperboat.runtime_carrier_attachments FOR EACH ROW WHEN (((old.admission - 'expires_at'::text) IS DISTINCT FROM (new.admission - 'expires_at'::text))) EXECUTE FUNCTION paperboat.endpoint_carrier_changed();
CREATE TRIGGER runtime_carrier_attachments_notify AFTER INSERT OR DELETE ON paperboat.runtime_carrier_attachments FOR EACH ROW EXECUTE FUNCTION paperboat.notify_carrier_route();
CREATE TRIGGER runtime_carrier_attachments_notify_update AFTER UPDATE ON paperboat.runtime_carrier_attachments FOR EACH ROW WHEN (((old.ready, old.expires_at, old.drain_until, old.session_id, old.generation, old.edge_process_epoch, old.admission) IS DISTINCT FROM (new.ready, new.expires_at, new.drain_until, new.session_id, new.generation, new.edge_process_epoch, new.admission))) EXECUTE FUNCTION paperboat.notify_carrier_route();
CREATE TRIGGER runtime_carrier_attachments_private_routes_insert AFTER INSERT ON paperboat.runtime_carrier_attachments REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_private_routes_carriers();
CREATE TRIGGER runtime_carrier_attachments_private_routes_update AFTER UPDATE ON paperboat.runtime_carrier_attachments REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_private_routes_carriers();
CREATE TRIGGER tunnel_address_hold_region_label BEFORE INSERT ON paperboat.tunnel_address_holds FOR EACH ROW WHEN ((new.kind = 'incoming'::text)) EXECUTE FUNCTION paperboat.refuse_region_label_v1();
CREATE TRIGGER tunnel_certificate_issuance_lock_target_guard_v1 BEFORE INSERT OR UPDATE ON paperboat.tunnel_certificate_issuance_locks FOR EACH ROW EXECUTE FUNCTION paperboat.tunnel_certificate_issuance_lock_target_guard_v1();
CREATE TRIGGER tunnel_certificate_target_guard_v1 BEFORE INSERT OR UPDATE ON paperboat.tunnel_certificate_records FOR EACH ROW EXECUTE FUNCTION paperboat.tunnel_certificate_target_guard_v1();
CREATE TRIGGER tunnel_certificate_user_account_fill_v1 BEFORE INSERT OR UPDATE ON paperboat.tunnel_certificate_records FOR EACH ROW EXECUTE FUNCTION paperboat.tunnel_certificate_user_account_fill_v1();
CREATE TRIGGER tunnel_config_generations_immutable BEFORE UPDATE ON paperboat.tunnel_config_generations FOR EACH ROW EXECUTE FUNCTION paperboat.reject_tunnel_config_identity_mutation();
CREATE TRIGGER tunnel_config_generations_publish_insert AFTER INSERT ON paperboat.tunnel_config_generations FOR EACH ROW EXECUTE FUNCTION paperboat.publish_tunnel_config();
CREATE TRIGGER tunnel_config_generations_publish_update AFTER UPDATE OF activation_state ON paperboat.tunnel_config_generations FOR EACH ROW WHEN ((old.activation_state IS DISTINCT FROM new.activation_state)) EXECUTE FUNCTION paperboat.publish_tunnel_config();
CREATE TRIGGER refuse_private_domain BEFORE INSERT OR UPDATE OF workspace_domain_id ON paperboat.tunnel_domains FOR EACH ROW EXECUTE FUNCTION paperboat.refuse_private_domain_binding();
CREATE TRIGGER shared_443_active_again_1_lock AFTER UPDATE ON paperboat.tunnel_domains FOR EACH ROW WHEN (((old.deleted_at IS NOT NULL) AND (new.deleted_at IS NULL))) EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER shared_443_active_again_2_check AFTER UPDATE ON paperboat.tunnel_domains FOR EACH ROW WHEN (((old.deleted_at IS NOT NULL) AND (new.deleted_at IS NULL))) EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_check AFTER INSERT OR UPDATE OF hostname, route_id ON paperboat.tunnel_domains FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_lock BEFORE INSERT OR UPDATE OF hostname, route_id ON paperboat.tunnel_domains FOR EACH STATEMENT EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER tunnel_domain_ends_preview_handover AFTER UPDATE OF deleted_at ON paperboat.tunnel_domains FOR EACH ROW WHEN (((old.deleted_at IS NULL) AND (new.deleted_at IS NOT NULL))) EXECUTE FUNCTION paperboat.end_preview_handover();
CREATE TRIGGER tunnel_domain_region_name BEFORE INSERT ON paperboat.tunnel_domains FOR EACH ROW WHEN ((new.deleted_at IS NULL)) EXECUTE FUNCTION paperboat.refuse_region_domain_name_v1();
CREATE TRIGGER tunnel_domains_global_hostname_claim_v1 BEFORE INSERT OR UPDATE OF hostname, account_id, deleted_at, quarantine_until ON paperboat.tunnel_domains FOR EACH ROW EXECUTE FUNCTION paperboat.enforce_preview_tunnel_domain_hostname_claim_v1();
CREATE TRIGGER tunnel_lease_owner_immutable BEFORE UPDATE OF tunnel_id, owner_machine_id, owner_session_id, owner_session_kind ON paperboat.tunnel_leases FOR EACH ROW WHEN (((old.tunnel_id, old.owner_machine_id, old.owner_session_id, old.owner_session_kind) IS DISTINCT FROM (new.tunnel_id, new.owner_machine_id, new.owner_session_id, new.owner_session_kind))) EXECUTE FUNCTION paperboat.tunnel_lease_owner_immutable();
CREATE TRIGGER tunnel_leases_notify_carriers AFTER UPDATE OF end_reason ON paperboat.tunnel_leases FOR EACH ROW WHEN ((old.end_reason IS DISTINCT FROM new.end_reason)) EXECUTE FUNCTION paperboat.notify_team_tunnel_carriers();
CREATE TRIGGER tunnel_leases_publish_insert AFTER INSERT ON paperboat.tunnel_leases FOR EACH ROW EXECUTE FUNCTION paperboat.publish_leased_tunnel();
CREATE TRIGGER lazy_tunnel_route_target BEFORE INSERT OR UPDATE OF tunnel_id, origin_scheme, origin_address ON paperboat.tunnel_routes FOR EACH ROW EXECUTE FUNCTION paperboat.lazy_tunnel_route_target();
CREATE TRIGGER peer_policy_inspected AFTER INSERT OR DELETE ON paperboat.tunnel_routes FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_inspected();
CREATE TRIGGER peer_policy_inspected_update AFTER UPDATE ON paperboat.tunnel_routes FOR EACH ROW WHEN (((old.generation, old.desired_state, old.deleted_at) IS DISTINCT FROM (new.generation, new.desired_state, new.deleted_at))) EXECUTE FUNCTION paperboat.publish_peer_policy_inspected();
CREATE TRIGGER peer_policy_tunnel_route_service AFTER UPDATE ON paperboat.tunnel_routes FOR EACH ROW WHEN (((old.desired_state, old.deleted_at, old.generation, old.protocol, old.origin_address) IS DISTINCT FROM (new.desired_state, new.deleted_at, new.generation, new.protocol, new.origin_address))) EXECUTE FUNCTION paperboat.publish_peer_policy_tunnel();
CREATE TRIGGER shared_443_active_again_1_lock AFTER UPDATE ON paperboat.tunnel_routes FOR EACH ROW WHEN (((old.desired_state = 'deleted'::text) AND (new.desired_state <> 'deleted'::text))) EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER shared_443_active_again_2_check AFTER UPDATE ON paperboat.tunnel_routes FOR EACH ROW WHEN (((old.desired_state = 'deleted'::text) AND (new.desired_state <> 'deleted'::text))) EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_check AFTER UPDATE OF protocol, match_hostname, wildcard_suffix, match_type, tunnel_id ON paperboat.tunnel_routes FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_check_insert AFTER INSERT ON paperboat.tunnel_routes REFERENCING NEW TABLE AS inserted_routes FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_inserted_route_443_names();
CREATE TRIGGER shared_443_lock BEFORE INSERT OR UPDATE OF protocol, match_hostname, wildcard_suffix, match_type, tunnel_id ON paperboat.tunnel_routes FOR EACH STATEMENT EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER tunnel_public_listener_capacity_guard BEFORE INSERT OR UPDATE ON paperboat.tunnel_routes FOR EACH ROW EXECUTE FUNCTION paperboat.tunnel_public_listener_capacity_guard_v1();
CREATE TRIGGER tunnel_public_port_claim AFTER INSERT OR DELETE OR UPDATE OF tunnel_id, protocol, public_tcp_port, desired_state ON paperboat.tunnel_routes FOR EACH ROW EXECUTE FUNCTION paperboat.tunnel_public_port_claim_v1();
CREATE TRIGGER tunnel_route_insert_ends_preview_handover AFTER INSERT ON paperboat.tunnel_routes FOR EACH ROW EXECUTE FUNCTION paperboat.end_preview_handover();
CREATE TRIGGER tunnel_route_update_ends_preview_handover AFTER UPDATE ON paperboat.tunnel_routes FOR EACH ROW WHEN (((old.generation, old.desired_state, old.deleted_at) IS DISTINCT FROM (new.generation, new.desired_state, new.deleted_at))) EXECUTE FUNCTION paperboat.end_preview_handover();
CREATE TRIGGER tunnel_routes_private_routes AFTER UPDATE OF desired_state, deleted_at, generation, match_hostname ON paperboat.tunnel_routes FOR EACH ROW WHEN (((old.desired_state, old.deleted_at, old.generation, old.match_hostname) IS DISTINCT FROM (new.desired_state, new.deleted_at, new.generation, new.match_hostname))) EXECUTE FUNCTION paperboat.publish_private_routes_tunnel();
CREATE TRIGGER peer_policy_inspected AFTER DELETE ON paperboat.tunnels FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_inspected();
CREATE TRIGGER peer_policy_inspected_update AFTER UPDATE ON paperboat.tunnels FOR EACH ROW WHEN (((old.generation, old.desired_state, old.deleted_at, old.expires_at, old.account_id, old.created_by_host_id) IS DISTINCT FROM (new.generation, new.desired_state, new.deleted_at, new.expires_at, new.account_id, new.created_by_host_id))) EXECUTE FUNCTION paperboat.publish_peer_policy_inspected();
CREATE TRIGGER peer_policy_tunnel_service AFTER UPDATE ON paperboat.tunnels FOR EACH ROW WHEN (((old.desired_state, old.access_mode, old.expires_at, old.deleted_at, old.created_by_host_id) IS DISTINCT FROM (new.desired_state, new.access_mode, new.expires_at, new.deleted_at, new.created_by_host_id))) EXECUTE FUNCTION paperboat.publish_peer_policy_tunnel();
CREATE TRIGGER shared_443_check AFTER UPDATE OF stable_endpoint ON paperboat.tunnels FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_lock BEFORE INSERT OR UPDATE OF stable_endpoint ON paperboat.tunnels FOR EACH STATEMENT EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER tunnel_access_generation BEFORE UPDATE ON paperboat.tunnels FOR EACH ROW EXECUTE FUNCTION paperboat.advance_tunnel_access_generation();
CREATE TRIGGER tunnel_ends_preview_handover AFTER UPDATE OF access_mode, desired_state, stable_endpoint, expires_at ON paperboat.tunnels FOR EACH ROW WHEN (((old.access_mode, old.desired_state, old.stable_endpoint, old.expires_at) IS DISTINCT FROM (new.access_mode, new.desired_state, new.stable_endpoint, new.expires_at))) EXECUTE FUNCTION paperboat.end_preview_handover();
CREATE TRIGGER tunnel_hostname_reservation BEFORE INSERT ON paperboat.tunnels FOR EACH ROW EXECUTE FUNCTION paperboat.reserve_managed_hostname();
CREATE TRIGGER tunnel_stays_deleted BEFORE UPDATE OF desired_state ON paperboat.tunnels FOR EACH ROW WHEN (((old.desired_state = 'deleted'::text) AND (new.desired_state <> 'deleted'::text))) EXECUTE FUNCTION paperboat.tunnel_stays_deleted();
CREATE TRIGGER tunnel_workspace_immutable BEFORE UPDATE OF owner_team_id ON paperboat.tunnels FOR EACH ROW EXECUTE FUNCTION paperboat.publisher_workspace_immutable();
CREATE TRIGGER tunnels_access_keys_delete AFTER DELETE ON paperboat.tunnels FOR EACH ROW EXECUTE FUNCTION paperboat.delete_access_keys('tunnel');
CREATE TRIGGER tunnels_access_keys_end AFTER UPDATE OF deleted_at ON paperboat.tunnels FOR EACH ROW WHEN (((old.deleted_at IS NULL) AND (new.deleted_at IS NOT NULL))) EXECUTE FUNCTION paperboat.delete_access_keys('tunnel');
CREATE TRIGGER tunnels_notify_carriers AFTER UPDATE OF deleted_at, desired_state ON paperboat.tunnels FOR EACH ROW WHEN (((new.owner_team_id IS NOT NULL) AND ((old.deleted_at, old.desired_state) IS DISTINCT FROM (new.deleted_at, new.desired_state)))) EXECUTE FUNCTION paperboat.notify_team_tunnel_carriers();
CREATE TRIGGER tunnels_private_routes AFTER UPDATE OF desired_state, access_mode, expires_at, deleted_at ON paperboat.tunnels FOR EACH ROW WHEN (((old.desired_state, old.access_mode, old.expires_at, old.deleted_at) IS DISTINCT FROM (new.desired_state, new.access_mode, new.expires_at, new.deleted_at))) EXECUTE FUNCTION paperboat.publish_private_routes_account();
CREATE TRIGGER tunnels_publish_lease_health AFTER UPDATE OF summary_code ON paperboat.tunnels FOR EACH ROW WHEN ((old.summary_code IS DISTINCT FROM new.summary_code)) EXECUTE FUNCTION paperboat.publish_leased_tunnel_health();
CREATE TRIGGER tunnels_publish_update AFTER UPDATE OF desired_state, access_mode, expires_at, deleted_at ON paperboat.tunnels FOR EACH ROW WHEN (((old.desired_state IS DISTINCT FROM new.desired_state) OR (old.access_mode IS DISTINCT FROM new.access_mode) OR (old.expires_at IS DISTINCT FROM new.expires_at) OR (old.deleted_at IS DISTINCT FROM new.deleted_at))) EXECUTE FUNCTION paperboat.publish_tunnel_state();
CREATE TRIGGER tunnels_release_names AFTER UPDATE OF deleted_at ON paperboat.tunnels FOR EACH ROW WHEN (((old.deleted_at IS NULL) AND (new.deleted_at IS NOT NULL))) EXECUTE FUNCTION paperboat.release_ended_tunnel_names();
CREATE TRIGGER tunnels_release_names_delete AFTER DELETE ON paperboat.tunnels FOR EACH ROW EXECUTE FUNCTION paperboat.release_ended_tunnel_names();
CREATE TRIGGER tunnels_release_names_expired AFTER UPDATE OF summary_code ON paperboat.tunnels FOR EACH ROW WHEN (((old.summary_code <> 'expired'::text) AND (new.summary_code = 'expired'::text))) EXECUTE FUNCTION paperboat.release_ended_tunnel_names();
CREATE TRIGGER tunnels_viewer_policy_delete AFTER DELETE ON paperboat.tunnels FOR EACH ROW EXECUTE FUNCTION paperboat.delete_tunnel_viewer_policy();
CREATE TRIGGER bindings_follow_state AFTER UPDATE OF ownership_state ON paperboat.workspace_domains FOR EACH ROW WHEN ((old.ownership_state IS DISTINCT FROM new.ownership_state)) EXECUTE FUNCTION paperboat.workspace_domain_bindings_follow_state();
CREATE TRIGGER bindings_withdraw BEFORE DELETE ON paperboat.workspace_domains FOR EACH ROW EXECUTE FUNCTION paperboat.workspace_domain_bindings_withdraw();
CREATE TRIGGER publish_private_domain_change AFTER UPDATE ON paperboat.workspace_domains FOR EACH ROW WHEN (((new.purpose = 'private'::text) AND ((old.verified_at, old.private_ready, old.is_default) IS DISTINCT FROM (new.verified_at, new.private_ready, new.is_default)))) EXECUTE FUNCTION paperboat.publish_private_domain();
CREATE TRIGGER publish_private_domain_removal AFTER DELETE ON paperboat.workspace_domains FOR EACH ROW WHEN (((old.purpose = 'private'::text) AND (old.verified_at IS NOT NULL))) EXECUTE FUNCTION paperboat.publish_private_domain();
CREATE TRIGGER refuse_purpose_change BEFORE UPDATE OF purpose ON paperboat.workspace_domains FOR EACH ROW WHEN ((old.purpose IS DISTINCT FROM new.purpose)) EXECUTE FUNCTION paperboat.refuse_domain_purpose_change();

-- +goose StatementEnd
