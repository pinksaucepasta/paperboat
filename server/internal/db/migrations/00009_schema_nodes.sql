-- Edges, relays and regions.

-- +goose Up
-- +goose StatementBegin

SET LOCAL check_function_bodies = false; -- a function may name tables and functions that come later

-- Tables

CREATE TABLE paperboat.control_connector_generations (
    environment_id text NOT NULL,
    machine_id text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    edge_pool text NOT NULL,
    edge_node_id text,
    state text DEFAULT 'pending'::text NOT NULL,
    admission_jti_hash bytea,
    admission_operation_key text,
    admission_request_hash bytea,
    admission_credential_ciphertext bytea,
    expires_at timestamp with time zone,
    revoked_at timestamp with time zone,
    version bigint DEFAULT 1 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    connector_id text DEFAULT 'runtime'::text NOT NULL,
    CONSTRAINT control_connector_generations_generation_check CHECK ((generation > 0)),
    CONSTRAINT control_connector_generations_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'admitted'::text, 'draining'::text, 'revoked'::text, 'replaced'::text]))),
    CONSTRAINT control_connector_generations_pkey PRIMARY KEY (environment_id, connector_id)
);
CREATE UNIQUE INDEX control_connector_admission_jti ON paperboat.control_connector_generations USING btree (admission_jti_hash) WHERE (admission_jti_hash IS NOT NULL);

CREATE TABLE paperboat.control_server_node_acme_cache (
    key text NOT NULL,
    sealed bytea NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_server_node_acme_cache_key_check CHECK ((octet_length(key) BETWEEN 1 AND 512)),
    CONSTRAINT control_server_node_acme_cache_sealed_check CHECK ((octet_length(sealed) <= 262144)),
    CONSTRAINT control_server_node_acme_cache_pkey PRIMARY KEY (key)
);

CREATE TABLE paperboat.control_server_nodes (
    id text NOT NULL,
    region text NOT NULL,
    state text DEFAULT 'active'::text NOT NULL,
    endpoint_host text,
    tls_spki_sha256 bytea,
    enrolled_by text,
    version text NOT NULL,
    commit text NOT NULL,
    started_at timestamp with time zone NOT NULL,
    last_seen_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    public_address text,
    maintenance text DEFAULT ''::text NOT NULL,
    CONSTRAINT control_server_nodes_commit_check CHECK ((octet_length(commit) BETWEEN 1 AND 64)),
    CONSTRAINT control_server_nodes_endpoint_host_check CHECK ((octet_length(endpoint_host) BETWEEN 1 AND 253)),
    CONSTRAINT control_server_nodes_id_check CHECK ((octet_length(id) BETWEEN 1 AND 128)),
    CONSTRAINT control_server_nodes_public_address_check CHECK ((octet_length(public_address) BETWEEN 1 AND 64)),
    CONSTRAINT control_server_nodes_region_check CHECK ((region ~ '^[a-z][a-z0-9-]{0,23}$'::text)),
    CONSTRAINT control_server_nodes_state_check CHECK ((state = ANY (ARRAY['registered'::text, 'active'::text, 'draining'::text, 'removed'::text]))),
    CONSTRAINT control_server_nodes_tls_spki_sha256_check CHECK ((octet_length(tls_spki_sha256) = 32)),
    CONSTRAINT control_server_nodes_version_check CHECK ((octet_length(version) BETWEEN 1 AND 64)),
    CONSTRAINT control_server_nodes_pkey PRIMARY KEY (id)
);
CREATE INDEX control_server_nodes_region ON paperboat.control_server_nodes USING btree (region, last_seen_at);

CREATE TABLE paperboat.control_tunnel_nodes (
    id text NOT NULL,
    edge_pool text NOT NULL,
    protocol_version text NOT NULL,
    process_epoch text NOT NULL,
    endpoint_host text,
    endpoint_tcp_port integer,
    endpoint_quic_port integer,
    state text DEFAULT 'registered'::text NOT NULL,
    ready boolean DEFAULT false NOT NULL,
    capacity jsonb DEFAULT '{}'::jsonb NOT NULL,
    observation jsonb DEFAULT '{}'::jsonb NOT NULL,
    last_heartbeat_at timestamp with time zone,
    drain_deadline timestamp with time zone,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    carrier_endpoint_host text,
    carrier_endpoint_tcp_port integer,
    carrier_endpoint_quic_port integer,
    carrier_server_spki_sha256 text,
    carrier_server_certificate_chain_pem text,
    node_generation bigint DEFAULT 1 NOT NULL,
    region text,
    failure_domain text,
    roles text[] DEFAULT ARRAY[]::text[] NOT NULL,
    transports text[] DEFAULT ARRAY[]::text[] NOT NULL,
    capacity_used bigint DEFAULT 0 NOT NULL,
    capacity_observed_at timestamp with time zone,
    registry_expires_at timestamp with time zone,
    allowed_account_ids text[],
    peer_relay_wireguard_public_key bytea,
    peer_relay_disco_public_key bytea,
    peer_relay_virtual_address inet,
    public_ingress_ipv4 inet,
    public_ingress_ipv6 inet,
    public_ingress_verified_at timestamp with time zone,
    tls_spki_sha256 bytea,
    endpoints_epoch text,
    tunnel_endpoints_epoch text,
    tunnel_snapshot_at timestamp with time zone,
    public_https_port integer,
    operator_revision bigint DEFAULT 1 NOT NULL,
    capability_version integer,
    carriers_reported_at timestamp with time zone DEFAULT now() NOT NULL,
    public_ingress_failed_at timestamp with time zone,
    CONSTRAINT control_tunnel_nodes_capacity_used_check CHECK ((capacity_used >= 0)),
    CONSTRAINT control_tunnel_nodes_carrier_endpoint_check CHECK ((((carrier_endpoint_host IS NULL) AND (carrier_endpoint_tcp_port IS NULL) AND (carrier_endpoint_quic_port IS NULL)) OR ((length(TRIM(BOTH FROM carrier_endpoint_host)) >= 1) AND (length(TRIM(BOTH FROM carrier_endpoint_host)) <= 253) AND (carrier_endpoint_tcp_port BETWEEN 1 AND 65535) AND (carrier_endpoint_quic_port BETWEEN 1 AND 65535) AND (carrier_endpoint_tcp_port <> carrier_endpoint_quic_port)))),
    CONSTRAINT control_tunnel_nodes_carrier_server_certificate_chain_pem_check CHECK (((carrier_server_certificate_chain_pem IS NULL) OR (octet_length(carrier_server_certificate_chain_pem) BETWEEN 1 AND 65536))),
    CONSTRAINT control_tunnel_nodes_carrier_server_spki_sha256_check CHECK (((carrier_server_spki_sha256 IS NULL) OR (carrier_server_spki_sha256 ~ '^sha256:[0-9a-f]{64}$'::text))),
    CONSTRAINT control_tunnel_nodes_endpoint_check CHECK ((((endpoint_host IS NULL) AND (endpoint_tcp_port IS NULL) AND (endpoint_quic_port IS NULL)) OR ((length(TRIM(BOTH FROM endpoint_host)) >= 1) AND (length(TRIM(BOTH FROM endpoint_host)) <= 253) AND (endpoint_tcp_port BETWEEN 1 AND 65535) AND (endpoint_quic_port BETWEEN 1 AND 65535)))),
    CONSTRAINT control_tunnel_nodes_node_generation_check CHECK ((node_generation > 0)),
    CONSTRAINT control_tunnel_nodes_peer_relay_identity_check CHECK ((((peer_relay_wireguard_public_key IS NULL) AND (peer_relay_disco_public_key IS NULL) AND (peer_relay_virtual_address IS NULL)) OR ((octet_length(peer_relay_wireguard_public_key) = 32) AND (octet_length(peer_relay_disco_public_key) = 32) AND (family(peer_relay_virtual_address) = 6) AND (peer_relay_virtual_address << 'fd7a:115c:a1e0::/48'::inet) AND (roles @> ARRAY['relay'::text, 'peer_relay'::text]) AND (transports @> ARRAY['derp_quic'::text, 'peer_relay_udp'::text])))),
    CONSTRAINT control_tunnel_nodes_public_address_family CHECK ((((public_ingress_ipv4 IS NULL) OR (family(public_ingress_ipv4) = 4)) AND ((public_ingress_ipv6 IS NULL) OR (family(public_ingress_ipv6) = 6)))),
    CONSTRAINT control_tunnel_nodes_public_https_port_check CHECK (((public_https_port IS NULL) OR (public_https_port BETWEEN 1 AND 65535))),
    CONSTRAINT control_tunnel_nodes_regional_registry_check CHECK ((((region IS NULL) AND (failure_domain IS NULL) AND (cardinality(roles) = 0) AND (cardinality(transports) = 0) AND (registry_expires_at IS NULL)) OR ((length(region) >= 1) AND (length(region) <= 63) AND (length(failure_domain) BETWEEN 1 AND 128) AND (cardinality(roles) BETWEEN 1 AND 2) AND (roles <@ ARRAY['edge'::text, 'relay'::text, 'peer_relay'::text]) AND (cardinality(transports) BETWEEN 1 AND 4) AND (transports <@ ARRAY['http3'::text, 'http2'::text, 'derp_quic'::text, 'derp_wss'::text, 'peer_relay_udp'::text]) AND (capacity_observed_at IS NOT NULL) AND (registry_expires_at IS NOT NULL)))),
    CONSTRAINT control_tunnel_nodes_state_check CHECK ((state = ANY (ARRAY['registered'::text, 'ready'::text, 'draining'::text, 'offline'::text, 'retired'::text]))),
    CONSTRAINT control_tunnel_nodes_tls_spki_sha256_check CHECK (((tls_spki_sha256 IS NULL) OR (octet_length(tls_spki_sha256) = 32))),
    CONSTRAINT control_tunnel_nodes_id_process_epoch_key UNIQUE (id, process_epoch)
)
WITH (fillfactor='50', autovacuum_analyze_threshold='5000', autovacuum_analyze_scale_factor='1', autovacuum_vacuum_threshold='2000');
ALTER TABLE paperboat.control_tunnel_nodes
    ADD CONSTRAINT control_tunnel_nodes_pkey PRIMARY KEY (id);
CREATE INDEX control_tunnel_nodes_assignment ON paperboat.control_tunnel_nodes USING btree (edge_pool, state, ready);
CREATE UNIQUE INDEX control_tunnel_nodes_peer_relay_disco_key ON paperboat.control_tunnel_nodes USING btree (peer_relay_disco_public_key) WHERE (peer_relay_disco_public_key IS NOT NULL);
CREATE UNIQUE INDEX control_tunnel_nodes_peer_relay_virtual_address ON paperboat.control_tunnel_nodes USING btree (peer_relay_virtual_address) WHERE (peer_relay_virtual_address IS NOT NULL);
CREATE UNIQUE INDEX control_tunnel_nodes_peer_relay_wireguard_key ON paperboat.control_tunnel_nodes USING btree (peer_relay_wireguard_public_key) WHERE (peer_relay_wireguard_public_key IS NOT NULL);
CREATE INDEX control_tunnel_nodes_ready_region ON paperboat.control_tunnel_nodes USING btree (state, ready, region);

CREATE TABLE paperboat.edge_dns_provider_budgets (
    zone_id text NOT NULL,
    tokens double precision NOT NULL,
    refilled_at timestamp with time zone NOT NULL,
    blocked_until timestamp with time zone NOT NULL,
    CONSTRAINT edge_dns_provider_budgets_tokens_check CHECK ((tokens >= (0)::double precision)),
    CONSTRAINT edge_dns_provider_budgets_pkey PRIMARY KEY (zone_id)
);

CREATE TABLE paperboat.edge_dns_publications (
    hostname text NOT NULL,
    owner_id text NOT NULL,
    resource_generation bigint NOT NULL,
    readiness_version text NOT NULL,
    observed_at timestamp with time zone NOT NULL,
    valid_until timestamp with time zone,
    publication_generation bigint NOT NULL,
    desired_addresses jsonb DEFAULT '[]'::jsonb NOT NULL,
    provider_records jsonb DEFAULT '[]'::jsonb NOT NULL,
    state text NOT NULL,
    failure_code text,
    created_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone NOT NULL,
    verified_at timestamp with time zone,
    CONSTRAINT edge_dns_publications_desired_addresses_check CHECK ((jsonb_typeof(desired_addresses) = 'array'::text)),
    CONSTRAINT edge_dns_publications_provider_records_check CHECK ((jsonb_typeof(provider_records) = 'array'::text)),
    CONSTRAINT edge_dns_publications_publication_generation_check CHECK ((publication_generation > 0)),
    CONSTRAINT edge_dns_publications_resource_generation_check CHECK ((resource_generation > 0)),
    CONSTRAINT edge_dns_publications_state_check CHECK ((state = ANY (ARRAY['desired'::text, 'submitted'::text, 'verified'::text, 'failed'::text]))),
    CONSTRAINT edge_dns_publications_pkey PRIMARY KEY (hostname)
);
CREATE INDEX edge_dns_publications_owner_idx ON paperboat.edge_dns_publications USING btree (owner_id, hostname);
CREATE INDEX edge_dns_publications_withdrawn ON paperboat.edge_dns_publications USING btree (updated_at) WHERE ((state = 'verified'::text) AND (desired_addresses = '[]'::jsonb) AND (provider_records = '[]'::jsonb));

CREATE TABLE paperboat.edge_refusals (
    hostname text NOT NULL,
    edge_node_id text NOT NULL,
    hour timestamp with time zone NOT NULL,
    refused bigint NOT NULL,
    CONSTRAINT edge_refusals_hostname_check CHECK ((char_length(hostname) BETWEEN 1 AND 253)),
    CONSTRAINT edge_refusals_refused_check CHECK ((refused > 0)),
    CONSTRAINT edge_refusals_pkey PRIMARY KEY (hostname, edge_node_id, hour)
);
CREATE INDEX edge_refusals_hour ON paperboat.edge_refusals USING btree (hour);

CREATE TABLE paperboat.machine_edge_placements (
    machine_id text NOT NULL,
    account_id text NOT NULL,
    installation_generation bigint NOT NULL,
    worker_generation bigint NOT NULL,
    primary_node_id text NOT NULL,
    primary_process_epoch text NOT NULL,
    secondary_node_id text,
    secondary_process_epoch text,
    observed_at timestamp with time zone NOT NULL,
    CONSTRAINT machine_edge_placements_check CHECK (((secondary_node_id IS NULL) = (secondary_process_epoch IS NULL))),
    CONSTRAINT machine_edge_placements_check1 CHECK (((secondary_node_id IS NULL) OR (secondary_node_id <> primary_node_id))),
    CONSTRAINT machine_edge_placements_installation_generation_check CHECK ((installation_generation > 0)),
    CONSTRAINT machine_edge_placements_worker_generation_check CHECK ((worker_generation > 0)),
    CONSTRAINT machine_edge_placements_pkey PRIMARY KEY (machine_id)
)
WITH (autovacuum_analyze_threshold='5000', autovacuum_analyze_scale_factor='1', autovacuum_vacuum_threshold='2000');
CREATE INDEX machine_edge_placements_account ON paperboat.machine_edge_placements USING btree (account_id);

CREATE TABLE paperboat.node_capacity (
    node_id text NOT NULL,
    role text NOT NULL,
    process_epoch text NOT NULL,
    version text DEFAULT ''::text NOT NULL,
    cpu_percent real DEFAULT 0 NOT NULL,
    cpu_sustained_percent real DEFAULT 0 NOT NULL,
    rss_bytes bigint DEFAULT 0 NOT NULL,
    connections integer,
    bytes_in_total bigint DEFAULT 0 NOT NULL,
    bytes_out_total bigint DEFAULT 0 NOT NULL,
    reported_at timestamp with time zone NOT NULL,
    CONSTRAINT node_capacity_role_check CHECK ((role = ANY (ARRAY['edge'::text, 'relay'::text, 'server'::text]))),
    CONSTRAINT node_capacity_pkey PRIMARY KEY (node_id)
);

CREATE TABLE paperboat.node_capacity_daily (
    node_id text NOT NULL,
    day date NOT NULL,
    bytes_in bigint DEFAULT 0 NOT NULL,
    bytes_out bigint DEFAULT 0 NOT NULL,
    cpu_max real DEFAULT 0 NOT NULL,
    rss_max bigint DEFAULT 0 NOT NULL,
    connections_max integer DEFAULT 0 NOT NULL,
    CONSTRAINT node_capacity_daily_pkey PRIMARY KEY (node_id, day)
);
CREATE INDEX node_capacity_daily_day ON paperboat.node_capacity_daily USING btree (day);

CREATE TABLE paperboat.node_load_out (
    node_id text NOT NULL,
    out_for_load boolean NOT NULL,
    changed_at timestamp with time zone DEFAULT now() NOT NULL,
    over_threshold boolean DEFAULT false NOT NULL,
    CONSTRAINT node_load_out_pkey PRIMARY KEY (node_id)
);

CREATE TABLE paperboat.operator_regions (
    id text NOT NULL,
    display_name text NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT operator_regions_display_name_check CHECK ((length(TRIM(BOTH FROM display_name)) BETWEEN 1 AND 80)),
    CONSTRAINT operator_regions_id_check CHECK ((id ~ '^[a-z][a-z0-9_-]{0,62}$'::text)),
    CONSTRAINT operator_regions_revision_check CHECK ((revision > 0)),
    CONSTRAINT operator_regions_pkey PRIMARY KEY (id)
);

CREATE TABLE paperboat.selfhost_installations (
    id text NOT NULL,
    node_id text NOT NULL,
    installation_public_key bytea NOT NULL,
    runtime_hash bytea NOT NULL,
    runtime_ciphertext bytea NOT NULL,
    name text NOT NULL,
    capability text NOT NULL,
    state text DEFAULT 'active'::text NOT NULL,
    expires_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    claim_id text NOT NULL,
    claim_complete boolean DEFAULT false NOT NULL,
    endpoint_addresses text[],
    server_id text,
    CONSTRAINT selfhost_installations_capability_check CHECK ((capability = ANY (ARRAY['relay'::text, 'tunnel'::text]))),
    CONSTRAINT selfhost_installations_name_check CHECK ((length(name) BETWEEN 1 AND 80)),
    CONSTRAINT selfhost_installations_operator_public_key_check CHECK ((octet_length(installation_public_key) = 32)),
    CONSTRAINT selfhost_installations_runtime_hash_check CHECK ((octet_length(runtime_hash) = 32)),
    CONSTRAINT selfhost_installations_scope_kind_check CHECK ((scope_kind = ANY (ARRAY['account'::text, 'team'::text, 'global'::text]))),
    CONSTRAINT selfhost_installations_state_check CHECK ((state = ANY (ARRAY['active'::text, 'removed'::text]))),
    CONSTRAINT selfhost_installations_node_id_key UNIQUE (node_id)
);
ALTER TABLE paperboat.selfhost_installations
    ADD CONSTRAINT selfhost_installations_pkey PRIMARY KEY (id);
ALTER TABLE paperboat.selfhost_installations
    ADD CONSTRAINT selfhost_installations_runtime_hash_key UNIQUE (runtime_hash);
ALTER TABLE paperboat.selfhost_installations
    ADD CONSTRAINT selfhost_installations_installation_public_key_capability_key UNIQUE (installation_public_key, capability);
CREATE INDEX selfhost_installations_server ON paperboat.selfhost_installations USING btree (server_id) WHERE (server_id IS NOT NULL);

CREATE TABLE paperboat.selfhost_join_tokens (
    id text NOT NULL,
    token_hash bytea NOT NULL,
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    region text NOT NULL,
    slug text NOT NULL,
    name text NOT NULL,
    created_by text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    installation_public_key bytea,
    server_id text,
    used_at timestamp with time zone,
    failure text DEFAULT ''::text NOT NULL,
    operator_id text,
    ports jsonb DEFAULT '{}'::jsonb NOT NULL,
    CONSTRAINT selfhost_join_tokens_maker CHECK ((((scope_kind = 'global'::text) = (operator_id IS NOT NULL)) AND ((scope_kind = 'global'::text) = (created_by IS NULL)))),
    CONSTRAINT selfhost_join_tokens_scope_kind_check CHECK ((scope_kind = ANY (ARRAY['account'::text, 'team'::text, 'global'::text]))),
    CONSTRAINT selfhost_join_tokens_token_hash_check CHECK ((octet_length(token_hash) = 32)),
    CONSTRAINT selfhost_join_tokens_pkey PRIMARY KEY (id),
    CONSTRAINT selfhost_join_tokens_token_hash_key UNIQUE (token_hash)
);
CREATE INDEX selfhost_join_tokens_scope ON paperboat.selfhost_join_tokens USING btree (scope_kind, scope_id, expires_at);
CREATE INDEX selfhost_join_tokens_server ON paperboat.selfhost_join_tokens USING btree (server_id);
CREATE INDEX selfhost_join_tokens_created_by ON paperboat.selfhost_join_tokens USING btree (created_by);
CREATE INDEX selfhost_join_tokens_operator ON paperboat.selfhost_join_tokens USING btree (operator_id) WHERE (operator_id IS NOT NULL);

CREATE TABLE paperboat.selfhost_pool_policies (
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    capability text NOT NULL,
    mode text NOT NULL,
    installation_ids text[] DEFAULT '{}'::text[] NOT NULL,
    CONSTRAINT managed_edges_no_installations CHECK (((mode <> 'managed-only'::text) OR (cardinality(installation_ids) = 0))),
    CONSTRAINT selfhost_pool_modes CHECK ((((capability = 'relay'::text) AND (scope_kind = 'account'::text) AND (mode = ANY (ARRAY['mixed'::text, 'self-hosted-only'::text, 'managed-only'::text]))) OR ((capability = 'tunnel'::text) AND (mode = ANY (ARRAY['managed-only'::text, 'self-hosted-only'::text]))))),
    CONSTRAINT selfhost_pool_policies_capability_check CHECK ((capability = ANY (ARRAY['relay'::text, 'tunnel'::text]))),
    CONSTRAINT selfhost_pool_policies_installation_ids_check CHECK ((cardinality(installation_ids) <= 256)),
    CONSTRAINT selfhost_pool_policies_scope_kind_check CHECK ((scope_kind = ANY (ARRAY['account'::text, 'team'::text]))),
    CONSTRAINT selfhost_pool_policies_pkey PRIMARY KEY (scope_kind, scope_id, capability)
);

CREATE TABLE paperboat.selfhost_regions (
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    slug text NOT NULL,
    display_name text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT selfhost_regions_display_name_check CHECK (((display_name = btrim(display_name)) AND (char_length(display_name) BETWEEN 1 AND 48))),
    CONSTRAINT selfhost_regions_scope_kind_check CHECK ((scope_kind = ANY (ARRAY['account'::text, 'team'::text]))),
    CONSTRAINT selfhost_regions_slug_check CHECK ((slug ~ '^[a-z][a-z0-9_-]{0,62}$'::text)),
    CONSTRAINT selfhost_regions_pkey PRIMARY KEY (scope_kind, scope_id, slug)
);
CREATE UNIQUE INDEX selfhost_regions_display_name_key ON paperboat.selfhost_regions USING btree (scope_kind, scope_id, lower(display_name));

CREATE TABLE paperboat.selfhost_server_accounts (
    server_id text NOT NULL,
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    runs_tunnels boolean DEFAULT true NOT NULL,
    runs_relay boolean DEFAULT true NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    region text NOT NULL,
    slug text NOT NULL,
    name text DEFAULT ''::text NOT NULL,
    CONSTRAINT selfhost_server_accounts_scope_kind_check CHECK ((scope_kind = ANY (ARRAY['account'::text, 'team'::text]))),
    CONSTRAINT selfhost_server_accounts_pkey PRIMARY KEY (server_id, scope_kind, scope_id)
);
CREATE INDEX selfhost_server_accounts_scope ON paperboat.selfhost_server_accounts USING btree (scope_kind, scope_id);

CREATE TABLE paperboat.selfhost_servers (
    server_id text NOT NULL,
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    slug text NOT NULL,
    name text NOT NULL,
    region text NOT NULL,
    address text NOT NULL,
    runs_tunnels boolean DEFAULT true NOT NULL,
    runs_relay boolean DEFAULT true NOT NULL,
    ports jsonb DEFAULT '{}'::jsonb NOT NULL,
    ports_firewall text DEFAULT ''::text NOT NULL,
    ports_checked_at timestamp with time zone,
    ports_requested_at timestamp with time zone DEFAULT now(),
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    tunnels_last text DEFAULT ''::text NOT NULL,
    relay_last text DEFAULT ''::text NOT NULL,
    CONSTRAINT selfhost_servers_name_check CHECK ((char_length(name) BETWEEN 1 AND 80)),
    CONSTRAINT selfhost_servers_scope_kind_check CHECK ((scope_kind = ANY (ARRAY['account'::text, 'team'::text, 'global'::text]))),
    CONSTRAINT selfhost_servers_slug_check CHECK ((slug ~ '^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$'::text)),
    CONSTRAINT selfhost_servers_pkey PRIMARY KEY (server_id)
);
CREATE INDEX selfhost_servers_scope ON paperboat.selfhost_servers USING btree (scope_kind, scope_id);

CREATE TABLE paperboat.selfhost_share_codes (
    code_hash bytea NOT NULL,
    server_id text NOT NULL,
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    created_by text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT selfhost_share_codes_code_hash_check CHECK ((octet_length(code_hash) = 32)),
    CONSTRAINT selfhost_share_codes_pkey PRIMARY KEY (code_hash)
);
CREATE INDEX selfhost_share_codes_server ON paperboat.selfhost_share_codes USING btree (server_id);
CREATE INDEX selfhost_share_codes_created_by ON paperboat.selfhost_share_codes USING btree (created_by);

CREATE TABLE paperboat.selfhost_update_requests (
    node_id text NOT NULL,
    id text NOT NULL,
    target_version text NOT NULL,
    requested_by text NOT NULL,
    state text NOT NULL,
    detail text DEFAULT ''::text NOT NULL,
    support_reference text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone NOT NULL,
    way_back_hours integer DEFAULT 168 NOT NULL,
    CONSTRAINT selfhost_update_requests_detail_check CHECK ((octet_length(detail) <= 1024)),
    CONSTRAINT selfhost_update_requests_state_check CHECK ((state = ANY (ARRAY['requested'::text, 'downloading'::text, 'verifying'::text, 'swapping'::text, 'checking'::text, 'succeeded'::text, 'rolled_back'::text, 'failed'::text]))),
    CONSTRAINT selfhost_update_requests_support_reference_check CHECK ((length(support_reference) <= 128)),
    CONSTRAINT selfhost_update_requests_target_version_check CHECK ((length(target_version) BETWEEN 1 AND 64)),
    CONSTRAINT selfhost_update_requests_pkey PRIMARY KEY (node_id),
    CONSTRAINT selfhost_update_requests_id_key UNIQUE (id)
);

CREATE TABLE paperboat.serving_edges (
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    processes text NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    CONSTRAINT serving_edges_scope_kind_check CHECK ((scope_kind = ANY (ARRAY['managed'::text, 'account'::text, 'team'::text]))),
    CONSTRAINT serving_edges_pkey PRIMARY KEY (scope_kind, scope_id)
);

CREATE TABLE paperboat.workspace_edge_sets (
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    mode text NOT NULL,
    node_ids text[],
    generation bigint DEFAULT 1 NOT NULL,
    assigned_at timestamp with time zone DEFAULT now() NOT NULL,
    regions text[] DEFAULT '{}'::text[] NOT NULL,
    chosen boolean DEFAULT false NOT NULL,
    CONSTRAINT workspace_edge_sets_generation_check CHECK ((generation > 0)),
    CONSTRAINT workspace_edge_sets_mode_check CHECK ((mode = ANY (ARRAY['managed-only'::text, 'self-hosted-only'::text]))),
    CONSTRAINT workspace_edge_sets_regions_size CHECK ((cardinality(regions) <= 2)),
    CONSTRAINT workspace_edge_sets_scope_id_check CHECK ((length(scope_id) BETWEEN 1 AND 128)),
    CONSTRAINT workspace_edge_sets_scope_kind_check CHECK ((scope_kind = ANY (ARRAY['account'::text, 'team'::text]))),
    CONSTRAINT workspace_edge_sets_pkey PRIMARY KEY (scope_kind, scope_id)
);

CREATE TABLE paperboat.workspace_edge_wakes (
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    queued_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT workspace_edge_wakes_scope_kind_check CHECK ((scope_kind = ANY (ARRAY['account'::text, 'team'::text]))),
    CONSTRAINT workspace_edge_wakes_pkey PRIMARY KEY (scope_kind, scope_id)
);

-- Functions

CREATE FUNCTION paperboat.edge_entry_v1(wanted_node text, wanted_account text, wanted_team text, wanted_entry text) RETURNS text
    LANGUAGE sql STABLE
    AS $$
SELECT CASE WHEN wanted_entry IS NULL THEN ''
 WHEN EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=wanted_node AND i.scope_kind<>'global')
 THEN 'own-'||md5(CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END||':'||coalesce(wanted_team,wanted_account)||':'||wanted_entry) ELSE wanted_entry END
$$;

CREATE FUNCTION paperboat.machine_edge_nodes_v1(wanted_machine text, wanted_account text, wanted_team text) RETURNS TABLE(node_id text)
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN QUERY SELECT r.id FROM (
  SELECT n.id,row_number() OVER (PARTITION BY paperboat.node_region_v1(n.id,CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END,coalesce(wanted_team,wanted_account))
   ORDER BY n.public_ingress_verified_at IS NOT NULL AND n.public_ingress_failed_at IS NULL DESC,hashtextextended(wanted_machine||':'||n.id,0),n.id) AS place
  FROM paperboat.control_tunnel_nodes n
  WHERE n.ready AND n.state='ready' AND n.drain_deadline IS NULL AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
   AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now() AND n.capacity_observed_at>now()-interval '30 seconds'
   AND n.carrier_endpoint_host IS NOT NULL AND n.carrier_endpoint_tcp_port IS NOT NULL AND n.carrier_endpoint_quic_port IS NOT NULL
   AND n.carrier_server_spki_sha256 IS NOT NULL AND n.carrier_server_certificate_chain_pem IS NOT NULL
   -- of Paperboat's own edges only those visitors can reach
   AND (n.public_ingress_verified_at IS NOT NULL AND (n.public_ingress_ipv4 IS NOT NULL OR n.public_ingress_ipv6 IS NOT NULL)
    OR NOT EXISTS(SELECT 1 FROM paperboat.managed_node_authority a WHERE a.node_id=n.id))
   AND paperboat.node_workspace_edge_eligible(n.id,wanted_account,wanted_team)) r
 WHERE r.place<=2;
END $$;

CREATE FUNCTION paperboat.machine_team_carrier_v1(wanted_machine text, wanted_account text, wanted_node text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN EXISTS(SELECT 1 FROM paperboat.machine_tunnel_teams_v1(wanted_machine) t WHERE paperboat.node_serves_runtime_carrier(wanted_node,wanted_account,t.team_id));
END $$;

CREATE FUNCTION paperboat.node_edge_eligible_core(wanted_node text, wanted_account text, wanted_team text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.control_tunnel_nodes n
 LEFT JOIN paperboat.managed_node_authority m ON m.node_id=n.id
 LEFT JOIN paperboat.operator_regions region ON region.id=m.region_id
 WHERE n.id=wanted_node AND (wanted_team IS NULL OR EXISTS(SELECT 1 FROM paperboat.teams t WHERE t.team_id=wanted_team AND t.deleted_at IS NULL AND NOT t.suspended)) AND (
 (paperboat.workspace_edge_mode(wanted_account,wanted_team)='managed-only'
 AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=n.id AND i.scope_kind<>'global')
 AND (m.node_id IS NULL OR(m.retired_at IS NULL AND region.enabled))
 AND(n.allowed_account_ids IS NULL OR wanted_account=ANY(n.allowed_account_ids))) OR
 (paperboat.workspace_edge_mode(wanted_account,wanted_team)='self-hosted-only' AND EXISTS(
 SELECT 1 FROM paperboat.selfhost_installations i JOIN paperboat.selfhost_pool_policies p ON i.id=ANY(p.installation_ids)
 WHERE i.node_id=n.id AND i.capability='tunnel' AND i.state='active' AND i.claim_complete
 AND i.scope_kind<>'global' AND octet_length(n.tls_spki_sha256)=32
 AND p.capability='tunnel' AND p.mode='self-hosted-only'
 AND p.scope_kind=CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END AND p.scope_id=coalesce(wanted_team,wanted_account)
 AND paperboat.selfhost_node_usable_v1(i.id,p.scope_kind,p.scope_id)
 )))));
END
$$;

CREATE FUNCTION paperboat.node_entries_v1(wanted_node text) RETURNS text[]
    LANGUAGE sql STABLE
    AS $$
SELECT CASE WHEN EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=wanted_node AND i.scope_kind<>'global')
 THEN ARRAY(SELECT paperboat.edge_entry_v1(wanted_node,CASE WHEN m.scope_kind='account' THEN m.scope_id END,CASE WHEN m.scope_kind='team' THEN m.scope_id END,
   paperboat.node_region_v1(wanted_node,m.scope_kind,m.scope_id)) FROM paperboat.own_edge_members_v1 m
  WHERE m.node_id=wanted_node AND paperboat.node_region_v1(wanted_node,m.scope_kind,m.scope_id) IS NOT NULL ORDER BY 1)
 ELSE ARRAY(SELECT n.region FROM paperboat.control_tunnel_nodes n WHERE n.id=wanted_node AND n.region<>'') END
$$;

CREATE FUNCTION paperboat.node_load_percent(wanted_node text) RETURNS real
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN c.reported_at IS NULL OR c.reported_at <= now() - interval '2 minutes' THEN NULL
       ELSE c.cpu_sustained_percent::real END
 FROM control_tunnel_nodes n LEFT JOIN node_capacity c ON c.node_id = n.id
 WHERE n.id = wanted_node;
$$;

CREATE FUNCTION paperboat.node_managed_edge_eligible(wanted_node text, wanted_account text, wanted_team text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.control_tunnel_nodes n
 LEFT JOIN paperboat.managed_node_authority m ON m.node_id=n.id
 LEFT JOIN paperboat.operator_regions region ON region.id=m.region_id
 WHERE n.id=wanted_node AND (wanted_team IS NULL OR EXISTS(SELECT 1 FROM paperboat.teams t WHERE t.team_id=wanted_team AND t.deleted_at IS NULL AND NOT t.suspended))
 AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=n.id AND i.scope_kind<>'global')
 AND (m.node_id IS NULL OR(m.retired_at IS NULL AND region.enabled))
 AND(n.allowed_account_ids IS NULL OR wanted_account=ANY(n.allowed_account_ids))));
END
$$;

CREATE FUNCTION paperboat.node_name_v1(wanted_node text, wanted_kind text, wanted_id text) RETURNS text
    LANGUAGE sql STABLE
    AS $$
SELECT coalesce((SELECT u.name FROM paperboat.selfhost_node_scopes u WHERE u.node_id=wanted_node
   AND ((u.scope_kind=wanted_kind AND u.scope_id=wanted_id) OR (wanted_kind='account' AND paperboat.selfhost_scope_visible(u.scope_kind,u.scope_id,wanted_id)))
   ORDER BY (u.scope_kind=wanted_kind AND u.scope_id=wanted_id) DESC,u.scope_kind,u.scope_id LIMIT 1),
  (SELECT i.name FROM paperboat.selfhost_installations i WHERE i.node_id=wanted_node AND i.scope_kind='global'))
$$;

CREATE FUNCTION paperboat.node_pool_eligible(wanted_node text, wanted_account text, wanted_capability text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT CASE WHEN wanted_capability='tunnel' THEN paperboat.node_workspace_edge_eligible(wanted_node,wanted_account,NULL)
 WHEN wanted_capability='relay' THEN paperboat.relay_workspace_eligible_v1(wanted_node,wanted_account,NULL)
  OR EXISTS(SELECT 1 FROM paperboat.team_members m JOIN paperboat.teams t ON t.team_id=m.team_id AND t.deleted_at IS NULL AND NOT t.suspended
   WHERE m.account_id=wanted_account AND m.active AND paperboat.relay_workspace_eligible_v1(wanted_node,wanted_account,m.team_id))
 ELSE false END);
END
$$;

CREATE FUNCTION paperboat.node_region_v1(wanted_node text, wanted_kind text, wanted_id text) RETURNS text
    LANGUAGE plpgsql STABLE COST 10
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT CASE WHEN EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=wanted_node AND i.scope_kind<>'global')
  THEN (SELECT u.region FROM paperboat.selfhost_node_scopes u WHERE u.node_id=wanted_node
   AND ((u.scope_kind=wanted_kind AND u.scope_id=wanted_id) OR (wanted_kind='account' AND paperboat.selfhost_scope_visible(u.scope_kind,u.scope_id,wanted_id)))
   ORDER BY u.uses IS TRUE DESC,(u.scope_kind=wanted_kind AND u.scope_id=wanted_id) DESC,u.scope_kind,u.scope_id LIMIT 1)
  ELSE (SELECT n.region FROM paperboat.control_tunnel_nodes n WHERE n.id=wanted_node) END);
END $$;

CREATE FUNCTION paperboat.node_route_eligible(wanted_node text, wanted_account text, wanted_route text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.tunnel_routes route JOIN paperboat.tunnels t ON t.id=route.tunnel_id JOIN paperboat.control_tunnel_nodes ingress ON ingress.id=wanted_node WHERE route.id=wanted_route AND t.account_id=wanted_account
 AND paperboat.node_workspace_edge_eligible(wanted_node,wanted_account,paperboat.publication_workspace_team('tunnel',t.id))
 AND(paperboat.workspace_edge_mode(wanted_account,paperboat.publication_workspace_team('tunnel',t.id))='managed-only' OR ((wanted_node IN(SELECT node_id FROM paperboat.publication_edge_nodes('tunnel',t.id)) OR paperboat.publication_edge_node_draining_held('tunnel',t.id,wanted_node)) AND (route.protocol NOT IN('http','tls') OR EXISTS(SELECT 1 FROM paperboat.tunnel_domains d WHERE (d.route_id=route.id OR route.protocol='http' AND d.tunnel_id=route.tunnel_id AND d.hostname=COALESCE(route.match_hostname,'*.'||route.wildcard_suffix)) AND d.account_id=wanted_account AND d.deleted_at IS NULL AND paperboat.workspace_domain_verified(d.workspace_domain_id) AND d.conflict_state='clear' AND paperboat.selfhost_publication_hostname_allowed(d.hostname) AND (ingress.public_ingress_ipv4 IS NOT NULL OR ingress.public_ingress_ipv6 IS NOT NULL)))))));
END
$$;

CREATE FUNCTION paperboat.node_scope_eligible(wanted_node text, wanted_account text, wanted_capability text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
 SELECT EXISTS(SELECT 1 FROM paperboat.control_tunnel_nodes n JOIN paperboat.selfhost_installations i ON i.node_id=n.id WHERE n.id=wanted_node AND i.capability=wanted_capability AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32 AND paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,wanted_account));
$$;

CREATE FUNCTION paperboat.node_workspace_edge_candidate(wanted_node text, wanted_account text, wanted_team text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT (wanted_team IS NULL OR EXISTS(SELECT 1 FROM paperboat.team_members member WHERE member.team_id=wanted_team AND member.account_id=wanted_account AND member.active)
  OR EXISTS(SELECT 1 FROM paperboat.user_machines m WHERE m.user_id=wanted_account AND m.owner_team_id=wanted_team AND m.deleted_at IS NULL AND m.revoked_at IS NULL))
 AND paperboat.node_edge_eligible_core(wanted_node,wanted_account,wanted_team));
END
$$;

CREATE FUNCTION paperboat.node_workspace_edge_eligible(wanted_node text, wanted_account text, wanted_team text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT paperboat.node_workspace_edge_candidate(wanted_node,wanted_account,wanted_team)
 AND paperboat.workspace_edge_set_allows(wanted_node,wanted_account,wanted_team));
END
$$;

CREATE FUNCTION paperboat.operator_region_label_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
 wanted text := replace(NEW.id,'_','-');
BEGIN
 IF EXISTS (SELECT 1 FROM paperboat.operator_regions WHERE id=NEW.id) THEN
  RETURN NEW; -- the enrolment's upsert of a region that exists
 END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended('tunnel-region-label',0));
 IF wanted='domains' -- where every custom domain points (workspacedomain.RoutingLabel)
  OR paperboat.tunnel_region_label_reserved_v1(wanted)
  OR EXISTS (SELECT 1 FROM paperboat.managed_hostnames WHERE split_part(hostname,'.',1)=wanted AND resource_kind IN ('tunnel','preview'))
  OR EXISTS (SELECT 1 FROM paperboat.tunnel_address_holds WHERE split_part(hostname,'.',1)=wanted) THEN
  RAISE EXCEPTION 'the region name % is taken by a tunnel or another region', wanted USING ERRCODE='23505',CONSTRAINT='operator_regions_label';
 END IF;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.own_edge_address_v1(wanted_node text) RETURNS text
    LANGUAGE sql STABLE
    AS $$
SELECT coalesce((SELECT coalesce(host(n.public_ingress_ipv4),host(n.public_ingress_ipv6)) FROM paperboat.control_tunnel_nodes n
 JOIN paperboat.selfhost_installations i ON i.node_id=n.id AND i.state='active' AND i.scope_kind<>'global'
 WHERE n.id=wanted_node AND n.public_ingress_verified_at IS NOT NULL LIMIT 1),'')
$$;

CREATE FUNCTION paperboat.own_workspace_label_v1(wanted_kind text, wanted_id text) RETURNS text
    LANGUAGE sql IMMUTABLE
    AS $$
SELECT 'own-'||md5(wanted_kind||':'||wanted_id)
$$;

CREATE FUNCTION paperboat.relay_eligible_subjects_v1(wanted_node text, accounts text[], endpoints text[]) RETURNS TABLE(account_id text, endpoint_id text)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY WITH node AS MATERIALIZED (
  SELECT n.allowed_account_ids, (i.id IS NULL OR (i.scope_kind = 'global' AND i.state = 'active' AND i.claim_complete AND octet_length(n.tls_spki_sha256) = 32))
    AND (ma.node_id IS NULL OR (ma.retired_at IS NULL AND region.enabled)) AS managed
  FROM control_tunnel_nodes n LEFT JOIN selfhost_installations i ON i.node_id = n.id
  LEFT JOIN managed_node_authority ma ON ma.node_id = n.id LEFT JOIN operator_regions region ON region.id = ma.region_id
  WHERE n.id = wanted_node
 ), subject AS MATERIALIZED (
  SELECT x.account, x.endpoint, m.id IS NOT NULL AS machine, coalesce(m.owner_team_id, '') AS team
  FROM unnest(accounts, endpoints) x(account, endpoint) LEFT JOIN user_machines m ON m.id = x.endpoint AND m.user_id = x.account
 ), eligible AS MATERIALIZED (
  SELECT w.account, w.machine, w.team FROM (SELECT DISTINCT s.account, s.machine, s.team FROM subject s) w
  LEFT JOIN selfhost_pool_policies p ON p.scope_kind = 'account' AND p.scope_id = w.account AND p.capability = 'relay'
  WHERE CASE WHEN (w.team <> '' OR coalesce(p.mode, 'mixed') <> 'self-hosted-only') AND EXISTS(SELECT 1 FROM node WHERE node.managed
     AND (node.allowed_account_ids IS NULL OR w.account = ANY(node.allowed_account_ids))) THEN true
    WHEN w.machine THEN relay_workspace_eligible_v1(wanted_node, w.account, nullif(w.team, ''))
    ELSE node_pool_eligible(wanted_node, w.account, 'relay') END
 )
 SELECT s.account, s.endpoint FROM subject s WHERE EXISTS(SELECT 1 FROM eligible e WHERE e.account = s.account AND e.machine = s.machine AND e.team = s.team)
  OR (s.machine AND s.team = '' AND EXISTS(SELECT 1 FROM team_resource_bindings b JOIN teams t ON t.team_id = b.team_id AND t.deleted_at IS NULL AND NOT t.suspended
   JOIN team_members member ON member.team_id = b.team_id AND member.account_id = b.owner_account AND member.active
   WHERE b.resource_kind = 'machine' AND b.resource_id = s.endpoint AND b.active AND b.owner_account = s.account AND team_paid_entitled(b.team_id)
    AND relay_workspace_eligible_v1(wanted_node, s.account, b.team_id)));
END
$$;

CREATE FUNCTION paperboat.relay_team_lost(login_account text, login text, held text[], grace interval) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
  RETURN EXISTS(SELECT 1 FROM unnest(held) h(team_id) LEFT JOIN paperboat.teams t ON t.team_id = h.team_id
     LEFT JOIN paperboat.team_members m ON m.team_id = h.team_id AND m.account_id = login_account AND m.active
    WHERE t.team_id IS NULL OR t.deleted_at IS NOT NULL OR t.suspended OR m.account_id IS NULL
     OR NOT EXISTS(SELECT 1 FROM paperboat.billing_workspaces w WHERE w.team_id = h.team_id AND w.user_id IS NULL
        AND w.period_start <= now() AND paperboat.billing_workspace_paid_until(w) > now() - grace)
      AND NOT paperboat.team_paid_entitled(h.team_id)
     OR t.sso_required AND t.owner_account <> login_account AND NOT m.sso_exempt
      AND (m.sso_verified_at > now() - make_interval(secs => t.sso_session_seconds) - grace) IS NOT TRUE
      AND NOT EXISTS(SELECT 1 FROM paperboat.cli_client_sessions s WHERE s.id = login AND (s.api_token_id IS NOT NULL OR s.recipe_id IS NOT NULL)));
END $$;

CREATE FUNCTION paperboat.relay_workspace_eligible_v1(wanted_node text, wanted_account text, wanted_team text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.control_tunnel_nodes n
 LEFT JOIN paperboat.selfhost_installations i ON i.node_id=n.id
 LEFT JOIN paperboat.managed_node_authority m ON m.node_id=n.id
 LEFT JOIN paperboat.operator_regions r ON r.id=m.region_id
 LEFT JOIN paperboat.selfhost_pool_policies p ON wanted_team IS NULL AND p.scope_kind='account' AND p.scope_id=wanted_account AND p.capability='relay'
 WHERE n.id=wanted_node AND (
 ((i.id IS NULL OR(i.scope_kind='global' AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32)) AND(m.node_id IS NULL OR(m.retired_at IS NULL AND r.enabled)) AND coalesce(p.mode,'mixed')<>'self-hosted-only' AND(n.allowed_account_ids IS NULL OR wanted_account=ANY(n.allowed_account_ids))) OR
 (i.scope_kind<>'global' AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32 AND i.capability='relay' AND coalesce(p.mode,'mixed')<>'managed-only'
  AND paperboat.selfhost_node_usable_v1(i.id,CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END,coalesce(wanted_team,wanted_account))))));
END $$;

CREATE FUNCTION paperboat.selfhost_follow_region_v1(wanted_node text, wanted_kind text, wanted_id text) RETURNS void
    LANGUAGE plpgsql
    AS $$
DECLARE
 here text := paperboat.node_region_v1(wanted_node,wanted_kind,wanted_id);
 served text[];
 gone text;
BEGIN
 SELECT p.installation_ids INTO served FROM paperboat.selfhost_pool_policies p
  WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=wanted_kind AND p.scope_id=wanted_id
   AND EXISTS (SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=wanted_node AND i.id=ANY(p.installation_ids));
 IF served IS NULL OR here IS NULL THEN RETURN; END IF;
 SELECT r.region INTO gone FROM paperboat.workspace_edge_sets s CROSS JOIN LATERAL unnest(s.regions) WITH ORDINALITY AS r(region,place)
  WHERE s.mode='self-hosted-only' AND s.scope_kind=wanted_kind AND s.scope_id=wanted_id AND here<>ALL(s.regions)
   AND NOT EXISTS (SELECT 1 FROM paperboat.selfhost_installations i WHERE i.id=ANY(served) AND i.state='active'
    AND paperboat.selfhost_node_usable_v1(i.id,wanted_kind,wanted_id) AND paperboat.node_region_v1(i.node_id,wanted_kind,wanted_id)=r.region)
  ORDER BY r.place LIMIT 1;
 IF gone IS NOT NULL THEN
  UPDATE paperboat.workspace_edge_sets SET regions=array_replace(regions,gone,here),generation=generation+1 WHERE scope_kind=wanted_kind AND scope_id=wanted_id;
 END IF;
END $$;

CREATE FUNCTION paperboat.selfhost_hand_over_v1(wanted_server text) RETURNS void
    LANGUAGE plpgsql
    AS $$
DECLARE
 old record;
 heir record;
BEGIN
 SELECT * INTO old FROM paperboat.selfhost_servers WHERE server_id=wanted_server FOR UPDATE;
 SELECT * INTO heir FROM paperboat.selfhost_server_accounts WHERE server_id=wanted_server ORDER BY created_at,scope_kind,scope_id LIMIT 1;
 IF FOUND THEN
  UPDATE paperboat.selfhost_servers SET scope_kind=heir.scope_kind,scope_id=heir.scope_id,runs_tunnels=heir.runs_tunnels,runs_relay=heir.runs_relay,region=heir.region,slug=heir.slug,name=heir.name,created_at=heir.created_at
   WHERE server_id=wanted_server;
  UPDATE paperboat.selfhost_installations SET scope_kind=heir.scope_kind,scope_id=heir.scope_id WHERE server_id=wanted_server;
  DELETE FROM paperboat.selfhost_server_accounts WHERE server_id=wanted_server AND scope_kind=heir.scope_kind AND scope_id=heir.scope_id;
 ELSE
  UPDATE paperboat.selfhost_servers SET scope_kind='account',scope_id=server_id,runs_tunnels=false,runs_relay=false WHERE server_id=wanted_server;
  UPDATE paperboat.selfhost_installations SET scope_kind='account',scope_id=server_id WHERE server_id=wanted_server;
 END IF;
 INSERT INTO paperboat.selfhost_server_accounts(server_id,scope_kind,scope_id,runs_tunnels,runs_relay,region,slug,name,created_at)
  VALUES(wanted_server,old.scope_kind,old.scope_id,old.runs_tunnels,old.runs_relay,old.region,old.slug,old.name,old.created_at);
END $$;

CREATE FUNCTION paperboat.selfhost_leave_all_v1(wanted_kind text, wanted_id text) RETURNS void
    LANGUAGE plpgsql
    AS $$
DECLARE
 share record;
 role text;
BEGIN
 FOR share IN DELETE FROM paperboat.selfhost_server_accounts WHERE scope_kind=wanted_kind AND scope_id=wanted_id RETURNING server_id LOOP
  FOREACH role IN ARRAY ARRAY['tunnel','relay'] LOOP
   PERFORM paperboat.selfhost_leave_v1(share.server_id,role,wanted_kind,wanted_id,interval '0');
   UPDATE paperboat.control_tunnel_nodes n SET state='draining',ready=false,drain_deadline=now(),version=version+1,updated_at=now()
    FROM paperboat.selfhost_installations i JOIN paperboat.selfhost_servers v ON v.server_id=i.server_id
    WHERE i.server_id=share.server_id AND i.capability=role AND i.state='active' AND n.id=i.node_id AND n.state<>'retired' AND n.drain_deadline IS NULL
     AND NOT CASE role WHEN 'tunnel' THEN v.runs_tunnels ELSE v.runs_relay END
     AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_server_accounts a WHERE a.server_id=v.server_id AND CASE role WHEN 'tunnel' THEN a.runs_tunnels ELSE a.runs_relay END);
  END LOOP;
 END LOOP;
END $$;

CREATE FUNCTION paperboat.selfhost_leave_v1(wanted_server text, wanted_capability text, wanted_kind text, wanted_id text, relay_grace interval) RETURNS void
    LANGUAGE plpgsql
    AS $$
DECLARE
 left_node record;
BEGIN
 SELECT i.id,i.node_id INTO left_node FROM paperboat.selfhost_installations i
  WHERE i.server_id=wanted_server AND i.capability=wanted_capability AND i.scope_kind<>'global' ORDER BY i.state='active' DESC,i.created_at DESC LIMIT 1;
 IF NOT FOUND THEN RETURN; END IF;
 IF wanted_capability='tunnel' THEN
  IF paperboat.selfhost_node_usable_v1(left_node.id,wanted_kind,wanted_id) THEN -- through a team: the tunnels stay on it
   PERFORM paperboat.selfhost_follow_region_v1(left_node.node_id,wanted_kind,wanted_id);
  ELSE
   UPDATE paperboat.tunnel_public_ports SET released_at=now() WHERE released_at IS NULL AND owner=wanted_kind||':'||wanted_id AND pool='node:'||left_node.id;
  END IF;
  INSERT INTO paperboat.workspace_edge_wakes(scope_kind,scope_id) VALUES(wanted_kind,wanted_id) ON CONFLICT DO NOTHING;
 ELSE
  WITH people AS (SELECT wanted_id AS id WHERE wanted_kind='account'
   UNION SELECT m.account_id FROM paperboat.team_members m WHERE wanted_kind='team' AND m.team_id=wanted_id AND m.active)
  INSERT INTO paperboat.relay_pool_handovers(node_id,account_id,close_at) SELECT left_node.node_id,u.id,now()+relay_grace FROM people p JOIN paperboat.users u ON u.id=p.id
   WHERE NOT paperboat.node_pool_eligible(left_node.node_id,u.id,'relay') ON CONFLICT DO NOTHING;
  -- as selfhost.revokeIneligibleSQL: the grants they hold end, and the next network configuration names their other relays
  UPDATE paperboat.peer_network_identities SET relay_revocation_generation=greatest(config_generation,relay_revocation_generation)+1,
   config_generation=greatest(config_generation,relay_revocation_generation)+1,updated_at=now()
   WHERE user_id IN (SELECT wanted_id WHERE wanted_kind='account' UNION SELECT m.account_id FROM paperboat.team_members m WHERE wanted_kind='team' AND m.team_id=wanted_id AND m.active);
 END IF;
END $$;

CREATE FUNCTION paperboat.selfhost_node_usable_v1(wanted_installation text, wanted_kind text, wanted_id text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_node_scopes u WHERE u.installation_id=wanted_installation AND u.uses
  AND u.scope_kind=wanted_kind AND u.scope_id=wanted_id
  AND (wanted_kind='account' OR EXISTS(SELECT 1 FROM paperboat.teams t WHERE t.team_id=wanted_id AND t.deleted_at IS NULL AND NOT t.suspended))));
END $$;

CREATE FUNCTION paperboat.selfhost_policy_public_ports_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF TG_OP='DELETE' THEN
  PERFORM paperboat.reclaim_public_ports_v1(OLD.scope_kind,OLD.scope_id);
 ELSE
  PERFORM paperboat.reclaim_public_ports_v1(NEW.scope_kind,NEW.scope_id);
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.selfhost_scope_visible(kind text, id text, actor text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT kind='global' OR (kind='account' AND id=actor) OR (kind='team' AND EXISTS(SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members m USING(team_id) WHERE t.team_id=id AND t.deleted_at IS NULL AND m.account_id=actor AND m.active)));
END
$$;

CREATE FUNCTION paperboat.workspace_edge_mode(wanted_account text, wanted_team text) RETURNS text
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN (SELECT coalesce((SELECT mode FROM paperboat.selfhost_pool_policies WHERE capability='tunnel'
 AND scope_kind=CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END
 AND scope_id=coalesce(wanted_team,wanted_account)),'managed-only'));
END
$$;

CREATE FUNCTION paperboat.workspace_edge_set_allows(wanted_node text, wanted_account text, wanted_team text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT NOT EXISTS (SELECT 1 FROM paperboat.workspace_edge_sets s
    WHERE s.scope_kind = CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END
      AND s.scope_id = coalesce(wanted_team, wanted_account) AND cardinality(s.regions) > 0)
  OR EXISTS (SELECT 1 FROM paperboat.workspace_edge_sets s
    WHERE s.scope_kind = CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END
      AND s.scope_id = coalesce(wanted_team, wanted_account) AND paperboat.node_region_v1(wanted_node, s.scope_kind, s.scope_id) = ANY (s.regions)));
END
$$;

-- Views

CREATE VIEW paperboat.managed_node_authority AS
SELECT i.node_id, n.region AS region_id, i.runtime_hash, i.runtime_ciphertext, '{}'::jsonb AS config,
       n.operator_revision AS revision,
       CASE WHEN n.state='retired' THEN n.updated_at END AS retired_at, i.created_at, n.updated_at
FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
WHERE i.scope_kind='global' AND i.state='active' AND i.claim_complete AND n.region IS NOT NULL;

CREATE VIEW paperboat.own_edge_members_v1 AS
SELECT DISTINCT p.scope_kind,p.scope_id,i.node_id FROM paperboat.selfhost_pool_policies p
JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.capability='tunnel' AND i.state='active' AND i.scope_kind<>'global'
WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind IN ('account','team')
 AND paperboat.node_edge_eligible_core(i.node_id,CASE WHEN p.scope_kind='account' THEN p.scope_id END,CASE WHEN p.scope_kind='team' THEN p.scope_id END);

CREATE VIEW paperboat.selfhost_node_scopes AS
SELECT i.id AS installation_id,i.node_id,i.server_id,i.capability,i.scope_kind,i.scope_id,true AS owner,
 coalesce(CASE i.capability WHEN 'tunnel' THEN v.runs_tunnels ELSE v.runs_relay END,true)
  OR (n.drain_deadline IS NOT NULL AND CASE i.capability WHEN 'tunnel' THEN v.tunnels_last ELSE v.relay_last END=i.scope_kind||':'||i.scope_id) AS uses,
 coalesce(v.region,n.region) AS region,coalesce(v.name,i.name) AS name,coalesce(v.created_at,i.created_at) AS created_at
FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
LEFT JOIN paperboat.selfhost_servers v ON v.server_id=i.server_id WHERE i.scope_kind<>'global'
UNION ALL
SELECT i.id,i.node_id,i.server_id,i.capability,a.scope_kind,a.scope_id,false,
 CASE i.capability WHEN 'tunnel' THEN a.runs_tunnels ELSE a.runs_relay END
  OR (n.drain_deadline IS NOT NULL AND CASE i.capability WHEN 'tunnel' THEN v.tunnels_last ELSE v.relay_last END=a.scope_kind||':'||a.scope_id),
 a.region,a.name,a.created_at
FROM paperboat.selfhost_server_accounts a JOIN paperboat.selfhost_servers v ON v.server_id=a.server_id
JOIN paperboat.selfhost_installations i ON i.server_id=a.server_id AND i.scope_kind<>'global'
JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id;

CREATE VIEW paperboat.selfhost_server_scopes AS
SELECT server_id,scope_kind,scope_id,runs_tunnels,runs_relay,region,slug,name,created_at FROM paperboat.selfhost_servers WHERE scope_id<>server_id
UNION ALL
SELECT server_id,scope_kind,scope_id,runs_tunnels,runs_relay,region,slug,name,created_at FROM paperboat.selfhost_server_accounts;

CREATE VIEW paperboat.own_node_regions_v1 AS
SELECT DISTINCT u.scope_kind,u.scope_id,i.node_id,paperboat.node_region_v1(i.node_id,u.scope_kind,u.scope_id) AS region
FROM paperboat.selfhost_node_scopes u JOIN paperboat.selfhost_installations i ON i.id=u.installation_id AND i.state='active' AND i.capability='tunnel'
WHERE paperboat.selfhost_node_usable_v1(i.id,u.scope_kind,u.scope_id) AND paperboat.node_region_v1(i.node_id,u.scope_kind,u.scope_id) IS NOT NULL;

-- Triggers

CREATE TRIGGER control_tunnel_nodes_notify_carriers AFTER UPDATE ON paperboat.control_tunnel_nodes FOR EACH ROW WHEN (((old.process_epoch, old.state, old.ready, old.drain_deadline, old.roles, old.transports, old.allowed_account_ids, old.tls_spki_sha256, old.region) IS DISTINCT FROM (new.process_epoch, new.state, new.ready, new.drain_deadline, new.roles, new.transports, new.allowed_account_ids, new.tls_spki_sha256, new.region))) EXECUTE FUNCTION paperboat.notify_all_carriers();
CREATE TRIGGER shared_443_check AFTER INSERT OR DELETE OR UPDATE OF endpoint_host ON paperboat.control_tunnel_nodes FOR EACH STATEMENT EXECUTE FUNCTION paperboat.check_shared_443_names_v1();
CREATE TRIGGER shared_443_lock BEFORE INSERT OR DELETE OR UPDATE OF endpoint_host ON paperboat.control_tunnel_nodes FOR EACH STATEMENT EXECUTE FUNCTION paperboat.lock_shared_443_names_v1();
CREATE TRIGGER operator_region_label BEFORE INSERT ON paperboat.operator_regions FOR EACH ROW EXECUTE FUNCTION paperboat.operator_region_label_v1();
CREATE TRIGGER operator_regions_notify_carriers AFTER UPDATE OF enabled ON paperboat.operator_regions FOR EACH STATEMENT EXECUTE FUNCTION paperboat.notify_all_carriers();
CREATE TRIGGER selfhost_installations_notify_carriers AFTER INSERT OR DELETE OR UPDATE OF state, scope_kind, scope_id, capability, claim_complete, node_id ON paperboat.selfhost_installations FOR EACH STATEMENT EXECUTE FUNCTION paperboat.notify_all_carriers();
CREATE CONSTRAINT TRIGGER selfhost_policy_public_ports AFTER INSERT OR DELETE OR UPDATE OF mode, installation_ids ON paperboat.selfhost_pool_policies DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION paperboat.selfhost_policy_public_ports_v1();
CREATE TRIGGER selfhost_pool_policies_notify_carriers AFTER INSERT OR DELETE OR UPDATE ON paperboat.selfhost_pool_policies FOR EACH STATEMENT EXECUTE FUNCTION paperboat.notify_all_carriers();

-- +goose StatementEnd
