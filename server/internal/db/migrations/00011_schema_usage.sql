-- Usage and billing.

-- +goose Up
-- +goose StatementBegin

SET LOCAL check_function_bodies = false; -- a function may name tables and functions that come later

-- Tables

CREATE SEQUENCE paperboat.flow_events_final_sequence
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

CREATE TABLE paperboat.bandwidth_events (
    operation uuid NOT NULL,
    path_id uuid NOT NULL,
    workspace_hash bigint NOT NULL,
    machine_hash bigint NOT NULL,
    upload_bytes bigint NOT NULL,
    download_bytes bigint NOT NULL,
    interval_start timestamp with time zone NOT NULL,
    interval_end timestamp with time zone NOT NULL,
    CONSTRAINT bandwidth_events_check CHECK ((interval_end >= interval_start)),
    CONSTRAINT bandwidth_events_download_bytes_check CHECK ((download_bytes >= 0)),
    CONSTRAINT bandwidth_events_upload_bytes_check CHECK ((upload_bytes >= 0)),
    CONSTRAINT bandwidth_events_pkey PRIMARY KEY (operation)
)
WITH (autovacuum_vacuum_insert_scale_factor='0.02', autovacuum_analyze_scale_factor='0.02', autovacuum_vacuum_scale_factor='0.05');
CREATE INDEX bandwidth_events_workspace ON paperboat.bandwidth_events USING btree (workspace_hash, interval_end);
CREATE INDEX bandwidth_events_machine ON paperboat.bandwidth_events USING btree (machine_hash, interval_end);
CREATE INDEX bandwidth_events_retention ON paperboat.bandwidth_events USING btree (interval_end);

CREATE TABLE paperboat.bandwidth_hourly (
    workspace_hash bigint NOT NULL,
    bucket_start timestamp with time zone NOT NULL,
    path_id uuid NOT NULL,
    upload_bytes bigint NOT NULL,
    download_bytes bigint NOT NULL,
    last_end timestamp with time zone NOT NULL,
    events integer NOT NULL,
    is_day boolean NOT NULL,
    CONSTRAINT bandwidth_hourly_pkey PRIMARY KEY (workspace_hash, is_day, bucket_start, path_id)
);
CREATE INDEX bandwidth_hourly_retention ON paperboat.bandwidth_hourly USING btree (bucket_start);

CREATE TABLE paperboat.bandwidth_packed (
    workspace_hash bigint NOT NULL,
    bucket_start timestamp with time zone NOT NULL,
    path_id uuid NOT NULL,
    machine_hash bigint NOT NULL,
    operations uuid[] NOT NULL,
    uploads bigint[] NOT NULL,
    downloads bigint[] NOT NULL,
    starts timestamp with time zone[] NOT NULL,
    ends timestamp with time zone[] NOT NULL,
    CONSTRAINT bandwidth_packed_pkey PRIMARY KEY (workspace_hash, bucket_start, path_id)
);
CREATE INDEX bandwidth_packed_machine ON paperboat.bandwidth_packed USING btree (machine_hash, bucket_start);
CREATE INDEX bandwidth_packed_retention ON paperboat.bandwidth_packed USING btree (bucket_start);

CREATE TABLE paperboat.bandwidth_paths (
    id uuid NOT NULL,
    last_seen date NOT NULL,
    workspace_id text NOT NULL,
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    resource_route_id text NOT NULL,
    machine_id text NOT NULL,
    mode text NOT NULL,
    hosting text NOT NULL,
    node_id text NOT NULL,
    actor_account_id text NOT NULL,
    resource_name text NOT NULL,
    machine_name text NOT NULL,
    node_name text NOT NULL,
    CONSTRAINT bandwidth_paths_hosting_check CHECK ((hosting = ANY (ARRAY['managed'::text, 'self_hosted'::text, 'none'::text, 'unknown'::text]))),
    CONSTRAINT bandwidth_paths_mode_check CHECK ((mode = ANY (ARRAY['direct'::text, 'relay'::text, 'edge'::text]))),
    CONSTRAINT bandwidth_paths_pkey PRIMARY KEY (id)
);
CREATE INDEX bandwidth_paths_retention ON paperboat.bandwidth_paths USING btree (last_seen);
CREATE INDEX bandwidth_paths_workspace ON paperboat.bandwidth_paths USING btree (workspace_id);

CREATE TABLE paperboat.billing_checkout_reservations (
    id text NOT NULL,
    user_id text NOT NULL,
    product_code text NOT NULL,
    idempotency_key text NOT NULL,
    provider_checkout_id text,
    checkout_url text,
    state text DEFAULT 'reserved'::text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    last_error text,
    uncertain_at timestamp with time zone,
    CONSTRAINT billing_checkout_reservations_idempotency_key_key UNIQUE (idempotency_key)
);
ALTER TABLE paperboat.billing_checkout_reservations
    ADD CONSTRAINT billing_checkout_reservations_pkey PRIMARY KEY (id);
ALTER TABLE paperboat.billing_checkout_reservations
    ADD CONSTRAINT billing_checkout_reservations_user_id_key UNIQUE (user_id);

CREATE TABLE paperboat.billing_operator_operations (
    idempotency_key text NOT NULL,
    actor_user_id text NOT NULL,
    operation_type text NOT NULL,
    target text NOT NULL,
    request_hash text NOT NULL,
    result jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT billing_operator_operations_pkey PRIMARY KEY (idempotency_key)
);

CREATE TABLE paperboat.billing_operator_policy (
    singleton boolean DEFAULT true NOT NULL,
    team_allowance_bytes bigint,
    revision bigint DEFAULT 1 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    renewal_grace_seconds integer DEFAULT 604800 NOT NULL,
    CONSTRAINT billing_operator_policy_renewal_grace_seconds_check CHECK ((renewal_grace_seconds > 0)),
    CONSTRAINT billing_operator_policy_revision_check CHECK ((revision > 0)),
    CONSTRAINT billing_operator_policy_singleton_check CHECK (singleton),
    CONSTRAINT billing_operator_policy_team_allowance_bytes_check CHECK (((team_allowance_bytes IS NULL) OR (team_allowance_bytes >= 0))),
    CONSTRAINT billing_operator_policy_pkey PRIMARY KEY (singleton)
);

CREATE TABLE paperboat.billing_plan_limits (
    plan text NOT NULL,
    limits jsonb NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT billing_plan_limits_limits_check CHECK ((jsonb_typeof(limits) = 'object'::text)),
    CONSTRAINT billing_plan_limits_plan_check CHECK ((plan = ANY (ARRAY['free'::text, 'pro'::text, 'team'::text]))),
    CONSTRAINT billing_plan_limits_revision_check CHECK ((revision > 0)),
    CONSTRAINT billing_plan_limits_pkey PRIMARY KEY (plan)
);

CREATE TABLE paperboat.billing_portal_operations (
    idempotency_key text NOT NULL,
    user_id text NOT NULL,
    request_hash bytea NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    result_ciphertext bytea,
    last_error text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT billing_portal_operations_check CHECK (((state = 'succeeded'::text) = (result_ciphertext IS NOT NULL))),
    CONSTRAINT billing_portal_operations_idempotency_key_check CHECK ((length(TRIM(BOTH FROM idempotency_key)) BETWEEN 1 AND 256)),
    CONSTRAINT billing_portal_operations_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'succeeded'::text, 'failed'::text, 'uncertain'::text]))),
    CONSTRAINT billing_portal_operations_pkey PRIMARY KEY (idempotency_key)
);
CREATE INDEX billing_portal_operations_user_time ON paperboat.billing_portal_operations USING btree (user_id, created_at DESC);

CREATE TABLE paperboat.billing_products (
    id text NOT NULL,
    code text NOT NULL,
    provider text NOT NULL,
    provider_product_id text NOT NULL,
    provider_price_id text NOT NULL,
    catalog_type text NOT NULL,
    catalog_ref text NOT NULL,
    active boolean DEFAULT true NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    verified_unit_amount bigint,
    verified_currency text,
    verified_interval text,
    CONSTRAINT billing_products_verified_price_valid CHECK ((((verified_unit_amount IS NULL) AND (verified_currency IS NULL) AND (verified_interval IS NULL)) OR ((verified_unit_amount >= 0) AND (verified_currency ~ '^[a-z]{3}$'::text) AND (((catalog_type = 'top_up'::text) AND (verified_interval = 'one_time'::text)) OR ((catalog_type <> 'top_up'::text) AND (verified_interval = ANY (ARRAY['month'::text, 'year'::text]))))))),
    CONSTRAINT billing_products_code_key UNIQUE (code)
);
ALTER TABLE paperboat.billing_products
    ADD CONSTRAINT billing_products_pkey PRIMARY KEY (id);
CREATE UNIQUE INDEX billing_products_stripe_price_unique ON paperboat.billing_products USING btree (provider, provider_price_id);

CREATE TABLE paperboat.billing_team_orders (
    operation_id text NOT NULL,
    team_id text NOT NULL,
    actor_user_id text NOT NULL,
    request_hash text NOT NULL,
    request_ciphertext bytea NOT NULL,
    result_ciphertext bytea,
    provider_customer_id text,
    provider_session_id text,
    state text DEFAULT 'pending'::text NOT NULL,
    attempted_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT billing_team_orders_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'checkout'::text, 'paid'::text, 'failed'::text]))),
    CONSTRAINT billing_team_orders_pkey PRIMARY KEY (operation_id),
    CONSTRAINT billing_team_orders_provider_customer_id_key UNIQUE (provider_customer_id),
    CONSTRAINT billing_team_orders_provider_session_id_key UNIQUE (provider_session_id)
);
CREATE UNIQUE INDEX billing_team_orders_reserved_team ON paperboat.billing_team_orders USING btree (team_id) WHERE (state <> 'failed'::text);

CREATE TABLE paperboat.billing_terms_consents (
    operation_id text NOT NULL,
    actor_user_id text NOT NULL,
    kind text NOT NULL,
    terms_version text NOT NULL,
    text_sha256 text NOT NULL,
    accepted_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT billing_terms_consents_kind_check CHECK ((kind = ANY (ARRAY['checkout'::text, 'topup'::text, 'team_create'::text]))),
    CONSTRAINT billing_terms_consents_operation_id_check CHECK ((length(operation_id) BETWEEN 1 AND 200)),
    CONSTRAINT billing_terms_consents_terms_version_check CHECK ((length(terms_version) BETWEEN 1 AND 64)),
    CONSTRAINT billing_terms_consents_text_sha256_check CHECK ((length(text_sha256) = 64)),
    CONSTRAINT billing_terms_consents_pkey PRIMARY KEY (operation_id)
);
CREATE INDEX billing_terms_consents_actor ON paperboat.billing_terms_consents USING btree (actor_user_id, accepted_at DESC);

CREATE TABLE paperboat.billing_uncertain_recoveries (
    idempotency_key text NOT NULL,
    operation_kind text NOT NULL,
    operation_id text NOT NULL,
    request_hash bytea NOT NULL,
    actor_user_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT billing_uncertain_recoveries_idempotency_key_check CHECK ((length(TRIM(BOTH FROM idempotency_key)) BETWEEN 8 AND 256)),
    CONSTRAINT billing_uncertain_recoveries_operation_id_check CHECK ((length(TRIM(BOTH FROM operation_id)) BETWEEN 1 AND 256)),
    CONSTRAINT billing_uncertain_recoveries_operation_kind_check CHECK ((operation_kind = ANY (ARRAY['checkout'::text, 'portal'::text]))),
    CONSTRAINT billing_uncertain_recoveries_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT billing_uncertain_recoveries_pkey PRIMARY KEY (idempotency_key)
);
CREATE INDEX billing_uncertain_recoveries_operation ON paperboat.billing_uncertain_recoveries USING btree (operation_kind, operation_id, created_at DESC);

CREATE TABLE paperboat.billing_workspace_grants (
    id text NOT NULL,
    workspace_id text NOT NULL,
    kind text NOT NULL,
    amount bigint NOT NULL,
    ends_at timestamp with time zone,
    reason text NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone,
    revoked_by text,
    CONSTRAINT billing_workspace_grants_amount_check CHECK ((amount >= 0)),
    CONSTRAINT billing_workspace_grants_check CHECK (((revoked_at IS NULL) = (revoked_by IS NULL))),
    CONSTRAINT billing_workspace_grants_kind_check CHECK ((kind = ANY (ARRAY['bandwidth'::text, 'throttle_lift'::text, 'machines'::text, 'publications'::text, 'browser_terminals'::text, 'raw_tunnels'::text, 'seats'::text, 'viewers_per_terminal'::text, 'saml'::text, 'public_browser'::text]))),
    CONSTRAINT billing_workspace_grants_pkey PRIMARY KEY (id)
);
CREATE INDEX billing_workspace_grants_workspace ON paperboat.billing_workspace_grants USING btree (workspace_id, kind, created_at DESC);

CREATE TABLE paperboat.billing_workspace_operations (
    idempotency_key text NOT NULL,
    workspace_id text NOT NULL,
    actor_user_id text NOT NULL,
    kind text NOT NULL,
    request_hash text NOT NULL,
    state text NOT NULL,
    result_ciphertext bytea,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    request_ciphertext bytea,
    provider_attempted_at timestamp with time zone,
    CONSTRAINT billing_workspace_operations_kind_check CHECK (((kind = 'topup'::text) OR (kind = ANY (ARRAY['customer'::text, 'checkout'::text, 'portal'::text, 'seats'::text])))),
    CONSTRAINT billing_workspace_operations_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'succeeded'::text, 'failed'::text, 'uncertain'::text]))),
    CONSTRAINT billing_workspace_operations_pkey PRIMARY KEY (idempotency_key)
);
CREATE UNIQUE INDEX billing_workspace_operation_pending ON paperboat.billing_workspace_operations USING btree (workspace_id, kind) WHERE (state = ANY (ARRAY['pending'::text, 'uncertain'::text]));
CREATE INDEX billing_workspace_operations_state_newest ON paperboat.billing_workspace_operations USING btree (state, created_at DESC, idempotency_key DESC);

CREATE TABLE paperboat.billing_workspace_recoveries (
    idempotency_key text NOT NULL,
    operation_key text NOT NULL,
    workspace_id text NOT NULL,
    actor_user_id text NOT NULL,
    disposition text NOT NULL,
    request_hash bytea NOT NULL,
    evidence_sha256 bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT billing_workspace_recoveries_disposition_check CHECK ((disposition = ANY (ARRAY['not_applied'::text, 'superseded_portal'::text, 'recovered_checkout'::text, 'expired_checkout'::text]))),
    CONSTRAINT billing_workspace_recoveries_evidence_sha256_check CHECK ((octet_length(evidence_sha256) = 32)),
    CONSTRAINT billing_workspace_recoveries_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT billing_workspace_recoveries_pkey PRIMARY KEY (idempotency_key)
);

CREATE TABLE paperboat.billing_workspace_topup_events (
    event_id text NOT NULL,
    provider_session_id text NOT NULL,
    event_type text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT billing_workspace_topup_events_pkey PRIMARY KEY (event_id)
);

CREATE TABLE paperboat.billing_workspace_topups (
    provider_session_id text NOT NULL,
    operation_key text NOT NULL,
    workspace_id text NOT NULL,
    purchased_bytes bigint NOT NULL,
    remaining_bytes bigint NOT NULL,
    purchased_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT billing_workspace_topups_check CHECK (((remaining_bytes >= 0) AND (remaining_bytes <= purchased_bytes))),
    CONSTRAINT billing_workspace_topups_purchased_bytes_check CHECK ((purchased_bytes > 0)),
    CONSTRAINT billing_workspace_topups_pkey PRIMARY KEY (provider_session_id),
    CONSTRAINT billing_workspace_topups_operation_key_key UNIQUE (operation_key)
);
CREATE INDEX billing_workspace_topups_remaining ON paperboat.billing_workspace_topups USING btree (workspace_id, purchased_at, provider_session_id) WHERE (remaining_bytes > 0);

CREATE TABLE paperboat.billing_workspace_usage_periods (
    workspace_id text NOT NULL,
    period_start timestamp with time zone NOT NULL,
    period_end timestamp with time zone NOT NULL,
    included_bytes bigint,
    consumed_bytes bigint DEFAULT 0 NOT NULL,
    observed_bytes bigint DEFAULT 0 NOT NULL,
    paid boolean DEFAULT false NOT NULL,
    budget_start timestamp with time zone,
    seat_bytes bigint,
    CONSTRAINT billing_workspace_usage_periods_check CHECK ((period_end > period_start)),
    CONSTRAINT billing_workspace_usage_periods_consumed_bytes_check CHECK ((consumed_bytes >= 0)),
    CONSTRAINT billing_workspace_usage_periods_included_bytes_check CHECK ((included_bytes >= 0)),
    CONSTRAINT billing_workspace_usage_periods_observed_bytes_check CHECK ((observed_bytes >= 0)),
    CONSTRAINT billing_workspace_usage_periods_pkey PRIMARY KEY (workspace_id, period_start, period_end)
)
WITH (autovacuum_analyze_threshold='5000', autovacuum_analyze_scale_factor='1', autovacuum_vacuum_threshold='2000');
CREATE INDEX billing_usage_budget ON paperboat.billing_workspace_usage_periods USING btree (workspace_id, paid, budget_start);

CREATE TABLE paperboat.billing_workspaces (
    id text NOT NULL,
    user_id text,
    team_id text,
    provider_customer_id text,
    provider_subscription_id text,
    provider_item_id text,
    product_code text,
    state text DEFAULT 'free'::text NOT NULL,
    quantity integer DEFAULT 0 NOT NULL,
    period_start timestamp with time zone,
    period_end timestamp with time zone,
    cancel_at_period_end boolean DEFAULT false NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    bandwidth_anchor timestamp with time zone,
    renewal_grace_until timestamp with time zone,
    renewal_grace_invoice_id text,
    pending_seat_capacity integer,
    scheduled_quantity integer,
    scheduled_quantity_at timestamp with time zone,
    grant_until timestamp with time zone,
    addon text,
    addon_item_id text,
    addon_price_id text,
    addon_until timestamp with time zone,
    renewal_grace_expired_invoice_id text DEFAULT ''::text NOT NULL,
    tunnel_basis text,
    tunnel_basis_next text,
    tunnels_paused_at timestamp with time zone,
    CONSTRAINT billing_workspaces_addon_check CHECK (((addon IS NULL) OR (addon = 'saml'::text))),
    CONSTRAINT billing_workspaces_check CHECK (((((user_id IS NOT NULL))::integer + ((team_id IS NOT NULL))::integer) = 1)),
    CONSTRAINT billing_workspaces_check1 CHECK (((period_start IS NULL) OR (period_end > period_start))),
    CONSTRAINT billing_workspaces_pending_seat_capacity_check CHECK ((pending_seat_capacity > 0)),
    CONSTRAINT billing_workspaces_quantity_check CHECK ((quantity >= 0)),
    CONSTRAINT billing_workspaces_scheduled_quantity_check CHECK ((scheduled_quantity > 0)),
    CONSTRAINT billing_workspaces_state_check CHECK ((state = ANY (ARRAY['free'::text, 'incomplete'::text, 'incomplete_expired'::text, 'trialing'::text, 'active'::text, 'past_due'::text, 'canceled'::text, 'unpaid'::text, 'paused'::text]))),
    CONSTRAINT billing_workspaces_pkey PRIMARY KEY (id),
    CONSTRAINT billing_workspaces_provider_customer_id_key UNIQUE (provider_customer_id),
    CONSTRAINT billing_workspaces_provider_subscription_id_key UNIQUE (provider_subscription_id),
    CONSTRAINT billing_workspaces_team_id_key UNIQUE (team_id),
    CONSTRAINT billing_workspaces_user_id_key UNIQUE (user_id)
);
CREATE INDEX billing_workspaces_team_expiry ON paperboat.billing_workspaces USING btree (period_end, id) WHERE ((team_id IS NOT NULL) AND (state = ANY (ARRAY['active'::text, 'trialing'::text])));

CREATE TABLE paperboat.control_usage_counters (
    edge_node_id text NOT NULL,
    counter_epoch text NOT NULL,
    environment_id text NOT NULL,
    route_id text NOT NULL,
    route_revision bigint NOT NULL,
    direction text NOT NULL,
    bytes bigint DEFAULT 0 NOT NULL,
    observed_at timestamp with time zone DEFAULT now() NOT NULL,
    authority_id text DEFAULT ''::text NOT NULL,
    CONSTRAINT control_usage_counters_bytes_check CHECK ((bytes >= 0)),
    CONSTRAINT control_usage_counters_direction_check CHECK ((direction = ANY (ARRAY['ingress'::text, 'egress'::text]))),
    CONSTRAINT control_usage_counters_pkey PRIMARY KEY (edge_node_id, counter_epoch, environment_id, route_id, direction, authority_id)
);

CREATE TABLE paperboat.control_usage_key_operations (
    operation_key text NOT NULL,
    action text NOT NULL,
    key_id text NOT NULL,
    request_hash bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_usage_key_operations_action_check CHECK ((action = ANY (ARRAY['provision'::text, 'revoke'::text]))),
    CONSTRAINT control_usage_key_operations_key_id_check CHECK ((length(TRIM(BOTH FROM key_id)) BETWEEN 1 AND 128)),
    CONSTRAINT control_usage_key_operations_operation_key_check CHECK ((length(TRIM(BOTH FROM operation_key)) BETWEEN 1 AND 256)),
    CONSTRAINT control_usage_key_operations_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT control_usage_key_operations_pkey PRIMARY KEY (operation_key)
);

CREATE TABLE paperboat.control_usage_receipts (
    operation_id text NOT NULL,
    edge_node_id text NOT NULL,
    counter_epoch text NOT NULL,
    environment_id text NOT NULL,
    route_id text NOT NULL,
    route_revision bigint NOT NULL,
    direction text NOT NULL,
    observed_bytes bigint NOT NULL,
    delta_bytes bigint NOT NULL,
    interval_start timestamp with time zone NOT NULL,
    interval_end timestamp with time zone NOT NULL,
    acknowledged_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    authority_id text DEFAULT ''::text NOT NULL,
    workspace_id text,
    disposition text DEFAULT 'accounted'::text NOT NULL,
    actor_account_id text,
    CONSTRAINT control_usage_receipts_actor_account_id_check CHECK (((actor_account_id IS NULL) OR (length(actor_account_id) BETWEEN 1 AND 256))),
    CONSTRAINT control_usage_receipts_check CHECK ((interval_end >= interval_start)),
    CONSTRAINT control_usage_receipts_delta_bytes_check CHECK ((delta_bytes >= 0)),
    CONSTRAINT control_usage_receipts_direction_check CHECK ((direction = ANY (ARRAY['ingress'::text, 'egress'::text]))),
    CONSTRAINT control_usage_receipts_disposition_check CHECK ((disposition = ANY (ARRAY['accounted'::text, 'expired_not_billed'::text]))),
    CONSTRAINT control_usage_receipts_observed_bytes_check CHECK ((observed_bytes >= 0)),
    CONSTRAINT control_usage_receipts_pkey PRIMARY KEY (operation_id)
);
CREATE INDEX control_usage_receipts_route_time ON paperboat.control_usage_receipts USING btree (route_id, created_at);
CREATE INDEX control_usage_receipts_acknowledged ON paperboat.control_usage_receipts USING btree (acknowledged_at) WHERE (acknowledged_at IS NOT NULL);
CREATE INDEX control_usage_receipts_created ON paperboat.control_usage_receipts USING btree (created_at);

CREATE TABLE paperboat.control_usage_verification_keys (
    key_id text NOT NULL,
    edge_node_id text NOT NULL,
    public_key bytea NOT NULL,
    not_before timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT control_usage_verification_keys_check CHECK ((expires_at > not_before)),
    CONSTRAINT control_usage_verification_keys_public_key_check CHECK ((octet_length(public_key) = 32)),
    CONSTRAINT control_usage_verification_keys_pkey PRIMARY KEY (key_id)
);
CREATE INDEX control_usage_verification_keys_node_active ON paperboat.control_usage_verification_keys USING btree (edge_node_id, expires_at) WHERE (revoked_at IS NULL);

CREATE TABLE paperboat.flow_events (
    id bigint GENERATED ALWAYS AS IDENTITY,
    flow_key text NOT NULL,
    workspace_id text NOT NULL,
    dst_machine_id text NOT NULL,
    dst_machine_name text DEFAULT ''::text NOT NULL,
    src_account_id text,
    src_email text,
    src_machine_id text,
    src_machine_name text,
    access_session_id text,
    consumer text NOT NULL,
    target text,
    path_mode text NOT NULL,
    node_id text,
    started_at timestamp with time zone NOT NULL,
    last_seen timestamp with time zone NOT NULL,
    ended_at timestamp with time zone,
    close_reason text,
    bytes_up bigint DEFAULT 0 NOT NULL,
    bytes_down bigint DEFAULT 0 NOT NULL,
    outcome text NOT NULL,
    reason text,
    count integer DEFAULT 1 NOT NULL,
    final_sequence bigint,
    finalized_at timestamp with time zone,
    CONSTRAINT flow_events_access_session_id_check CHECK ((length(access_session_id) <= 128)),
    CONSTRAINT flow_events_bytes_down_check CHECK ((bytes_down >= 0)),
    CONSTRAINT flow_events_bytes_up_check CHECK ((bytes_up >= 0)),
    CONSTRAINT flow_events_check CHECK (((final_sequence IS NULL) = (finalized_at IS NULL))),
    CONSTRAINT flow_events_check1 CHECK (((outcome = 'denied'::text) = (reason IS NOT NULL))),
    CONSTRAINT flow_events_check2 CHECK (((ended_at IS NULL) OR (ended_at >= started_at))),
    CONSTRAINT flow_events_close_reason_check CHECK ((close_reason = ANY (ARRAY['closed'::text, 'revoked'::text, 'host_restarted'::text]))),
    CONSTRAINT flow_events_consumer_check CHECK ((consumer = ANY (ARRAY['terminal'::text, 'exec'::text, 'ssh'::text, 'file_transfer'::text, 'private_tcp'::text, 'private_udp'::text, 'inspector'::text, 'recording'::text, 'config_compare'::text, 'exit_node'::text, 'files'::text, 'unknown'::text]))),
    CONSTRAINT flow_events_count_check CHECK ((count >= 1)),
    CONSTRAINT flow_events_dst_machine_id_check CHECK ((length(dst_machine_id) BETWEEN 1 AND 128)),
    CONSTRAINT flow_events_dst_machine_name_check CHECK ((length(dst_machine_name) <= 256)),
    CONSTRAINT flow_events_flow_key_check CHECK ((length(flow_key) BETWEEN 1 AND 200)),
    CONSTRAINT flow_events_node_id_check CHECK ((length(node_id) <= 128)),
    CONSTRAINT flow_events_outcome_check CHECK ((outcome = ANY (ARRAY['allowed'::text, 'denied'::text]))),
    CONSTRAINT flow_events_path_mode_check CHECK ((path_mode = ANY (ARRAY['direct'::text, 'relay'::text, 'edge'::text, 'unknown'::text, 'server'::text]))),
    CONSTRAINT flow_events_reason_check CHECK ((reason = ANY (ARRAY['header_invalid'::text, 'deadline_passed'::text, 'credential'::text, 'scope'::text, 'unavailable'::text, 'login_not_allowed'::text, 'revoked'::text, 'policy'::text, 'machine_not_in_workspace'::text, 'team_sso_required'::text, 'port_not_allowed'::text, 'private_access_off'::text, 'outside_token_scope'::text, 'outside_recipe_reach'::text]))),
    CONSTRAINT flow_events_src_account_id_check CHECK ((length(src_account_id) <= 128)),
    CONSTRAINT flow_events_src_email_check CHECK ((length(src_email) <= 320)),
    CONSTRAINT flow_events_src_machine_id_check CHECK ((length(src_machine_id) <= 128)),
    CONSTRAINT flow_events_src_machine_name_check CHECK ((length(src_machine_name) <= 256)),
    CONSTRAINT flow_events_target_check CHECK ((length(target) <= 256)),
    CONSTRAINT flow_events_workspace_id_check CHECK ((length(workspace_id) BETWEEN 1 AND 128)),
    CONSTRAINT flow_events_pkey PRIMARY KEY (id),
    CONSTRAINT flow_events_flow_key_key UNIQUE (flow_key)
)
WITH (fillfactor='90', autovacuum_vacuum_insert_scale_factor='0.02', autovacuum_analyze_scale_factor='0.02', autovacuum_vacuum_scale_factor='0.05');
CREATE INDEX flow_events_workspace ON paperboat.flow_events USING btree (workspace_id, started_at DESC, id);
CREATE INDEX flow_events_machine ON paperboat.flow_events USING btree (workspace_id, dst_machine_id, started_at DESC, id);
CREATE INDEX flow_events_final ON paperboat.flow_events USING btree (workspace_id, final_sequence) WHERE (final_sequence IS NOT NULL);
CREATE INDEX flow_events_expiry ON paperboat.flow_events USING btree (COALESCE(ended_at, last_seen));
CREATE INDEX flow_events_open ON paperboat.flow_events USING btree (dst_machine_id) WHERE (final_sequence IS NULL);
CREATE INDEX flow_events_source_newest ON paperboat.flow_events USING btree (src_account_id, workspace_id, started_at DESC, id) WHERE (src_account_id IS NOT NULL);
CREATE INDEX flow_events_server_refusals ON paperboat.flow_events USING btree (dst_machine_id, src_account_id, started_at) WHERE (path_mode = 'server'::text);

CREATE TABLE paperboat.flow_ingest_hours (
    machine_id text NOT NULL,
    workspace_id text NOT NULL,
    hour timestamp with time zone NOT NULL,
    rows integer DEFAULT 0 NOT NULL,
    dropped bigint DEFAULT 0 NOT NULL,
    CONSTRAINT flow_ingest_hours_dropped_check CHECK ((dropped >= 0)),
    CONSTRAINT flow_ingest_hours_machine_id_check CHECK ((length(machine_id) BETWEEN 1 AND 128)),
    CONSTRAINT flow_ingest_hours_rows_check CHECK ((rows >= 0)),
    CONSTRAINT flow_ingest_hours_workspace_id_check CHECK ((length(workspace_id) BETWEEN 1 AND 128)),
    CONSTRAINT flow_ingest_hours_pkey PRIMARY KEY (machine_id, hour, workspace_id)
);
CREATE INDEX flow_ingest_hours_hour ON paperboat.flow_ingest_hours USING btree (hour);

CREATE TABLE paperboat.managed_host_usage (
    node_id text NOT NULL,
    usage jsonb NOT NULL,
    reported_at timestamp with time zone NOT NULL,
    CONSTRAINT managed_host_usage_pkey PRIMARY KEY (node_id)
);

CREATE TABLE paperboat.product_usage_days (
    feature text NOT NULL,
    day date NOT NULL,
    account_id text NOT NULL,
    hours integer NOT NULL,
    seen_at timestamp with time zone NOT NULL,
    CONSTRAINT product_usage_days_pkey PRIMARY KEY (feature, day, account_id)
)
WITH (fillfactor='80', autovacuum_vacuum_insert_scale_factor='0.02', autovacuum_analyze_scale_factor='0.02', autovacuum_vacuum_scale_factor='0.05');
CREATE INDEX product_usage_days_account ON paperboat.product_usage_days USING btree (account_id, feature, day);
CREATE INDEX product_usage_days_day ON paperboat.product_usage_days USING btree (day);

CREATE TABLE paperboat.product_usage_progress (
    only_row boolean DEFAULT true NOT NULL,
    audit_sequence bigint NOT NULL,
    CONSTRAINT product_usage_progress_only_row_check CHECK (only_row),
    CONSTRAINT product_usage_progress_pkey PRIMARY KEY (only_row)
);

CREATE TABLE paperboat.provider_events (
    id text NOT NULL,
    provider text NOT NULL,
    provider_event_id text NOT NULL,
    event_type text NOT NULL,
    processed_state text NOT NULL,
    payload jsonb NOT NULL,
    processed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT provider_events_pkey PRIMARY KEY (id),
    CONSTRAINT provider_events_provider_provider_event_id_key UNIQUE (provider, provider_event_id)
);

CREATE TABLE paperboat.resource_bandwidth_events (
    operation_id text NOT NULL,
    workspace_id text NOT NULL,
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    resource_name text NOT NULL,
    resource_route_id text DEFAULT ''::text NOT NULL,
    machine_id text DEFAULT ''::text NOT NULL,
    machine_name text DEFAULT ''::text NOT NULL,
    mode text NOT NULL,
    hosting text NOT NULL,
    node_id text DEFAULT ''::text NOT NULL,
    node_name text DEFAULT ''::text NOT NULL,
    upload_bytes bigint NOT NULL,
    download_bytes bigint NOT NULL,
    interval_start timestamp with time zone NOT NULL,
    interval_end timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    actor_account_id text,
    CONSTRAINT resource_bandwidth_events_actor_account_id_check CHECK (((actor_account_id IS NULL) OR (length(actor_account_id) BETWEEN 1 AND 256))),
    CONSTRAINT resource_bandwidth_events_check CHECK ((interval_end >= interval_start)),
    CONSTRAINT resource_bandwidth_events_download_bytes_check CHECK ((download_bytes >= 0)),
    CONSTRAINT resource_bandwidth_events_hosting_check CHECK ((hosting = ANY (ARRAY['managed'::text, 'self_hosted'::text, 'none'::text, 'unknown'::text]))),
    CONSTRAINT resource_bandwidth_events_mode_check CHECK ((mode = ANY (ARRAY['direct'::text, 'relay'::text, 'edge'::text, 'unknown'::text]))),
    CONSTRAINT resource_bandwidth_events_upload_bytes_check CHECK ((upload_bytes >= 0)),
    CONSTRAINT resource_bandwidth_events_pkey PRIMARY KEY (operation_id)
)
WITH (autovacuum_vacuum_insert_scale_factor='0.02', autovacuum_analyze_scale_factor='0.02', autovacuum_vacuum_scale_factor='0.05');
CREATE INDEX resource_bandwidth_retention ON paperboat.resource_bandwidth_events USING btree (interval_end);
CREATE INDEX resource_bandwidth_machine_minute ON paperboat.resource_bandwidth_events USING btree (machine_id, interval_start);
CREATE INDEX resource_bandwidth_workspace_time ON paperboat.resource_bandwidth_events USING btree (workspace_id, interval_end);

CREATE TABLE paperboat.resource_bandwidth_hourly (
    workspace_id text NOT NULL,
    span text NOT NULL,
    bucket_start timestamp with time zone NOT NULL,
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    resource_route_id text NOT NULL,
    machine_id text NOT NULL,
    mode text NOT NULL,
    hosting text NOT NULL,
    node_id text NOT NULL,
    actor_account_id text NOT NULL,
    resource_name text NOT NULL,
    machine_name text NOT NULL,
    node_name text NOT NULL,
    upload_bytes bigint NOT NULL,
    download_bytes bigint NOT NULL,
    events bigint NOT NULL,
    CONSTRAINT resource_bandwidth_hourly_span_check CHECK ((span = ANY (ARRAY['hour'::text, 'day'::text]))),
    CONSTRAINT resource_bandwidth_hourly_pkey PRIMARY KEY (workspace_id, span, bucket_start, resource_kind, resource_id, resource_route_id, machine_id, mode, hosting, node_id, actor_account_id)
);
CREATE INDEX resource_bandwidth_hourly_retention ON paperboat.resource_bandwidth_hourly USING btree (bucket_start);

CREATE TABLE paperboat.stripe_events (
    id text NOT NULL,
    event_type text NOT NULL,
    subscription_id text NOT NULL,
    processed_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT stripe_events_pkey PRIMARY KEY (id)
);
CREATE INDEX stripe_events_processed ON paperboat.stripe_events USING btree (processed_at);

CREATE TABLE paperboat.traffic_daily (
    day date NOT NULL,
    category text NOT NULL,
    node_id text DEFAULT ''::text NOT NULL,
    upload_bytes bigint DEFAULT 0 NOT NULL,
    download_bytes bigint DEFAULT 0 NOT NULL,
    CONSTRAINT traffic_daily_category_check CHECK ((category = ANY (ARRAY['direct'::text, 'relay_managed'::text, 'relay_self_hosted'::text, 'edge_managed'::text, 'edge_self_hosted'::text]))),
    CONSTRAINT traffic_daily_download_bytes_check CHECK ((download_bytes >= 0)),
    CONSTRAINT traffic_daily_upload_bytes_check CHECK ((upload_bytes >= 0)),
    CONSTRAINT traffic_daily_pkey PRIMARY KEY (day, category, node_id)
);

CREATE TABLE paperboat.traffic_hourly (
    hour timestamp with time zone NOT NULL,
    category text NOT NULL,
    node_id text DEFAULT ''::text NOT NULL,
    shard smallint DEFAULT 0 NOT NULL,
    upload_bytes bigint DEFAULT 0 NOT NULL,
    download_bytes bigint DEFAULT 0 NOT NULL,
    CONSTRAINT traffic_hourly_category_check CHECK ((category = ANY (ARRAY['direct'::text, 'relay_managed'::text, 'relay_self_hosted'::text, 'edge_managed'::text, 'edge_self_hosted'::text]))),
    CONSTRAINT traffic_hourly_download_bytes_check CHECK ((download_bytes >= 0)),
    CONSTRAINT traffic_hourly_upload_bytes_check CHECK ((upload_bytes >= 0)),
    CONSTRAINT traffic_hourly_pkey PRIMARY KEY (hour, category, node_id, shard)
);

CREATE TABLE paperboat.usage_accounting_authorities (
    authority_id text NOT NULL,
    edge_node_id text NOT NULL,
    environment_id text NOT NULL,
    route_id text NOT NULL,
    route_revision bigint NOT NULL,
    workspace_id text NOT NULL,
    admitted_at timestamp with time zone NOT NULL,
    admission_expires_at timestamp with time zone NOT NULL,
    retain_until timestamp with time zone NOT NULL,
    actor_account_id text,
    CONSTRAINT usage_accounting_authorities_actor_account_id_check CHECK (((actor_account_id IS NULL) OR (length(actor_account_id) BETWEEN 1 AND 256))),
    CONSTRAINT usage_accounting_authorities_check CHECK (((admission_expires_at >= admitted_at) AND (retain_until > admission_expires_at))),
    CONSTRAINT usage_accounting_authorities_route_revision_check CHECK ((route_revision > 0)),
    CONSTRAINT usage_accounting_authorities_pkey PRIMARY KEY (authority_id, edge_node_id, environment_id, route_id, route_revision)
)
WITH (fillfactor='90');
CREATE INDEX usage_accounting_authority_retention ON paperboat.usage_accounting_authorities USING brin (retain_until) WITH (pages_per_range='16', autosummarize='on');

CREATE TABLE paperboat.user_machine_bandwidth_periods (
    user_machine_id text NOT NULL,
    period_start timestamp with time zone NOT NULL,
    period_end timestamp with time zone NOT NULL,
    included_bytes bigint NOT NULL,
    consumed_included_bytes bigint DEFAULT 0 NOT NULL,
    consumed_topup_bytes bigint DEFAULT 0 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    user_id text NOT NULL,
    machine_name text DEFAULT ''::text NOT NULL,
    CONSTRAINT user_machine_bandwidth_periods_check CHECK ((period_end > period_start)),
    CONSTRAINT user_machine_bandwidth_periods_consumed_included_bytes_check CHECK ((consumed_included_bytes >= 0)),
    CONSTRAINT user_machine_bandwidth_periods_consumed_topup_bytes_check CHECK ((consumed_topup_bytes >= 0)),
    CONSTRAINT user_machine_bandwidth_periods_included_bytes_check CHECK ((included_bytes >= 0)),
    CONSTRAINT user_machine_bandwidth_periods_pkey PRIMARY KEY (user_machine_id, period_start)
);
CREATE INDEX user_machine_bandwidth_periods_account_period ON paperboat.user_machine_bandwidth_periods USING btree (user_id, period_start, period_end);

CREATE TABLE paperboat.user_machine_bandwidth_topups (
    id text NOT NULL,
    user_id text NOT NULL,
    provider_order_id text,
    purchased_bytes bigint NOT NULL,
    remaining_bytes bigint NOT NULL,
    state text DEFAULT 'active'::text NOT NULL,
    expires_at timestamp with time zone,
    consumed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_machine_bandwidth_topups_check CHECK (((remaining_bytes >= 0) AND (remaining_bytes <= purchased_bytes))),
    CONSTRAINT user_machine_bandwidth_topups_purchased_bytes_check CHECK ((purchased_bytes > 0)),
    CONSTRAINT user_machine_bandwidth_topups_state_check CHECK ((state = ANY (ARRAY['active'::text, 'exhausted'::text, 'void'::text]))),
    CONSTRAINT user_machine_bandwidth_topups_pkey PRIMARY KEY (id),
    CONSTRAINT user_machine_bandwidth_topups_provider_order_id_key UNIQUE (provider_order_id)
);
CREATE INDEX user_machine_bandwidth_topups_active ON paperboat.user_machine_bandwidth_topups USING btree (user_id, created_at) WHERE ((state = 'active'::text) AND (remaining_bytes > 0));

-- Functions

CREATE FUNCTION paperboat.add_bandwidth_hourly() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 INSERT INTO paperboat.bandwidth_hourly AS b(workspace_hash,is_day,bucket_start,path_id,upload_bytes,download_bytes,last_end,events)
 SELECT e.workspace_hash,s.is_day,date_trunc(s.span,e.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',e.path_id,sum(e.upload_bytes),sum(e.download_bytes),max(e.interval_end),count(*)
 FROM new_rows e CROSS JOIN (VALUES ('hour',false),('day',true)) s(span,is_day)
 GROUP BY 1,2,3,4 ORDER BY 2,1,3,4
 ON CONFLICT(workspace_hash,is_day,bucket_start,path_id) DO UPDATE SET upload_bytes=b.upload_bytes+EXCLUDED.upload_bytes,
  download_bytes=b.download_bytes+EXCLUDED.download_bytes,last_end=greatest(b.last_end,EXCLUDED.last_end),events=b.events+EXCLUDED.events;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.add_direct_bandwidth() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE up bigint := NEW.upload_bytes; down bigint := NEW.download_bytes;
BEGIN
 IF TG_OP='UPDATE' THEN up := up-OLD.upload_bytes; down := down-OLD.download_bytes; END IF;
 IF up=0 AND down=0 THEN RETURN NULL; END IF;
 INSERT INTO paperboat.traffic_hourly(hour,category,node_id,shard,upload_bytes,download_bytes)
 SELECT date_trunc('hour',NEW.interval_start AT TIME ZONE 'UTC') AT TIME ZONE 'UTC','direct','',abs(NEW.machine_hash%16),up,down
 FROM paperboat.bandwidth_paths WHERE id=NEW.path_id AND mode='direct'
 ON CONFLICT(hour,category,node_id,shard) DO UPDATE SET upload_bytes=traffic_hourly.upload_bytes+EXCLUDED.upload_bytes,download_bytes=traffic_hourly.download_bytes+EXCLUDED.download_bytes;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.add_direct_traffic() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE up bigint; down bigint;
BEGIN
 IF NEW.operation_id LIKE 'rollup:%' THEN RETURN NULL; END IF;
 -- Native reports are cumulative per stream and minute: an update adds only the growth.
 IF TG_OP = 'INSERT' THEN up := NEW.upload_bytes; down := NEW.download_bytes;
 ELSE up := NEW.upload_bytes-OLD.upload_bytes; down := NEW.download_bytes-OLD.download_bytes; END IF;
 IF up > 0 OR down > 0 OR TG_OP = 'INSERT' THEN
  INSERT INTO paperboat.traffic_hourly(hour,category,node_id,shard,upload_bytes,download_bytes)
  VALUES(date_trunc('hour',NEW.interval_start AT TIME ZONE 'UTC') AT TIME ZONE 'UTC','direct','',abs(hashtext(NEW.operation_id))%16,up,down)
  ON CONFLICT(hour,category,node_id,shard) DO UPDATE SET upload_bytes=traffic_hourly.upload_bytes+EXCLUDED.upload_bytes,download_bytes=traffic_hourly.download_bytes+EXCLUDED.download_bytes;
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.add_resource_bandwidth_hourly() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE s text; old_start timestamptz; new_start timestamptz; same_keys boolean := false;
BEGIN
 IF TG_OP = 'UPDATE' THEN
  same_keys := OLD.workspace_id=NEW.workspace_id AND OLD.resource_kind=NEW.resource_kind AND OLD.resource_id=NEW.resource_id
   AND OLD.resource_route_id=NEW.resource_route_id AND OLD.machine_id=NEW.machine_id AND OLD.mode=NEW.mode AND OLD.hosting=NEW.hosting
   AND OLD.node_id=NEW.node_id AND coalesce(OLD.actor_account_id,'')=coalesce(NEW.actor_account_id,'');
 END IF;
 FOREACH s IN ARRAY ARRAY['hour','day'] LOOP
  new_start := date_trunc(s,NEW.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
  IF TG_OP = 'UPDATE' AND OLD.operation_id NOT LIKE 'rollup:%' THEN
   old_start := date_trunc(s,OLD.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
   IF same_keys AND old_start=new_start THEN
    -- Same bucket: add the growth only (a cumulative report; a replay adds nothing).
    IF NEW.upload_bytes=OLD.upload_bytes AND NEW.download_bytes=OLD.download_bytes THEN CONTINUE; END IF;
    UPDATE paperboat.resource_bandwidth_hourly SET upload_bytes=upload_bytes+NEW.upload_bytes-OLD.upload_bytes,
     download_bytes=download_bytes+NEW.download_bytes-OLD.download_bytes
    WHERE workspace_id=NEW.workspace_id AND span=s AND bucket_start=new_start AND resource_kind=NEW.resource_kind AND resource_id=NEW.resource_id
     AND resource_route_id=NEW.resource_route_id AND machine_id=NEW.machine_id AND mode=NEW.mode AND hosting=NEW.hosting
     AND node_id=NEW.node_id AND actor_account_id=coalesce(NEW.actor_account_id,'');
    IF FOUND THEN CONTINUE; END IF;
   ELSE
    -- The event moved (a later interval_end crossed the bucket, or its member became known): take it out of its old bucket.
    UPDATE paperboat.resource_bandwidth_hourly SET upload_bytes=upload_bytes-OLD.upload_bytes,download_bytes=download_bytes-OLD.download_bytes,events=events-1
    WHERE workspace_id=OLD.workspace_id AND span=s AND bucket_start=old_start AND resource_kind=OLD.resource_kind AND resource_id=OLD.resource_id
     AND resource_route_id=OLD.resource_route_id AND machine_id=OLD.machine_id AND mode=OLD.mode AND hosting=OLD.hosting
     AND node_id=OLD.node_id AND actor_account_id=coalesce(OLD.actor_account_id,'');
    DELETE FROM paperboat.resource_bandwidth_hourly
    WHERE workspace_id=OLD.workspace_id AND span=s AND bucket_start=old_start AND resource_kind=OLD.resource_kind AND resource_id=OLD.resource_id
     AND resource_route_id=OLD.resource_route_id AND machine_id=OLD.machine_id AND mode=OLD.mode AND hosting=OLD.hosting
     AND node_id=OLD.node_id AND actor_account_id=coalesce(OLD.actor_account_id,'') AND events<=0;
   END IF;
  END IF;
  IF NEW.operation_id LIKE 'rollup:%' THEN CONTINUE; END IF;
  INSERT INTO paperboat.resource_bandwidth_hourly AS b(workspace_id,span,bucket_start,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id,
   resource_name,machine_name,node_name,upload_bytes,download_bytes,events)
  VALUES(NEW.workspace_id,s,new_start,NEW.resource_kind,NEW.resource_id,NEW.resource_route_id,NEW.machine_id,NEW.mode,NEW.hosting,NEW.node_id,coalesce(NEW.actor_account_id,''),
   NEW.resource_name,NEW.machine_name,NEW.node_name,NEW.upload_bytes,NEW.download_bytes,1)
  ON CONFLICT(workspace_id,span,bucket_start,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id) DO UPDATE SET
   upload_bytes=b.upload_bytes+EXCLUDED.upload_bytes,download_bytes=b.download_bytes+EXCLUDED.download_bytes,events=b.events+1,
   resource_name=greatest(b.resource_name,EXCLUDED.resource_name),machine_name=greatest(b.machine_name,EXCLUDED.machine_name),node_name=greatest(b.node_name,EXCLUDED.node_name);
 END LOOP;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.add_resource_bandwidth_hourly_rows() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 INSERT INTO paperboat.resource_bandwidth_hourly AS b(workspace_id,span,bucket_start,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id,
  resource_name,machine_name,node_name,upload_bytes,download_bytes,events)
 SELECT e.workspace_id,s.span,date_trunc(s.span,e.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',e.resource_kind,e.resource_id,e.resource_route_id,e.machine_id,e.mode,e.hosting,e.node_id,coalesce(e.actor_account_id,''),
  max(e.resource_name),max(e.machine_name),max(e.node_name),sum(e.upload_bytes),sum(e.download_bytes),count(*)
 FROM new_rows e CROSS JOIN (VALUES ('hour'),('day')) s(span)
 WHERE e.operation_id NOT LIKE 'rollup:%'
 GROUP BY 1,2,3,4,5,6,7,8,9,10,11
 -- Lock order: hour before day, then by key, as the row-level update trigger takes them (hour, then day, per event);
 -- an unordered aggregate could take a day row first and deadlock with a concurrent replay of the same report.
 ORDER BY 2 DESC,1,3,4,5,6,7,8,9,10,11
 ON CONFLICT(workspace_id,span,bucket_start,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id) DO UPDATE SET
  upload_bytes=b.upload_bytes+EXCLUDED.upload_bytes,download_bytes=b.download_bytes+EXCLUDED.download_bytes,events=b.events+EXCLUDED.events,
  resource_name=greatest(b.resource_name,EXCLUDED.resource_name),machine_name=greatest(b.machine_name,EXCLUDED.machine_name),node_name=greatest(b.node_name,EXCLUDED.node_name);
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.bandwidth_key(value text) RETURNS uuid
    LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
    AS $$
 SELECT encode(substr(sha256(convert_to(value,'UTF8')),1,16),'hex')::uuid
$$;

CREATE FUNCTION paperboat.bandwidth_path_key(workspace text, kind text, resource text, route text, machine text, mode text, hosting text, node text, actor text, resource_name text, machine_name text, node_name text) RETURNS uuid
    LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
    AS $$
 SELECT paperboat.bandwidth_key(array_to_json(ARRAY[workspace,kind,resource,route,machine,mode,hosting,node,actor,resource_name,machine_name,node_name])::text)
$$;

CREATE FUNCTION paperboat.billing_workspace_paid_until(w paperboat.billing_workspaces) RETURNS timestamp with time zone
    LANGUAGE sql STABLE
    AS $$
 SELECT CASE WHEN w.state IN ('active','trialing') THEN w.period_end
 WHEN w.state IN ('past_due','unpaid') THEN w.renewal_grace_until END;
$$;

CREATE FUNCTION paperboat.expire_team_paid_entitlements(batch_limit integer DEFAULT 256) RETURNS integer
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE changed integer;
BEGIN
 IF batch_limit<1 OR batch_limit>1000 THEN
  RAISE EXCEPTION 'batch limit must be between 1 and 1000';
 END IF;
 WITH expired AS (
  SELECT id FROM billing_workspaces
  WHERE team_id IS NOT NULL AND state IN ('active','trialing') AND period_end<=now()
  ORDER BY period_end,id LIMIT batch_limit FOR UPDATE SKIP LOCKED
 ), canceled AS (
  UPDATE billing_workspaces w SET state='canceled',revision=revision+1,updated_at=now()
  FROM expired e WHERE w.id=e.id
  RETURNING w.team_id
 ), fenced AS (
  UPDATE teams t SET generation=t.generation+1
  WHERE t.team_id IN (SELECT DISTINCT team_id FROM canceled)
  RETURNING t.team_id
 )
 SELECT count(*) INTO changed FROM canceled;
 RETURN changed;
END $$;

CREATE FUNCTION paperboat.fence_team_paid_entitlement_change() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE
 team text;
 old_paid boolean := false;
 new_paid boolean := false;
BEGIN
 IF TG_OP<>'INSERT' THEN
  team:=OLD.team_id;
  old_paid:=coalesce(OLD.team_id IS NOT NULL AND OLD.user_id IS NULL AND OLD.period_start<=now() AND now()<billing_workspace_paid_until(OLD),false);
 END IF;
 IF TG_OP<>'DELETE' THEN
  team:=coalesce(NEW.team_id,team);
  new_paid:=coalesce(NEW.team_id IS NOT NULL AND NEW.user_id IS NULL AND NEW.period_start<=now() AND now()<billing_workspace_paid_until(NEW),false);
 END IF;
 IF team IS NOT NULL AND old_paid IS DISTINCT FROM new_paid THEN
  UPDATE teams SET generation=generation+1 WHERE team_id=team;
  PERFORM publish_team_hosts_peer_network(team);
  PERFORM publish_team_members_inventory(team);
  PERFORM publish_team_recording_policy(ARRAY[team]);
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.forward_relay_bandwidth() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 PERFORM paperboat.record_bandwidth(NEW.operation_id,NEW.workspace_id,NEW.resource_kind,NEW.resource_id,NEW.resource_name,NEW.resource_route_id,NEW.machine_id,NEW.machine_name,
  NEW.mode,NEW.hosting,NEW.node_id,NEW.node_name,NEW.upload_bytes,NEW.download_bytes,NEW.interval_start,NEW.interval_end,NEW.actor_account_id);
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.move_bandwidth_hourly() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE s record; old_start timestamptz; new_start timestamptz; moved boolean;
BEGIN
 FOR s IN SELECT * FROM (VALUES ('hour',false),('day',true)) v(span,is_day) LOOP
  old_start := date_trunc(s.span,OLD.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
  new_start := date_trunc(s.span,NEW.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
  moved := old_start<>new_start OR OLD.path_id<>NEW.path_id;
  IF moved THEN
   UPDATE paperboat.bandwidth_hourly SET upload_bytes=upload_bytes-OLD.upload_bytes,download_bytes=download_bytes-OLD.download_bytes,events=events-1
   WHERE workspace_hash=OLD.workspace_hash AND is_day=s.is_day AND bucket_start=old_start AND path_id=OLD.path_id;
   DELETE FROM paperboat.bandwidth_hourly
   WHERE workspace_hash=OLD.workspace_hash AND is_day=s.is_day AND bucket_start=old_start AND path_id=OLD.path_id AND events<=0;
  END IF;
  INSERT INTO paperboat.bandwidth_hourly AS b(workspace_hash,is_day,bucket_start,path_id,upload_bytes,download_bytes,last_end,events)
  VALUES(NEW.workspace_hash,s.is_day,new_start,NEW.path_id,NEW.upload_bytes-CASE WHEN moved THEN 0 ELSE OLD.upload_bytes END,
   NEW.download_bytes-CASE WHEN moved THEN 0 ELSE OLD.download_bytes END,NEW.interval_end,CASE WHEN moved THEN 1 ELSE 0 END)
  ON CONFLICT(workspace_hash,is_day,bucket_start,path_id) DO UPDATE SET upload_bytes=b.upload_bytes+EXCLUDED.upload_bytes,
   download_bytes=b.download_bytes+EXCLUDED.download_bytes,last_end=greatest(b.last_end,EXCLUDED.last_end),events=b.events+EXCLUDED.events;
 END LOOP;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.pack_bandwidth(batch integer, before timestamp with time zone) RETURNS SETOF bigint
    LANGUAGE plpgsql
    AS $$
DECLARE m record;
BEGIN
 FOR m IN SELECT p.machine_id,e.machine_hash,date_trunc('hour',e.interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS hour
  FROM (SELECT * FROM paperboat.bandwidth_events WHERE interval_end<date_trunc('hour',before AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' ORDER BY interval_end LIMIT batch*60) e
  JOIN paperboat.bandwidth_paths p ON p.id=e.path_id GROUP BY 1,2,3 ORDER BY 3,1 LIMIT batch
 LOOP
  CONTINUE WHEN NOT pg_try_advisory_xact_lock(hashtextextended('native-usage:'||m.machine_id,0));
  WITH gone AS (
   DELETE FROM paperboat.bandwidth_events WHERE machine_hash=m.machine_hash AND interval_end>=m.hour AND interval_end<m.hour+interval '1 hour' RETURNING *
  ) INSERT INTO paperboat.bandwidth_packed AS b(workspace_hash,bucket_start,path_id,machine_hash,operations,uploads,downloads,starts,ends)
  SELECT workspace_hash,m.hour,path_id,machine_hash,array_agg(operation ORDER BY interval_end,operation),array_agg(upload_bytes ORDER BY interval_end,operation),
   array_agg(download_bytes ORDER BY interval_end,operation),array_agg(interval_start ORDER BY interval_end,operation),array_agg(interval_end ORDER BY interval_end,operation)
  FROM gone GROUP BY workspace_hash,path_id,machine_hash
  ON CONFLICT(workspace_hash,bucket_start,path_id) DO UPDATE SET operations=b.operations||EXCLUDED.operations,uploads=b.uploads||EXCLUDED.uploads,
   downloads=b.downloads||EXCLUDED.downloads,starts=b.starts||EXCLUDED.starts,ends=b.ends||EXCLUDED.ends;
  RETURN NEXT m.machine_hash;
 END LOOP;
END $$;

CREATE FUNCTION paperboat.project_edge_bandwidth(receipt_operation text) RETURNS void
    LANGUAGE plpgsql
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 PERFORM paperboat.record_bandwidth('edge:'||r.operation_id,
 coalesce(r.workspace_id,a.workspace_id,CASE WHEN p.id IS NOT NULL THEN coalesce('team:'||p.owner_team_id,'personal:'||p.account_id) WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.account_id) END),
 CASE WHEN p.id IS NOT NULL THEN 'preview' WHEN t.id IS NOT NULL THEN 'tunnel' ELSE 'route' END,
 coalesce(p.id,t.id,r.route_id),coalesce(p.endpoint,t.name,r.route_id),'',coalesce(m.id,''),coalesce(m.alias,''),
 'edge',CASE WHEN i.scope_kind IN ('account','team') THEN 'self_hosted' WHEN n.id IS NOT NULL THEN 'managed' ELSE 'unknown' END,
 r.edge_node_id,coalesce(i.name,r.edge_node_id),CASE WHEN r.direction='ingress' THEN r.delta_bytes ELSE 0 END,CASE WHEN r.direction='egress' THEN r.delta_bytes ELSE 0 END,r.interval_start,r.interval_end,coalesce(r.actor_account_id,a.actor_account_id))
 FROM paperboat.control_usage_receipts r
 LEFT JOIN paperboat.usage_accounting_authorities a ON a.authority_id=r.authority_id AND a.edge_node_id=r.edge_node_id AND a.environment_id=r.environment_id AND a.route_id=r.route_id AND a.route_revision=r.route_revision
 LEFT JOIN LATERAL (SELECT e.preview_lease_id AS preview_id FROM paperboat.endpoint_routes er JOIN paperboat.endpoints e ON e.id=er.endpoint_id AND e.kind='preview' WHERE er.id=r.route_id AND er.revision=r.route_revision LIMIT 1) pa ON true
 LEFT JOIN paperboat.preview_leases p ON p.id=pa.preview_id
 LEFT JOIN paperboat.tunnel_routes tr ON tr.id=r.route_id
 LEFT JOIN paperboat.tunnels t ON t.id=tr.tunnel_id AND p.id IS NULL
 LEFT JOIN paperboat.user_machines m ON m.id=coalesce(p.owner_machine_id,t.created_by_host_id)
 LEFT JOIN paperboat.selfhost_installations i ON i.node_id=r.edge_node_id
 LEFT JOIN paperboat.control_tunnel_nodes n ON n.id=r.edge_node_id
 WHERE r.operation_id=receipt_operation AND r.delta_bytes>0
 AND coalesce(r.workspace_id,a.workspace_id,CASE WHEN p.id IS NOT NULL THEN coalesce('team:'||p.owner_team_id,'personal:'||p.account_id) WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.account_id) END) IS NOT NULL;
END
$$;

CREATE FUNCTION paperboat.record_bandwidth(p_operation text, p_workspace text, p_kind text, p_resource text, p_resource_name text, p_route text, p_machine text, p_machine_name text, p_mode text, p_hosting text, p_node text, p_node_name text, p_upload bigint, p_download bigint, p_start timestamp with time zone, p_end timestamp with time zone, p_actor text) RETURNS void
    LANGUAGE plpgsql
    SET plan_cache_mode TO 'force_generic_plan'
    SET enable_seqscan TO 'off'
    AS $$
DECLARE path uuid := paperboat.bandwidth_path_key(p_workspace,p_kind,p_resource,p_route,p_machine,p_mode,p_hosting,p_node,coalesce(p_actor,''),p_resource_name,p_machine_name,p_node_name);
BEGIN
 -- Looked up first: ON CONFLICT would lock, and so write, a path that is already there.
 PERFORM 1 FROM paperboat.bandwidth_paths WHERE id=path AND last_seen>=current_date;
 IF NOT FOUND THEN
  -- A late report of a deleted account or team brings nothing back (its paths went with it).
  IF EXISTS(SELECT 1 FROM paperboat.users WHERE p_workspace LIKE 'personal:%' AND id=substr(p_workspace,10) AND status='deleted')
   OR EXISTS(SELECT 1 FROM paperboat.teams WHERE p_workspace LIKE 'team:%' AND team_id=substr(p_workspace,6) AND deleted_at IS NOT NULL) THEN RETURN; END IF;
  INSERT INTO paperboat.bandwidth_paths(id,last_seen,workspace_id,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id,resource_name,machine_name,node_name)
  VALUES(path,current_date,p_workspace,p_kind,p_resource,p_route,p_machine,p_mode,p_hosting,p_node,coalesce(p_actor,''),p_resource_name,p_machine_name,p_node_name)
  ON CONFLICT(id) DO UPDATE SET last_seen=EXCLUDED.last_seen;
 END IF;
 INSERT INTO paperboat.bandwidth_events AS e(operation,path_id,workspace_hash,machine_hash,upload_bytes,download_bytes,interval_start,interval_end)
 VALUES(paperboat.bandwidth_key(p_operation),path,hashtextextended(p_workspace,0),hashtextextended(p_machine,0),p_upload,p_download,p_start,p_end)
 ON CONFLICT(operation) DO UPDATE SET
  path_id=CASE WHEN p_actor IS NOT NULL AND EXISTS(SELECT 1 FROM paperboat.bandwidth_paths p WHERE p.id=e.path_id AND p.actor_account_id='' AND p.workspace_id=p_workspace) THEN EXCLUDED.path_id ELSE e.path_id END,
  upload_bytes=greatest(e.upload_bytes,EXCLUDED.upload_bytes),download_bytes=greatest(e.download_bytes,EXCLUDED.download_bytes),interval_end=greatest(e.interval_end,EXCLUDED.interval_end);
END $$;

CREATE FUNCTION paperboat.record_edge_bandwidth(p_operation text, p_workspace text, p_actor text, p_node text, p_route text, p_revision bigint, p_direction text, p_bytes bigint, p_start timestamp with time zone, p_end timestamp with time zone, p_authority text) RETURNS void
    LANGUAGE plpgsql
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 PERFORM paperboat.record_bandwidth('edge:'||p_operation,r.workspace,
  r.resource_kind,r.resource_id,r.resource_name,'',coalesce(r.machine_id,''),coalesce(r.machine_name,''),
  'edge',CASE WHEN i.scope_kind IN ('account','team') THEN 'self_hosted' WHEN n.id IS NOT NULL THEN 'managed' ELSE 'unknown' END,
  p_node,coalesce(paperboat.node_name_v1(p_node,CASE WHEN r.workspace LIKE 'team:%' THEN 'team' ELSE 'account' END,split_part(r.workspace,':',2)),p_node),
  CASE WHEN p_direction='ingress' THEN p_bytes ELSE 0 END,CASE WHEN p_direction='egress' THEN p_bytes ELSE 0 END,p_start,p_end,p_actor)
 FROM (SELECT
   CASE WHEN p.id IS NOT NULL THEN 'preview'
        WHEN t.id IS NOT NULL THEN 'tunnel'
        WHEN na.access_session_id IS NOT NULL THEN na.resource_kind
        WHEN cm.id IS NOT NULL THEN 'machine'
        ELSE 'route' END AS resource_kind,
   coalesce(p.id,t.id,na.resource_id,cm.id,p_route) AS resource_id,
   CASE WHEN p.id IS NOT NULL THEN p.endpoint
        WHEN t.id IS NOT NULL THEN t.name
        WHEN na.access_session_id IS NOT NULL THEN na.resource_name
        WHEN cm.id IS NOT NULL THEN cm.alias
        ELSE '' END AS resource_name,
   CASE WHEN p.id IS NOT NULL THEN m.id
        WHEN t.id IS NOT NULL THEN m.id
        WHEN na.access_session_id IS NOT NULL THEN na.machine_id
        WHEN cm.id IS NOT NULL THEN cm.id
        ELSE '' END AS machine_id,
   CASE WHEN p.id IS NOT NULL THEN m.alias
        WHEN t.id IS NOT NULL THEN m.alias
        WHEN na.access_session_id IS NOT NULL THEN na.machine_name
        WHEN cm.id IS NOT NULL THEN cm.alias
        ELSE '' END AS machine_name,
   coalesce(p_workspace,
        CASE WHEN p.id IS NOT NULL THEN coalesce('team:'||p.owner_team_id,'personal:'||p.account_id)
             WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.account_id)
             WHEN na.access_session_id IS NOT NULL THEN na.workspace_id
             WHEN cm.id IS NOT NULL THEN coalesce('team:'||cm.owner_team_id,'personal:'||cm.user_id) END) AS workspace
  FROM (SELECT 1) one
  LEFT JOIN LATERAL (SELECT e.preview_lease_id AS preview_id FROM paperboat.endpoint_routes er JOIN paperboat.endpoints e ON e.id=er.endpoint_id AND e.kind='preview' WHERE er.id=p_route AND er.revision=p_revision LIMIT 1) pa ON true
  LEFT JOIN paperboat.preview_leases p ON p.id=pa.preview_id
  LEFT JOIN paperboat.tunnel_routes tr ON tr.id=p_route
  LEFT JOIN paperboat.tunnels t ON t.id=tr.tunnel_id AND p.id IS NULL
  LEFT JOIN paperboat.user_machines m ON m.id=coalesce(p.owner_machine_id,t.created_by_host_id)
  LEFT JOIN paperboat.native_usage_authorities na ON nullif(p_authority,'') IS NOT NULL AND na.access_session_id=p_authority AND p.id IS NULL AND t.id IS NULL
  LEFT JOIN paperboat.control_routes cr ON cr.id=p_route AND p.id IS NULL AND t.id IS NULL AND na.access_session_id IS NULL
  LEFT JOIN paperboat.user_machines cm ON cm.environment_id=cr.environment_id) r
 LEFT JOIN paperboat.selfhost_installations i ON i.node_id=p_node
 LEFT JOIN paperboat.control_tunnel_nodes n ON n.id=p_node
 WHERE r.workspace IS NOT NULL;
END $$;

CREATE FUNCTION paperboat.record_native_bandwidth(p_operation text, p_workspace text, p_kind text, p_resource text, p_resource_name text, p_route text, p_machine text, p_machine_name text, p_mode text, p_hosting text, p_node text, p_node_name text, p_upload bigint, p_download bigint, p_start timestamp with time zone, p_end timestamp with time zone, p_actor text) RETURNS bigint
    LANGUAGE plpgsql
    SET plan_cache_mode TO 'force_generic_plan'
    SET enable_seqscan TO 'off'
    AS $$
DECLARE up bigint; down bigint; machine bigint := hashtextextended(p_machine,0);
BEGIN
 SELECT upload_bytes,download_bytes INTO up,down FROM paperboat.bandwidth_events WHERE operation=paperboat.bandwidth_key(p_operation);
 IF NOT FOUND THEN
  -- Row comparisons, so only the index on machine and end fits: compared one by one, the planner took the index on the end alone
  -- (the last minute is newer than its statistics, so it expected no rows) and read every machine's reports of that minute. The
  -- machine is named alone too: from the row comparisons the planner expects a ninth of the table, and starts parallel workers.
  IF (SELECT count(*) FROM paperboat.bandwidth_events WHERE machine_hash=machine AND (machine_hash,interval_end)>=(machine,p_start)
   AND (machine_hash,interval_end)<=(machine,p_start+interval '1 minute') AND interval_start=p_start)>=8192 THEN RETURN NULL; END IF;
  up := 0; down := 0;
 END IF;
 PERFORM paperboat.record_bandwidth(p_operation,p_workspace,p_kind,p_resource,p_resource_name,p_route,p_machine,p_machine_name,p_mode,p_hosting,p_node,p_node_name,p_upload,p_download,p_start,p_end,p_actor);
 RETURN greatest(up,p_upload)-up+greatest(down,p_download)-down;
END $$;

CREATE FUNCTION paperboat.team_paid_entitled(team text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM billing_workspaces w JOIN teams t ON t.team_id=w.team_id
 WHERE w.team_id=team AND w.user_id IS NULL AND NOT t.suspended AND t.deleted_at IS NULL
 AND w.period_start<=now() AND now()<billing_workspace_paid_until(w))
 OR EXISTS(SELECT 1 FROM installation_edition e JOIN teams t ON t.team_id=team
 WHERE e.edition='core' AND NOT t.suspended AND t.deleted_at IS NULL));
END
$$;

CREATE FUNCTION paperboat.unpack_bandwidth(machine text, minutes timestamp with time zone[]) RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
 PERFORM set_config('paperboat.unpacking','on',true); -- not SET on the function: only a superuser may create that
 WITH packed AS (
  DELETE FROM paperboat.bandwidth_packed WHERE machine_hash=hashtextextended(machine,0) AND bucket_start IN (
   SELECT date_trunc('hour',(minute+span) AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' FROM unnest(minutes) minute, (VALUES (interval '0'),(interval '1 minute')) v(span))
  RETURNING *
 ) INSERT INTO paperboat.bandwidth_events(operation,path_id,workspace_hash,machine_hash,upload_bytes,download_bytes,interval_start,interval_end)
 SELECT r.operation,b.path_id,b.workspace_hash,b.machine_hash,r.upload_bytes,r.download_bytes,r.interval_start,r.interval_end
 FROM packed b CROSS JOIN LATERAL unnest(b.operations,b.uploads,b.downloads,b.starts,b.ends) r(operation,upload_bytes,download_bytes,interval_start,interval_end)
 ON CONFLICT(operation) DO NOTHING;
 PERFORM set_config('paperboat.unpacking','',true);
END $$;

CREATE FUNCTION paperboat.workspace_granted_bytes(ws text) RETURNS bigint
    LANGUAGE sql STABLE
    AS $$
 SELECT coalesce(sum(amount),0)::bigint FROM paperboat.billing_workspace_grants
 WHERE workspace_id=ws AND kind='bandwidth' AND revoked_at IS NULL AND (ends_at IS NULL OR ends_at>now());
$$;

CREATE FUNCTION paperboat.workspace_navigation_gated(wanted_kind text, wanted_id text, wanted_account text, wanted_team text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT wanted_team IS NULL
  AND coalesce((SELECT w.product_code FROM paperboat.billing_workspaces w
   WHERE w.user_id=wanted_account AND w.team_id IS NULL AND paperboat.billing_workspace_paid_until(w)>now()),'') NOT LIKE 'pro-%'
  AND NOT EXISTS(SELECT 1 FROM paperboat.billing_workspace_grants g WHERE g.workspace_id='personal:'||wanted_account
   AND g.kind='public_browser' AND g.revoked_at IS NULL AND (g.ends_at IS NULL OR g.ends_at>now()))
  AND paperboat.workspace_edge_mode(wanted_account,NULL) IS DISTINCT FROM 'self-hosted-only'
  AND NOT EXISTS(SELECT 1 FROM paperboat.installation_edition e WHERE e.edition='core'));
END
$$;

CREATE FUNCTION paperboat.workspace_throttle_lifted(ws text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
 SELECT EXISTS(SELECT 1 FROM paperboat.billing_workspace_grants
 WHERE workspace_id=ws AND kind='throttle_lift' AND revoked_at IS NULL AND (ends_at IS NULL OR ends_at>now()));
$$;

-- Views

CREATE VIEW paperboat.bandwidth_reports AS
SELECT operation,path_id,workspace_hash,machine_hash,upload_bytes,download_bytes,interval_start,interval_end,date_trunc('hour',interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' bucket_start
FROM paperboat.bandwidth_events
UNION ALL
SELECT r.operation,b.path_id,b.workspace_hash,b.machine_hash,r.upload_bytes,r.download_bytes,r.interval_start,r.interval_end,b.bucket_start
FROM paperboat.bandwidth_packed b CROSS JOIN LATERAL unnest(b.operations,b.uploads,b.downloads,b.starts,b.ends) r(operation,upload_bytes,download_bytes,interval_start,interval_end);

-- Triggers

CREATE TRIGGER bandwidth_direct_traffic_insert AFTER INSERT ON paperboat.bandwidth_events FOR EACH ROW WHEN ((current_setting('paperboat.unpacking'::text, true) IS DISTINCT FROM 'on'::text)) EXECUTE FUNCTION paperboat.add_direct_bandwidth();
CREATE TRIGGER bandwidth_direct_traffic_update AFTER UPDATE OF upload_bytes, download_bytes ON paperboat.bandwidth_events FOR EACH ROW WHEN (((current_setting('paperboat.unpacking'::text, true) IS DISTINCT FROM 'on'::text) AND ((old.upload_bytes <> new.upload_bytes) OR (old.download_bytes <> new.download_bytes)))) EXECUTE FUNCTION paperboat.add_direct_bandwidth();
CREATE TRIGGER bandwidth_hourly_insert AFTER INSERT ON paperboat.bandwidth_events REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT WHEN ((current_setting('paperboat.unpacking'::text, true) IS DISTINCT FROM 'on'::text)) EXECUTE FUNCTION paperboat.add_bandwidth_hourly();
CREATE TRIGGER bandwidth_hourly_update AFTER UPDATE ON paperboat.bandwidth_events FOR EACH ROW WHEN ((old.* IS DISTINCT FROM new.*)) EXECUTE FUNCTION paperboat.move_bandwidth_hourly();
CREATE TRIGGER billing_operator_operations_operator_actor BEFORE INSERT OR UPDATE OF actor_user_id ON paperboat.billing_operator_operations FOR EACH ROW EXECUTE FUNCTION paperboat.check_operator_actor();
CREATE TRIGGER billing_uncertain_recoveries_operator_actor BEFORE INSERT OR UPDATE OF actor_user_id ON paperboat.billing_uncertain_recoveries FOR EACH ROW EXECUTE FUNCTION paperboat.check_operator_actor();
CREATE TRIGGER billing_workspace_operations_operator_actor BEFORE INSERT OR UPDATE OF actor_user_id ON paperboat.billing_workspace_operations FOR EACH ROW EXECUTE FUNCTION paperboat.check_operator_actor();
CREATE TRIGGER billing_workspace_recoveries_operator_actor BEFORE INSERT OR UPDATE OF actor_user_id ON paperboat.billing_workspace_recoveries FOR EACH ROW EXECUTE FUNCTION paperboat.check_operator_actor();
CREATE TRIGGER billing_workspace_team_entitlement AFTER INSERT OR DELETE OR UPDATE ON paperboat.billing_workspaces FOR EACH ROW EXECUTE FUNCTION paperboat.fence_team_paid_entitlement_change();
CREATE TRIGGER billing_workspaces_notify_carriers AFTER UPDATE OF state, period_start, period_end, renewal_grace_until ON paperboat.billing_workspaces FOR EACH ROW WHEN (((new.team_id IS NOT NULL) AND ((old.state, old.period_start, old.period_end, old.renewal_grace_until) IS DISTINCT FROM (new.state, new.period_start, new.period_end, new.renewal_grace_until)))) EXECUTE FUNCTION paperboat.notify_all_carriers();
CREATE TRIGGER peer_policy AFTER INSERT OR DELETE ON paperboat.billing_workspaces FOR EACH ROW EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.billing_workspaces FOR EACH ROW WHEN (((old.team_id, old.user_id, old.state, old.period_start, old.period_end, old.renewal_grace_until) IS DISTINCT FROM (new.team_id, new.user_id, new.state, new.period_start, new.period_end, new.renewal_grace_until))) EXECUTE FUNCTION paperboat.publish_peer_policy_account_row();
CREATE TRIGGER resource_bandwidth_direct_traffic_insert AFTER INSERT ON paperboat.resource_bandwidth_events FOR EACH ROW WHEN ((new.mode = 'direct'::text)) EXECUTE FUNCTION paperboat.add_direct_traffic();
CREATE TRIGGER resource_bandwidth_direct_traffic_update AFTER UPDATE OF upload_bytes, download_bytes ON paperboat.resource_bandwidth_events FOR EACH ROW WHEN ((new.mode = 'direct'::text)) EXECUTE FUNCTION paperboat.add_direct_traffic();
CREATE TRIGGER resource_bandwidth_forward_relay AFTER INSERT OR UPDATE ON paperboat.resource_bandwidth_events FOR EACH ROW WHEN (((new.mode = 'relay'::text) AND (new.operation_id ~~ 'native:%'::text))) EXECUTE FUNCTION paperboat.forward_relay_bandwidth();
CREATE TRIGGER resource_bandwidth_hourly_insert AFTER INSERT ON paperboat.resource_bandwidth_events REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.add_resource_bandwidth_hourly_rows();
CREATE TRIGGER resource_bandwidth_hourly_update AFTER UPDATE ON paperboat.resource_bandwidth_events FOR EACH ROW WHEN ((old.* IS DISTINCT FROM new.*)) EXECUTE FUNCTION paperboat.add_resource_bandwidth_hourly();
CREATE TRIGGER user_machine_bandwidth_periods_machine_snapshot BEFORE INSERT ON paperboat.user_machine_bandwidth_periods FOR EACH ROW EXECUTE FUNCTION paperboat.snapshot_machine_history();

-- +goose StatementEnd
