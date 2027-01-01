-- Foreign keys.
-- PostgreSQL runs the cascades of a deleted row in the order its foreign keys were made: keep it, and add new ones at the end.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE paperboat.account_e2ee_keys ADD CONSTRAINT account_e2ee_keys_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.account_e2ee_roots ADD CONSTRAINT account_e2ee_roots_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.billing_checkout_reservations ADD CONSTRAINT billing_checkout_reservations_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.billing_portal_operations ADD CONSTRAINT billing_portal_operations_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.billing_workspace_operations ADD CONSTRAINT billing_workspace_operations_workspace_id_fkey
    FOREIGN KEY (workspace_id) REFERENCES paperboat.billing_workspaces(id);

ALTER TABLE paperboat.billing_workspace_recoveries ADD CONSTRAINT billing_workspace_recoveries_operation_key_fkey
    FOREIGN KEY (operation_key) REFERENCES paperboat.billing_workspace_operations(idempotency_key);

ALTER TABLE paperboat.billing_workspace_recoveries ADD CONSTRAINT billing_workspace_recoveries_workspace_id_fkey
    FOREIGN KEY (workspace_id) REFERENCES paperboat.billing_workspaces(id);

ALTER TABLE paperboat.billing_workspace_usage_periods ADD CONSTRAINT billing_workspace_usage_periods_workspace_id_fkey
    FOREIGN KEY (workspace_id) REFERENCES paperboat.billing_workspaces(id);

ALTER TABLE paperboat.billing_workspaces ADD CONSTRAINT billing_workspaces_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.billing_workspaces ADD CONSTRAINT billing_workspaces_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.browser_access_sessions ADD CONSTRAINT browser_access_sessions_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_access_sessions ADD CONSTRAINT browser_access_sessions_owner_account_id_fkey
    FOREIGN KEY (owner_account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.browser_access_sessions ADD CONSTRAINT browser_access_sessions_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.browser_access_sessions ADD CONSTRAINT browser_access_sessions_trusted_session_id_fkey
    FOREIGN KEY (trusted_session_id) REFERENCES paperboat.sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_access_transactions ADD CONSTRAINT browser_access_transactions_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_access_transactions ADD CONSTRAINT browser_access_transactions_owner_account_id_fkey
    FOREIGN KEY (owner_account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.browser_access_transactions ADD CONSTRAINT browser_access_transactions_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.browser_access_transactions ADD CONSTRAINT browser_access_transactions_trusted_session_id_fkey
    FOREIGN KEY (trusted_session_id) REFERENCES paperboat.sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_machine_credentials ADD CONSTRAINT browser_machine_credentials_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_machine_credentials ADD CONSTRAINT browser_machine_credentials_owner_account_id_fkey
    FOREIGN KEY (owner_account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.browser_machine_credentials ADD CONSTRAINT browser_machine_credentials_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.cli_access_tokens ADD CONSTRAINT cli_access_tokens_cli_client_session_id_fkey
    FOREIGN KEY (cli_client_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.cli_client_sessions ADD CONSTRAINT cli_client_sessions_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.cli_refresh_tokens ADD CONSTRAINT cli_refresh_tokens_cli_client_session_id_fkey
    FOREIGN KEY (cli_client_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_assignments ADD CONSTRAINT control_config_assignments_adopted_team_id_fkey
    FOREIGN KEY (adopted_team_id) REFERENCES paperboat.teams(team_id) ON DELETE SET NULL;

ALTER TABLE paperboat.control_config_assignments ADD CONSTRAINT control_config_assignments_environment_id_fkey
    FOREIGN KEY (environment_id) REFERENCES paperboat.control_environments(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_assignments ADD CONSTRAINT control_config_assignments_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_assignments ADD CONSTRAINT control_config_assignments_push_repository_id_fkey
    FOREIGN KEY (push_repository_id) REFERENCES paperboat.control_config_repositories(id) ON DELETE SET NULL;

ALTER TABLE paperboat.control_config_assignments ADD CONSTRAINT control_config_assignments_repository_id_fkey
    FOREIGN KEY (repository_id) REFERENCES paperboat.control_config_repositories(id) ON DELETE SET NULL;

ALTER TABLE paperboat.control_config_conflict_resolutions ADD CONSTRAINT control_config_conflict_resolutions_environment_id_fkey
    FOREIGN KEY (environment_id) REFERENCES paperboat.control_environments(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_conflict_resolutions ADD CONSTRAINT control_config_conflict_resolutions_repository_id_fkey
    FOREIGN KEY (repository_id) REFERENCES paperboat.control_config_repositories(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_conflict_resolutions ADD CONSTRAINT control_config_conflict_resolutions_requested_by_user_id_fkey
    FOREIGN KEY (requested_by_user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_credentials ADD CONSTRAINT control_config_credentials_environment_id_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_repositories ADD CONSTRAINT control_config_repositories_owner_user_id_fkey
    FOREIGN KEY (owner_user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_repository_access_operations ADD CONSTRAINT control_config_repository_access_operations_repository_id_fkey
    FOREIGN KEY (repository_id) REFERENCES paperboat.control_config_repositories(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_repository_lease_authority ADD CONSTRAINT control_config_repository_lease_authority_repository_id_fkey
    FOREIGN KEY (repository_id) REFERENCES paperboat.control_config_repositories(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_repository_lease_operations ADD CONSTRAINT control_config_repository_lease_operations_repository_id_fkey
    FOREIGN KEY (repository_id) REFERENCES paperboat.control_config_repositories(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_repository_migration_reviews ADD CONSTRAINT control_config_repository_migration_reviews_repository_id_fkey
    FOREIGN KEY (repository_id) REFERENCES paperboat.control_config_repositories(id) ON DELETE SET NULL;

ALTER TABLE paperboat.control_config_sync_statuses ADD CONSTRAINT control_config_sync_statuses_environment_id_fkey
    FOREIGN KEY (environment_id) REFERENCES paperboat.control_environments(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_sync_statuses ADD CONSTRAINT control_config_sync_statuses_repository_id_fkey
    FOREIGN KEY (repository_id) REFERENCES paperboat.control_config_repositories(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_connector_generations ADD CONSTRAINT control_connector_generations_edge_node_id_fkey
    FOREIGN KEY (edge_node_id) REFERENCES paperboat.control_tunnel_nodes(id) ON DELETE SET NULL;

ALTER TABLE paperboat.control_connector_generations ADD CONSTRAINT control_connector_generations_environment_id_fkey
    FOREIGN KEY (environment_id) REFERENCES paperboat.control_environments(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_environments ADD CONSTRAINT control_environments_owner_user_id_fkey
    FOREIGN KEY (owner_user_id) REFERENCES paperboat.users(id) ON DELETE SET NULL;

ALTER TABLE paperboat.control_helper_enrollments ADD CONSTRAINT control_helper_enrollments_environment_id_fkey
    FOREIGN KEY (environment_id) REFERENCES paperboat.control_environments(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_helper_enrollments ADD CONSTRAINT control_helper_enrollments_helper_id_fkey
    FOREIGN KEY (helper_id) REFERENCES paperboat.control_helpers(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_helpers ADD CONSTRAINT control_helpers_environment_id_fkey
    FOREIGN KEY (environment_id) REFERENCES paperboat.control_environments(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_operation_recoveries ADD CONSTRAINT control_operation_recoveries_operation_id_fkey
    FOREIGN KEY (operation_id) REFERENCES paperboat.control_operations(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_reconciliation_attempts ADD CONSTRAINT control_reconciliation_attempts_environment_id_fkey
    FOREIGN KEY (environment_id) REFERENCES paperboat.control_environments(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_reconciliation_attempts ADD CONSTRAINT control_reconciliation_attempts_operation_id_fkey
    FOREIGN KEY (operation_id) REFERENCES paperboat.control_operations(id) ON DELETE SET NULL;

ALTER TABLE paperboat.control_routes ADD CONSTRAINT control_routes_applied_node_id_fkey
    FOREIGN KEY (applied_node_id) REFERENCES paperboat.control_tunnel_nodes(id) ON DELETE SET NULL;

ALTER TABLE paperboat.control_routes ADD CONSTRAINT control_routes_environment_id_fkey
    FOREIGN KEY (environment_id) REFERENCES paperboat.control_environments(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_usage_counters ADD CONSTRAINT control_usage_counters_edge_node_id_fkey
    FOREIGN KEY (edge_node_id) REFERENCES paperboat.control_tunnel_nodes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_usage_verification_keys ADD CONSTRAINT control_usage_verification_keys_edge_node_id_fkey
    FOREIGN KEY (edge_node_id) REFERENCES paperboat.control_tunnel_nodes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.device_grants ADD CONSTRAINT device_grants_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.machine_service_discovery_policies ADD CONSTRAINT machine_service_discovery_policies_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_service_snapshots ADD CONSTRAINT machine_service_snapshots_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.diagnostic_upload_intents ADD CONSTRAINT diagnostic_upload_intents_cli_client_session_id_fkey
    FOREIGN KEY (cli_client_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.diagnostic_upload_intents ADD CONSTRAINT diagnostic_upload_intents_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_password_vaults ADD CONSTRAINT environment_password_vaults_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_hosts ADD CONSTRAINT environment_vault_hosts_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_hosts ADD CONSTRAINT environment_vault_hosts_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_operations ADD CONSTRAINT environment_vault_operations_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_personal_epochs ADD CONSTRAINT environment_vault_personal_epochs_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_personal_rotation_scopes ADD CONSTRAINT environment_vault_personal_rotatio_account_id_operation_id_fkey
    FOREIGN KEY (account_id, operation_id) REFERENCES paperboat.environment_vault_personal_rotations(account_id, operation_id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_personal_rotations ADD CONSTRAINT environment_vault_personal_rotations_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_team_grants ADD CONSTRAINT environment_vault_team_grants_team_id_account_id_fkey
    FOREIGN KEY (team_id, account_id) REFERENCES paperboat.environment_vault_team_members(team_id, account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_team_members ADD CONSTRAINT environment_vault_team_members_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.environment_vault_team_members ADD CONSTRAINT environment_vault_team_members_team_id_account_id_fkey
    FOREIGN KEY (team_id, account_id) REFERENCES paperboat.team_members(team_id, account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_team_members ADD CONSTRAINT environment_vault_team_members_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.environment_vault_teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_teams ADD CONSTRAINT environment_vault_teams_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.github_repo_provisioning_attempts ADD CONSTRAINT github_repo_provisioning_attempts_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.helper_identity_renewals ADD CONSTRAINT hosted_helper_identity_renewals_environment_id_fkey
    FOREIGN KEY (environment_id) REFERENCES paperboat.control_environments(id) ON DELETE CASCADE;

ALTER TABLE paperboat.helper_identity_renewals ADD CONSTRAINT hosted_helper_identity_renewals_helper_id_fkey
    FOREIGN KEY (helper_id) REFERENCES paperboat.control_helpers(id) ON DELETE CASCADE;

ALTER TABLE paperboat.inspector_credentials ADD CONSTRAINT inspector_credentials_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.inspector_credentials ADD CONSTRAINT inspector_credentials_native_cli_session_id_fkey
    FOREIGN KEY (native_cli_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.inspector_credentials ADD CONSTRAINT inspector_credentials_native_machine_id_fkey
    FOREIGN KEY (native_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.inspector_credentials ADD CONSTRAINT inspector_credentials_owner_account_id_fkey
    FOREIGN KEY (owner_account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.inspector_credentials ADD CONSTRAINT inspector_credentials_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.lazy_access_policies ADD CONSTRAINT lazy_access_policies_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.lazy_activation_waiters ADD CONSTRAINT lazy_activation_waiters_activation_id_fkey
    FOREIGN KEY (activation_id) REFERENCES paperboat.lazy_activations(activation_id) ON UPDATE CASCADE ON DELETE CASCADE;

ALTER TABLE paperboat.lazy_runtime_owners ADD CONSTRAINT lazy_runtime_owners_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.lazy_runtime_owners ADD CONSTRAINT lazy_runtime_owners_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_control_renewals ADD CONSTRAINT machine_control_renewals_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_control_sessions ADD CONSTRAINT machine_control_sessions_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_ssh_host_key_owners ADD CONSTRAINT machine_ssh_host_key_owners_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_ssh_host_key_sets ADD CONSTRAINT machine_ssh_host_key_sets_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_ssh_targets ADD CONSTRAINT machine_ssh_targets_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.managed_ssh_client_keys ADD CONSTRAINT managed_ssh_client_keys_cli_client_session_id_fkey
    FOREIGN KEY (cli_client_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.managed_ssh_client_keys ADD CONSTRAINT managed_ssh_client_keys_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.managed_ssh_operations ADD CONSTRAINT managed_ssh_operations_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.operations ADD CONSTRAINT operations_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.operator_authentication_challenges ADD CONSTRAINT operator_authentication_challenges_session_id_fkey
    FOREIGN KEY (session_id) REFERENCES paperboat.sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.peer_endpoint_enrollment_requests ADD CONSTRAINT peer_endpoint_enrollment_requests_certificate_fingerprint_fkey
    FOREIGN KEY (certificate_fingerprint) REFERENCES paperboat.peer_endpoint_certificates(fingerprint) ON DELETE SET NULL;

ALTER TABLE paperboat.peer_endpoint_enrollment_requests ADD CONSTRAINT peer_endpoint_enrollment_requests_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.peer_network_identities ADD CONSTRAINT peer_network_identities_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.peer_network_identities ADD CONSTRAINT peer_network_identities_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.peer_network_registration_operations ADD CONSTRAINT peer_network_registration_operations_user_id_endpoint_id_fkey
    FOREIGN KEY (user_id, endpoint_id) REFERENCES paperboat.peer_network_identities(user_id, endpoint_id) ON DELETE CASCADE;

ALTER TABLE paperboat.preview_domains ADD CONSTRAINT preview_domains_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.preview_domains ADD CONSTRAINT preview_domains_preview_account_fk
    FOREIGN KEY (preview_id, account_id) REFERENCES paperboat.preview_leases(id, account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.preview_lease_create_operations ADD CONSTRAINT preview_lease_create_operations_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.preview_lease_create_operations ADD CONSTRAINT preview_lease_create_operations_operation_id_account_id_fkey
    FOREIGN KEY (operation_id, account_id) REFERENCES paperboat.operations(id, account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.preview_lease_create_operations ADD CONSTRAINT preview_lease_create_operations_preview_id_account_id_fkey
    FOREIGN KEY (preview_id, account_id) REFERENCES paperboat.preview_leases(id, account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.preview_leases ADD CONSTRAINT preview_leases_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.selfhost_installations ADD CONSTRAINT selfhost_installations_node_id_fkey
    FOREIGN KEY (node_id) REFERENCES paperboat.control_tunnel_nodes(id);

ALTER TABLE paperboat.sessions ADD CONSTRAINT sessions_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.team_inbox_policies ADD CONSTRAINT team_inbox_policies_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_inbox_receipt_outbox ADD CONSTRAINT team_inbox_receipt_outbox_recipient_account_fkey
    FOREIGN KEY (recipient_account) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_inbox_receipt_outbox ADD CONSTRAINT team_inbox_receipt_outbox_request_id_fkey
    FOREIGN KEY (request_id) REFERENCES paperboat.team_inbox_requests(request_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_inbox_requests ADD CONSTRAINT team_inbox_requests_recipient_account_fkey
    FOREIGN KEY (recipient_account) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.team_inbox_requests ADD CONSTRAINT team_inbox_requests_sender_account_fkey
    FOREIGN KEY (sender_account) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.team_inbox_sender_policies ADD CONSTRAINT team_inbox_sender_policies_recipient_account_fkey
    FOREIGN KEY (recipient_account) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_inbox_sender_policies ADD CONSTRAINT team_inbox_sender_policies_sender_account_fkey
    FOREIGN KEY (sender_account) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_invitations ADD CONSTRAINT team_invitations_created_by_fkey
    FOREIGN KEY (created_by) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.team_invitations ADD CONSTRAINT team_invitations_recipient_account_fkey
    FOREIGN KEY (recipient_account) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.team_invitations ADD CONSTRAINT team_invitations_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_machine_grants ADD CONSTRAINT team_machine_grants_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_machine_grants ADD CONSTRAINT team_machine_grants_team_id_account_id_fkey
    FOREIGN KEY (team_id, account_id) REFERENCES paperboat.team_members(team_id, account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_machine_grants ADD CONSTRAINT team_machine_grants_team_id_resource_kind_machine_id_fkey
    FOREIGN KEY (team_id, resource_kind, machine_id) REFERENCES paperboat.team_resource_bindings(team_id, resource_kind, resource_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_members ADD CONSTRAINT team_members_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.team_members ADD CONSTRAINT team_members_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_operations ADD CONSTRAINT team_operations_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_receipt_smtp ADD CONSTRAINT team_receipt_smtp_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_resource_bindings ADD CONSTRAINT team_resource_bindings_owner_account_fkey
    FOREIGN KEY (owner_account) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.team_resource_bindings ADD CONSTRAINT team_resource_bindings_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_resource_grants ADD CONSTRAINT team_resource_grants_team_id_account_id_fkey
    FOREIGN KEY (team_id, account_id) REFERENCES paperboat.team_members(team_id, account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_resource_grants ADD CONSTRAINT team_resource_grants_team_id_resource_kind_resource_id_fkey
    FOREIGN KEY (team_id, resource_kind, resource_id) REFERENCES paperboat.team_resource_bindings(team_id, resource_kind, resource_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_terminal_session_grants ADD CONSTRAINT team_terminal_session_grants_team_id_account_id_fkey
    FOREIGN KEY (team_id, account_id) REFERENCES paperboat.team_members(team_id, account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_terminal_session_grants ADD CONSTRAINT team_terminal_session_grants_team_id_resource_kind_termina_fkey
    FOREIGN KEY (team_id, resource_kind, terminal_session_id) REFERENCES paperboat.team_resource_bindings(team_id, resource_kind, resource_id) ON DELETE CASCADE;

ALTER TABLE paperboat.teams ADD CONSTRAINT teams_owner_account_fkey
    FOREIGN KEY (owner_account) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.tunnel_certificate_edge_distributions ADD CONSTRAINT tunnel_certificate_edge_distributions_certificate_id_fkey
    FOREIGN KEY (certificate_id) REFERENCES paperboat.tunnel_certificate_records(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_certificate_edge_distributions ADD CONSTRAINT tunnel_certificate_edge_distributions_edge_node_id_fkey
    FOREIGN KEY (edge_node_id) REFERENCES paperboat.control_tunnel_nodes(id) ON DELETE RESTRICT;

ALTER TABLE paperboat.tunnel_certificate_records ADD CONSTRAINT tunnel_certificate_records_preview_lease_fk
    FOREIGN KEY (preview_id, account_id) REFERENCES paperboat.preview_leases(id, account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_certificate_records ADD CONSTRAINT tunnel_certificate_records_user_account_id_fkey
    FOREIGN KEY (user_account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_config_generations ADD CONSTRAINT tunnel_config_generations_tunnel_id_fkey
    FOREIGN KEY (tunnel_id) REFERENCES paperboat.tunnels(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_domains ADD CONSTRAINT tunnel_domains_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_domains ADD CONSTRAINT tunnel_domains_route_id_fkey
    FOREIGN KEY (route_id) REFERENCES paperboat.tunnel_routes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_domains ADD CONSTRAINT tunnel_domains_route_tunnel_fk
    FOREIGN KEY (route_id, tunnel_id) REFERENCES paperboat.tunnel_routes(id, tunnel_id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_domains ADD CONSTRAINT tunnel_domains_tunnel_account_fk
    FOREIGN KEY (tunnel_id, account_id) REFERENCES paperboat.tunnels(id, account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_domains ADD CONSTRAINT tunnel_domains_tunnel_id_fkey
    FOREIGN KEY (tunnel_id) REFERENCES paperboat.tunnels(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_log_entries ADD CONSTRAINT tunnel_log_entries_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_log_entries ADD CONSTRAINT tunnel_log_entries_preview_id_account_id_fkey
    FOREIGN KEY (preview_id, account_id) REFERENCES paperboat.preview_leases(id, account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_log_entries ADD CONSTRAINT tunnel_log_entries_preview_id_fkey
    FOREIGN KEY (preview_id) REFERENCES paperboat.preview_leases(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_log_entries ADD CONSTRAINT tunnel_log_entries_route_id_tunnel_id_fkey
    FOREIGN KEY (route_id, tunnel_id) REFERENCES paperboat.tunnel_routes(id, tunnel_id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_log_entries ADD CONSTRAINT tunnel_log_entries_tunnel_id_account_id_fkey
    FOREIGN KEY (tunnel_id, account_id) REFERENCES paperboat.tunnels(id, account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_log_entries ADD CONSTRAINT tunnel_log_entries_tunnel_id_fkey
    FOREIGN KEY (tunnel_id) REFERENCES paperboat.tunnels(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_routes ADD CONSTRAINT tunnel_routes_tunnel_id_fkey
    FOREIGN KEY (tunnel_id) REFERENCES paperboat.tunnels(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnels ADD CONSTRAINT tunnels_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.usage_accounting_authorities ADD CONSTRAINT usage_accounting_authorities_edge_node_id_fkey
    FOREIGN KEY (edge_node_id) REFERENCES paperboat.control_tunnel_nodes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.usage_accounting_authorities ADD CONSTRAINT usage_accounting_authorities_workspace_id_fkey
    FOREIGN KEY (workspace_id) REFERENCES paperboat.billing_workspaces(id);

ALTER TABLE paperboat.user_favorites ADD CONSTRAINT user_favorites_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_identities ADD CONSTRAINT user_identities_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.user_machine_access_sessions ADD CONSTRAINT user_machine_access_sessions_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.user_machine_access_sessions ADD CONSTRAINT user_machine_access_sessions_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_access_sessions ADD CONSTRAINT user_machine_access_sessions_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_availability_operations ADD CONSTRAINT user_machine_availability_operations_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_availability_operations ADD CONSTRAINT user_machine_availability_operations_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_bandwidth_topups ADD CONSTRAINT user_machine_bandwidth_topups_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_capability_operations ADD CONSTRAINT user_machine_capability_operations_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_capability_operations ADD CONSTRAINT user_machine_capability_operations_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_entitlements ADD CONSTRAINT user_machine_entitlements_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_maintenance_approvals ADD CONSTRAINT user_machine_maintenance_approvals_decided_by_user_id_fkey
    FOREIGN KEY (decided_by_user_id) REFERENCES paperboat.users(id) ON DELETE SET NULL;

ALTER TABLE paperboat.user_machine_maintenance_approvals ADD CONSTRAINT user_machine_maintenance_approvals_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_maintenance_approvals ADD CONSTRAINT user_machine_maintenance_approvals_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_pairings ADD CONSTRAINT user_machine_pairings_approved_by_user_id_fkey
    FOREIGN KEY (approved_by_user_id) REFERENCES paperboat.users(id) ON DELETE SET NULL;

ALTER TABLE paperboat.user_machine_pairings ADD CONSTRAINT user_machine_pairings_authenticated_setup_cli_session_id_fkey
    FOREIGN KEY (authenticated_setup_cli_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_pairings ADD CONSTRAINT user_machine_pairings_authenticated_setup_helper_enrollmen_fkey
    FOREIGN KEY (authenticated_setup_helper_enrollment_id) REFERENCES paperboat.control_helper_enrollments(id) ON DELETE SET NULL;

ALTER TABLE paperboat.user_machine_terminal_session_operations ADD CONSTRAINT user_machine_terminal_session_operatio_terminal_session_id_fkey
    FOREIGN KEY (terminal_session_id) REFERENCES paperboat.user_machine_terminal_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_terminal_session_operations ADD CONSTRAINT user_machine_terminal_session_operations_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_terminal_sessions ADD CONSTRAINT user_machine_terminal_sessions_owner_account_fkey
    FOREIGN KEY (owner_account) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.user_machine_terminal_sessions ADD CONSTRAINT user_machine_terminal_sessions_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_update_observations ADD CONSTRAINT user_machine_update_observations_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machines ADD CONSTRAINT user_machines_owner_team_id_fkey
    FOREIGN KEY (owner_team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.user_machines ADD CONSTRAINT user_machines_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_transfer_destination_defaults ADD CONSTRAINT user_transfer_destination_defaults_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_transfer_destination_defaults ADD CONSTRAINT user_transfer_destination_defaults_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_viewer_policies ADD CONSTRAINT browser_viewer_policies_owner_account_id_fkey
    FOREIGN KEY (owner_account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_viewer_policies ADD CONSTRAINT browser_viewer_policies_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.browser_viewer_policies ADD CONSTRAINT browser_viewer_policies_updated_by_account_fkey
    FOREIGN KEY (updated_by_account) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.terminal_browser_access_policies ADD CONSTRAINT terminal_browser_access_policies_terminal_session_id_fkey
    FOREIGN KEY (terminal_session_id) REFERENCES paperboat.user_machine_terminal_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_terminal_tickets ADD CONSTRAINT browser_terminal_tickets_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_terminal_tickets ADD CONSTRAINT browser_terminal_tickets_browser_session_id_fkey
    FOREIGN KEY (browser_session_id) REFERENCES paperboat.sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_terminal_tickets ADD CONSTRAINT browser_terminal_tickets_terminal_session_id_fkey
    FOREIGN KEY (terminal_session_id) REFERENCES paperboat.user_machine_terminal_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_access_transactions ADD CONSTRAINT browser_access_transactions_viewer_policy_team_id_fkey
    FOREIGN KEY (viewer_policy_team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.browser_access_sessions ADD CONSTRAINT browser_access_sessions_viewer_policy_team_id_fkey
    FOREIGN KEY (viewer_policy_team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.peer_endpoint_certificates ADD CONSTRAINT peer_endpoint_certificates_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.peer_endpoint_certificate_operations ADD CONSTRAINT peer_endpoint_certificate_operations_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.peer_endpoint_certificate_revocations ADD CONSTRAINT peer_endpoint_certificate_revocations_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.operator_bootstrap ADD CONSTRAINT operator_bootstrap_operator_id_fkey
    FOREIGN KEY (operator_id) REFERENCES paperboat.operator_accounts(id);

ALTER TABLE paperboat.operator_sessions ADD CONSTRAINT operator_sessions_operator_id_fkey
    FOREIGN KEY (operator_id) REFERENCES paperboat.operator_accounts(id) ON DELETE CASCADE;

ALTER TABLE paperboat.runtime_carrier_attachments ADD CONSTRAINT runtime_carrier_attachments_route_id_fkey
    FOREIGN KEY (route_id) REFERENCES paperboat.control_routes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.runtime_carrier_attachments ADD CONSTRAINT runtime_carrier_attachments_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.runtime_carrier_attachments ADD CONSTRAINT runtime_carrier_attachments_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.runtime_carrier_attachments ADD CONSTRAINT runtime_carrier_attachments_edge_node_id_fkey
    FOREIGN KEY (edge_node_id) REFERENCES paperboat.control_tunnel_nodes(id);

ALTER TABLE paperboat.environment_vault_account_configurations ADD CONSTRAINT environment_vault_account_configurations_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_edge_placements ADD CONSTRAINT machine_edge_placements_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_edge_placements ADD CONSTRAINT machine_edge_placements_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.github_native_links ADD CONSTRAINT github_native_links_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.github_native_links ADD CONSTRAINT github_native_links_client_session_id_fkey
    FOREIGN KEY (client_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.terminal_code_access ADD CONSTRAINT terminal_code_access_terminal_session_id_fkey
    FOREIGN KEY (terminal_session_id) REFERENCES paperboat.user_machine_terminal_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.terminal_guest_sessions ADD CONSTRAINT terminal_guest_sessions_terminal_session_id_fkey
    FOREIGN KEY (terminal_session_id) REFERENCES paperboat.terminal_code_access(terminal_session_id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_terminal_tickets ADD CONSTRAINT browser_terminal_tickets_guest_session_id_fkey
    FOREIGN KEY (guest_session_id) REFERENCES paperboat.terminal_guest_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_ssh_host_keys ADD CONSTRAINT machine_ssh_host_keys_set_id_user_machine_id_fkey
    FOREIGN KEY (set_id, user_machine_id) REFERENCES paperboat.machine_ssh_host_key_sets(id, user_machine_id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_pairings ADD CONSTRAINT user_machine_pairings_bootstrap_owner_account_fkey
    FOREIGN KEY (bootstrap_owner_account) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnels ADD CONSTRAINT tunnels_owner_team_id_fkey
    FOREIGN KEY (owner_team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.preview_leases ADD CONSTRAINT preview_leases_owner_team_id_fkey
    FOREIGN KEY (owner_team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.user_machine_terminal_sessions ADD CONSTRAINT user_machine_terminal_sessions_owner_team_id_fkey
    FOREIGN KEY (owner_team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.device_token_redemptions ADD CONSTRAINT device_token_redemptions_grant_id_fkey
    FOREIGN KEY (grant_id) REFERENCES paperboat.device_grants(id) ON DELETE CASCADE;

ALTER TABLE paperboat.config_compare_admissions ADD CONSTRAINT config_compare_admissions_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.config_compare_admissions ADD CONSTRAINT config_compare_admissions_environment_id_fkey
    FOREIGN KEY (environment_id) REFERENCES paperboat.control_environments(id) ON DELETE CASCADE;

ALTER TABLE paperboat.config_compare_admissions ADD CONSTRAINT config_compare_admissions_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.config_compare_admissions ADD CONSTRAINT config_compare_admissions_native_cli_session_id_fkey
    FOREIGN KEY (native_cli_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.config_compare_admissions ADD CONSTRAINT config_compare_admissions_source_machine_id_fkey
    FOREIGN KEY (source_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_layer_fences ADD CONSTRAINT environment_vault_layer_fence_workspace_id_owner_kind_owne_fkey
    FOREIGN KEY (workspace_id, owner_kind, owner_id, source_machine_id) REFERENCES paperboat.environment_vault_scopes(workspace_id, owner_kind, owner_id, machine_id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_layers ADD CONSTRAINT environment_vault_layers_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.environment_vault_hosts(machine_id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_layers ADD CONSTRAINT environment_vault_layers_writer_account_fkey
    FOREIGN KEY (writer_account) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.environment_vault_layers ADD CONSTRAINT environment_vault_layers_workspace_id_owner_kind_owner_id__fkey
    FOREIGN KEY (workspace_id, owner_kind, owner_id, source_machine_id) REFERENCES paperboat.environment_vault_scopes(workspace_id, owner_kind, owner_id, machine_id) ON DELETE CASCADE;

ALTER TABLE paperboat.client_refresh_redemptions ADD CONSTRAINT client_refresh_redemptions_token_hash_fkey
    FOREIGN KEY (token_hash) REFERENCES paperboat.cli_refresh_tokens(token_hash) ON DELETE CASCADE;

ALTER TABLE paperboat.client_refresh_redemptions ADD CONSTRAINT client_refresh_redemptions_cli_client_session_id_fkey
    FOREIGN KEY (cli_client_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_record_heads ADD CONSTRAINT environment_vault_record_head_workspace_id_owner_kind_owne_fkey
    FOREIGN KEY (workspace_id, owner_kind, owner_id, machine_id) REFERENCES paperboat.environment_vault_scopes(workspace_id, owner_kind, owner_id, machine_id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_record_versions ADD CONSTRAINT environment_vault_record_vers_workspace_id_owner_kind_owne_fkey
    FOREIGN KEY (workspace_id, owner_kind, owner_id, machine_id) REFERENCES paperboat.environment_vault_record_heads(workspace_id, owner_kind, owner_id, machine_id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_pairing_resets ADD CONSTRAINT user_machine_pairing_resets_enrollment_id_fkey
    FOREIGN KEY (enrollment_id) REFERENCES paperboat.user_machine_pairings(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_pairing_resets ADD CONSTRAINT user_machine_pairing_resets_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.billing_team_orders ADD CONSTRAINT billing_team_orders_actor_user_id_fkey
    FOREIGN KEY (actor_user_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.billing_workspace_topups ADD CONSTRAINT billing_workspace_topups_operation_key_fkey
    FOREIGN KEY (operation_key) REFERENCES paperboat.billing_workspace_operations(idempotency_key);

ALTER TABLE paperboat.billing_workspace_topups ADD CONSTRAINT billing_workspace_topups_workspace_id_fkey
    FOREIGN KEY (workspace_id) REFERENCES paperboat.billing_workspaces(id);

ALTER TABLE paperboat.transactional_mail_outbox ADD CONSTRAINT transactional_mail_outbox_invitation_id_fkey
    FOREIGN KEY (invitation_id) REFERENCES paperboat.team_invitations(invitation_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_invitations ADD CONSTRAINT team_invitations_latest_mail_id_fkey
    FOREIGN KEY (latest_mail_id) REFERENCES paperboat.transactional_mail_outbox(mail_id) ON DELETE SET NULL;

ALTER TABLE paperboat.config_compare_admissions ADD CONSTRAINT config_compare_admissions_assignment_id_fkey
    FOREIGN KEY (assignment_id) REFERENCES paperboat.control_config_assignments(id) ON UPDATE CASCADE ON DELETE CASCADE;

ALTER TABLE paperboat.team_machine_requests ADD CONSTRAINT team_machine_requests_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_machine_requests ADD CONSTRAINT team_machine_requests_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_machine_requests ADD CONSTRAINT team_machine_requests_requested_by_fkey
    FOREIGN KEY (requested_by) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_machine_requests ADD CONSTRAINT team_machine_requests_decided_by_fkey
    FOREIGN KEY (decided_by) REFERENCES paperboat.users(id) ON DELETE SET NULL;

ALTER TABLE paperboat.tunnel_route_origin_health ADD CONSTRAINT tunnel_route_origin_health_route_id_fkey
    FOREIGN KEY (route_id) REFERENCES paperboat.tunnel_routes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_route_origin_health ADD CONSTRAINT tunnel_route_origin_health_tunnel_id_fkey
    FOREIGN KEY (tunnel_id) REFERENCES paperboat.tunnels(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_node_latency ADD CONSTRAINT machine_node_latency_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_topic_generations ADD CONSTRAINT machine_topic_generations_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_terminal_tickets ADD CONSTRAINT browser_terminal_tickets_inspector_credential_id_fkey
    FOREIGN KEY (inspector_credential_id) REFERENCES paperboat.inspector_credentials(credential_id) ON DELETE CASCADE;

ALTER TABLE paperboat.endpoints ADD CONSTRAINT endpoints_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.endpoints ADD CONSTRAINT endpoints_owner_team_id_fkey
    FOREIGN KEY (owner_team_id) REFERENCES paperboat.teams(team_id);

ALTER TABLE paperboat.endpoints ADD CONSTRAINT endpoints_agent_machine_id_fkey
    FOREIGN KEY (agent_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.endpoints ADD CONSTRAINT endpoints_preview_lease_id_fkey
    FOREIGN KEY (preview_lease_id) REFERENCES paperboat.preview_leases(id) ON DELETE CASCADE;

ALTER TABLE paperboat.endpoint_routes ADD CONSTRAINT endpoint_routes_endpoint_id_fkey
    FOREIGN KEY (endpoint_id) REFERENCES paperboat.endpoints(id) ON DELETE CASCADE;

ALTER TABLE paperboat.endpoint_edge_assignments ADD CONSTRAINT endpoint_edge_assignments_route_id_fkey
    FOREIGN KEY (route_id) REFERENCES paperboat.endpoint_routes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.endpoint_edge_assignments ADD CONSTRAINT endpoint_edge_assignments_endpoint_id_fkey
    FOREIGN KEY (endpoint_id) REFERENCES paperboat.endpoints(id) ON DELETE CASCADE;

ALTER TABLE paperboat.api_tokens ADD CONSTRAINT api_tokens_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.workspace_policies ADD CONSTRAINT workspace_policies_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.workspace_policies ADD CONSTRAINT workspace_policies_owner_account_fkey
    FOREIGN KEY (owner_account) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.workspace_policy_versions ADD CONSTRAINT workspace_policy_versions_policy_id_fkey
    FOREIGN KEY (policy_id) REFERENCES paperboat.workspace_policies(id) ON DELETE CASCADE;

ALTER TABLE paperboat.workspace_policy_rules ADD CONSTRAINT workspace_policy_rules_policy_id_fkey
    FOREIGN KEY (policy_id) REFERENCES paperboat.workspace_policies(id) ON DELETE CASCADE;

ALTER TABLE paperboat.workspace_policy_groups ADD CONSTRAINT workspace_policy_groups_policy_id_fkey
    FOREIGN KEY (policy_id) REFERENCES paperboat.workspace_policies(id) ON DELETE CASCADE;

ALTER TABLE paperboat.workspace_policy_tags ADD CONSTRAINT workspace_policy_tags_policy_id_fkey
    FOREIGN KEY (policy_id) REFERENCES paperboat.workspace_policies(id) ON DELETE CASCADE;

ALTER TABLE paperboat.cli_client_sessions ADD CONSTRAINT cli_client_sessions_api_token_id_fkey
    FOREIGN KEY (api_token_id) REFERENCES paperboat.api_tokens(id);

ALTER TABLE paperboat.api_token_scope_rules ADD CONSTRAINT api_token_scope_rules_token_id_fkey
    FOREIGN KEY (token_id) REFERENCES paperboat.api_tokens(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_ssh_host_key_conflicts ADD CONSTRAINT machine_ssh_host_key_conflicts_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_ssh_host_key_conflicts ADD CONSTRAINT machine_ssh_host_key_conflicts_other_machine_id_fkey
    FOREIGN KEY (other_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.endpoints ADD CONSTRAINT endpoints_tunnel_id_fkey
    FOREIGN KEY (tunnel_id) REFERENCES paperboat.tunnels(id) ON DELETE CASCADE;

ALTER TABLE paperboat.endpoint_routes ADD CONSTRAINT endpoint_routes_tunnel_route_id_fkey
    FOREIGN KEY (tunnel_route_id) REFERENCES paperboat.tunnel_routes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.account_topic_base ADD CONSTRAINT account_topic_generations_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.peer_mesh_accounts ADD CONSTRAINT peer_mesh_accounts_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.peer_mesh_log ADD CONSTRAINT peer_mesh_log_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.peer_mesh_accounts(account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.api_token_create_requests ADD CONSTRAINT api_token_create_requests_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.api_token_create_requests ADD CONSTRAINT api_token_create_requests_token_id_fkey
    FOREIGN KEY (token_id) REFERENCES paperboat.api_tokens(id) ON DELETE CASCADE;

ALTER TABLE paperboat.relay_subject_sets ADD CONSTRAINT relay_subject_sets_node_id_fkey
    FOREIGN KEY (node_id) REFERENCES paperboat.control_tunnel_nodes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_sync_leases ADD CONSTRAINT control_sync_leases_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_sync_leases ADD CONSTRAINT control_sync_leases_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_bandwidth_periods ADD CONSTRAINT user_machine_bandwidth_periods_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.account_e2ee_keys ADD CONSTRAINT account_e2ee_keys_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.cli_client_sessions ADD CONSTRAINT cli_client_sessions_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.lazy_access_policies ADD CONSTRAINT lazy_access_policies_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_pairings ADD CONSTRAINT user_machine_pairings_user_machine_id_fkey
    FOREIGN KEY (user_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_terminal_sessions ADD CONSTRAINT user_machine_terminal_session_transfer_destination_machine_fkey
    FOREIGN KEY (transfer_destination_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.account_e2ee_keys ADD CONSTRAINT account_e2ee_keys_cli_client_session_id_fkey
    FOREIGN KEY (cli_client_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.peer_endpoint_certificate_operations ADD CONSTRAINT peer_endpoint_certificate_operatio_certificate_fingerprint_fkey
    FOREIGN KEY (certificate_fingerprint) REFERENCES paperboat.peer_endpoint_certificates(fingerprint) ON DELETE CASCADE;

ALTER TABLE paperboat.peer_endpoint_certificate_revocations ADD CONSTRAINT peer_endpoint_certificate_revocati_certificate_fingerprint_fkey
    FOREIGN KEY (certificate_fingerprint) REFERENCES paperboat.peer_endpoint_certificates(fingerprint) ON DELETE CASCADE;

ALTER TABLE paperboat.peer_network_identities ADD CONSTRAINT peer_network_identities_quic_certificate_fingerprint_fkey
    FOREIGN KEY (quic_certificate_fingerprint) REFERENCES paperboat.peer_endpoint_certificates(fingerprint) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_control_sessions ADD CONSTRAINT machine_control_sessions_operation_id_machine_id_installat_fkey
    FOREIGN KEY (operation_id, machine_id, installation_generation) REFERENCES paperboat.machine_control_renewals(operation_id, machine_id, installation_generation) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_ssh_host_keys ADD CONSTRAINT machine_ssh_host_keys_fingerprint_user_machine_id_fkey
    FOREIGN KEY (fingerprint, user_machine_id) REFERENCES paperboat.machine_ssh_host_key_owners(fingerprint, user_machine_id) ON DELETE CASCADE;

ALTER TABLE paperboat.control_config_sync_migration_reviews ADD CONSTRAINT control_config_sync_migration_reviews_environment_id_fkey
    FOREIGN KEY (environment_id) REFERENCES paperboat.control_environments(id) ON DELETE CASCADE;

ALTER TABLE paperboat.preview_leases ADD CONSTRAINT preview_leases_owner_machine_id_fkey
    FOREIGN KEY (owner_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnels ADD CONSTRAINT tunnels_created_by_host_id_fkey
    FOREIGN KEY (created_by_host_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.device_grants ADD CONSTRAINT device_grants_cli_client_session_id_fkey
    FOREIGN KEY (cli_client_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE SET NULL;

ALTER TABLE paperboat.device_token_redemptions ADD CONSTRAINT device_token_redemptions_cli_client_session_id_fkey
    FOREIGN KEY (cli_client_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.lazy_activations ADD CONSTRAINT lazy_activations_policy_id_fkey
    FOREIGN KEY (policy_id) REFERENCES paperboat.lazy_access_policies(id) ON DELETE CASCADE;

ALTER TABLE paperboat.lazy_activations ADD CONSTRAINT lazy_activations_preview_id_fkey
    FOREIGN KEY (preview_id) REFERENCES paperboat.preview_leases(id) ON DELETE CASCADE;

ALTER TABLE paperboat.workspace_domains ADD CONSTRAINT workspace_domains_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_domains ADD CONSTRAINT tunnel_domains_workspace_domain_fk
    FOREIGN KEY (workspace_domain_id) REFERENCES paperboat.workspace_domains(id) ON DELETE SET NULL;

ALTER TABLE paperboat.preview_domains ADD CONSTRAINT preview_domains_workspace_domain_fk
    FOREIGN KEY (workspace_domain_id) REFERENCES paperboat.workspace_domains(id) ON DELETE SET NULL;

ALTER TABLE paperboat.recording_key_grants ADD CONSTRAINT recording_key_grants_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.recording_key_grants ADD CONSTRAINT recording_key_grants_team_id_generation_fkey
    FOREIGN KEY (team_id, generation) REFERENCES paperboat.recording_keys(team_id, generation) ON DELETE CASCADE;

ALTER TABLE paperboat.recording_native_admissions ADD CONSTRAINT recording_native_admissions_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.recording_native_admissions ADD CONSTRAINT recording_native_admissions_native_cli_session_id_fkey
    FOREIGN KEY (native_cli_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.recording_native_admissions ADD CONSTRAINT recording_native_admissions_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_buckets ADD CONSTRAINT team_buckets_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_port_names ADD CONSTRAINT machine_port_names_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_port_names ADD CONSTRAINT machine_port_names_owner_account_id_fkey
    FOREIGN KEY (owner_account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_port_names ADD CONSTRAINT machine_port_names_owner_team_id_fkey
    FOREIGN KEY (owner_team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_front_desks ADD CONSTRAINT machine_front_desks_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.recipes ADD CONSTRAINT recipes_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.recipe_reach_rules ADD CONSTRAINT recipe_reach_rules_recipe_id_fkey
    FOREIGN KEY (recipe_id) REFERENCES paperboat.recipes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.recipe_machines ADD CONSTRAINT recipe_machines_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.recipe_machines ADD CONSTRAINT recipe_machines_recipe_id_fkey
    FOREIGN KEY (recipe_id) REFERENCES paperboat.recipes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.cli_client_sessions ADD CONSTRAINT cli_client_sessions_recipe_fk
    FOREIGN KEY (recipe_id) REFERENCES paperboat.recipes(id);

ALTER TABLE paperboat.environment_named_vaults ADD CONSTRAINT environment_named_vaults_owner_account_fkey
    FOREIGN KEY (owner_account) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.environment_named_vault_wraps ADD CONSTRAINT environment_named_vault_wraps_vault_id_fkey
    FOREIGN KEY (vault_id) REFERENCES paperboat.environment_named_vaults(id) ON DELETE CASCADE;

ALTER TABLE paperboat.recipe_vault_wraps ADD CONSTRAINT recipe_vault_wraps_recipe_id_fkey
    FOREIGN KEY (recipe_id) REFERENCES paperboat.recipes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.recipe_vault_wraps ADD CONSTRAINT recipe_vault_wraps_vault_id_fkey
    FOREIGN KEY (vault_id) REFERENCES paperboat.environment_named_vaults(id) ON DELETE CASCADE;

ALTER TABLE paperboat.recipe_machine_keys ADD CONSTRAINT recipe_machine_keys_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.recipe_machines(machine_id) ON DELETE CASCADE;

ALTER TABLE paperboat.recipe_machine_keys ADD CONSTRAINT recipe_machine_keys_recipe_id_fkey
    FOREIGN KEY (recipe_id) REFERENCES paperboat.recipes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.managed_ssh_user_cas ADD CONSTRAINT managed_ssh_user_cas_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.operator_totp ADD CONSTRAINT operator_totp_operator_id_fkey
    FOREIGN KEY (operator_id) REFERENCES paperboat.operator_accounts(id) ON DELETE CASCADE;

ALTER TABLE paperboat.operator_recovery_codes ADD CONSTRAINT operator_recovery_codes_operator_id_fkey
    FOREIGN KEY (operator_id) REFERENCES paperboat.operator_accounts(id) ON DELETE CASCADE;

ALTER TABLE paperboat.operator_invitations ADD CONSTRAINT operator_invitations_operator_id_fkey
    FOREIGN KEY (operator_id) REFERENCES paperboat.operator_accounts(id) ON DELETE CASCADE;

ALTER TABLE paperboat.announcement_receipts ADD CONSTRAINT announcement_receipts_announcement_id_fkey
    FOREIGN KEY (announcement_id) REFERENCES paperboat.announcements(id) ON DELETE CASCADE;

ALTER TABLE paperboat.announcement_receipts ADD CONSTRAINT announcement_receipts_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.relay_pool_handovers ADD CONSTRAINT relay_pool_handovers_node_id_fkey
    FOREIGN KEY (node_id) REFERENCES paperboat.control_tunnel_nodes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.relay_pool_handovers ADD CONSTRAINT relay_pool_handovers_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.managed_ssh_ca_fetches ADD CONSTRAINT managed_ssh_ca_fetches_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.breakglass_runs ADD CONSTRAINT breakglass_runs_operator_id_fkey
    FOREIGN KEY (operator_id) REFERENCES paperboat.operator_accounts(id);

ALTER TABLE paperboat.account_topic_bumps ADD CONSTRAINT account_topic_bumps_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.node_load_out ADD CONSTRAINT node_load_out_node_id_fkey
    FOREIGN KEY (node_id) REFERENCES paperboat.control_tunnel_nodes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_inbox_manifest_grants ADD CONSTRAINT team_inbox_manifest_grants_request_id_fkey
    FOREIGN KEY (request_id) REFERENCES paperboat.team_inbox_requests(request_id) ON DELETE CASCADE;

ALTER TABLE paperboat.app_deliveries ADD CONSTRAINT app_deliveries_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.app_deliveries ADD CONSTRAINT app_deliveries_app_session_id_fkey
    FOREIGN KEY (app_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.app_deliveries ADD CONSTRAINT app_deliveries_source_machine_id_fkey
    FOREIGN KEY (source_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_lan_discoveries ADD CONSTRAINT machine_lan_discoveries_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_lan_wakes ADD CONSTRAINT machine_lan_wakes_service_id_fkey
    FOREIGN KEY (service_id) REFERENCES paperboat.machine_port_names(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_lan_wakes ADD CONSTRAINT machine_lan_wakes_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_subnet_hosts ADD CONSTRAINT machine_subnet_hosts_service_id_fkey
    FOREIGN KEY (service_id) REFERENCES paperboat.machine_port_names(id) ON DELETE CASCADE;

ALTER TABLE paperboat.phones ADD CONSTRAINT phones_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.phones ADD CONSTRAINT phones_session_id_fkey
    FOREIGN KEY (session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE SET NULL;

ALTER TABLE paperboat.phone_deliveries ADD CONSTRAINT phone_deliveries_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.phone_deliveries ADD CONSTRAINT phone_deliveries_phone_id_fkey
    FOREIGN KEY (phone_id) REFERENCES paperboat.phones(id) ON DELETE CASCADE;

ALTER TABLE paperboat.phone_deliveries ADD CONSTRAINT phone_deliveries_source_machine_id_fkey
    FOREIGN KEY (source_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.mcp_authorizations ADD CONSTRAINT mcp_authorizations_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.mcp_approvals ADD CONSTRAINT mcp_approvals_consent_id_fkey
    FOREIGN KEY (consent_id) REFERENCES paperboat.mcp_authorizations(consent_id) ON DELETE CASCADE;

ALTER TABLE paperboat.mcp_approvals ADD CONSTRAINT mcp_approvals_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.preview_handovers ADD CONSTRAINT preview_handovers_preview_id_fkey
    FOREIGN KEY (preview_id) REFERENCES paperboat.preview_leases(id) ON DELETE CASCADE;

ALTER TABLE paperboat.preview_handovers ADD CONSTRAINT preview_handovers_tunnel_id_fkey
    FOREIGN KEY (tunnel_id) REFERENCES paperboat.tunnels(id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED;

ALTER TABLE paperboat.recording_shares ADD CONSTRAINT recording_shares_recording_id_fkey
    FOREIGN KEY (recording_id) REFERENCES paperboat.session_recordings(id) ON DELETE CASCADE;

ALTER TABLE paperboat.recording_shares ADD CONSTRAINT recording_shares_created_by_fkey
    FOREIGN KEY (created_by) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.managed_host_usage ADD CONSTRAINT managed_host_usage_node_id_fkey
    FOREIGN KEY (node_id) REFERENCES paperboat.control_tunnel_nodes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_leases ADD CONSTRAINT tunnel_leases_tunnel_id_fkey
    FOREIGN KEY (tunnel_id) REFERENCES paperboat.tunnels(id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED;

ALTER TABLE paperboat.tunnel_leases ADD CONSTRAINT tunnel_leases_owner_machine_id_fkey
    FOREIGN KEY (owner_machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.lazy_activations ADD CONSTRAINT lazy_activations_tunnel_id_fkey
    FOREIGN KEY (tunnel_id) REFERENCES paperboat.tunnels(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_config_repositories ADD CONSTRAINT team_config_repositories_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_config_repositories ADD CONSTRAINT team_config_repositories_connected_by_fkey
    FOREIGN KEY (connected_by) REFERENCES paperboat.users(id) ON DELETE SET NULL;

ALTER TABLE paperboat.github_accounts ADD CONSTRAINT github_accounts_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.selfhost_join_tokens ADD CONSTRAINT selfhost_join_tokens_created_by_fkey
    FOREIGN KEY (created_by) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.selfhost_join_tokens ADD CONSTRAINT selfhost_join_tokens_server_id_fkey
    FOREIGN KEY (server_id) REFERENCES paperboat.selfhost_servers(server_id) ON DELETE CASCADE;

ALTER TABLE paperboat.selfhost_installations ADD CONSTRAINT selfhost_installations_server
    FOREIGN KEY (server_id) REFERENCES paperboat.selfhost_servers(server_id) ON DELETE SET NULL;

ALTER TABLE paperboat.installation_join_codes ADD CONSTRAINT installation_join_codes_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.installation_machines(machine_id) ON DELETE CASCADE;

ALTER TABLE paperboat.installation_certificates ADD CONSTRAINT installation_certificates_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.installation_machines(machine_id) ON DELETE CASCADE;

ALTER TABLE paperboat.personal_buckets ADD CONSTRAINT personal_buckets_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_credentials ADD CONSTRAINT user_credentials_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_totp ADD CONSTRAINT user_totp_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_recovery_codes ADD CONSTRAINT user_recovery_codes_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.sign_in_provider_trips ADD CONSTRAINT sign_in_provider_trips_provider_id_fkey
    FOREIGN KEY (provider_id) REFERENCES paperboat.sign_in_providers(id) ON DELETE CASCADE;

ALTER TABLE paperboat.sign_in_provider_trips ADD CONSTRAINT sign_in_provider_trips_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.pending_sign_ins ADD CONSTRAINT pending_sign_ins_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.sign_in_links ADD CONSTRAINT sign_in_links_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.sign_in_links ADD CONSTRAINT sign_in_links_invitation_id_fkey
    FOREIGN KEY (invitation_id) REFERENCES paperboat.team_invitations(invitation_id) ON DELETE CASCADE;

ALTER TABLE paperboat.operator_accounts ADD CONSTRAINT operator_accounts_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id);

ALTER TABLE paperboat.agent_consents ADD CONSTRAINT agent_consents_client_id_fkey
    FOREIGN KEY (client_id) REFERENCES paperboat.agent_clients(client_id) ON DELETE CASCADE;

ALTER TABLE paperboat.agent_consents ADD CONSTRAINT agent_consents_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.agent_tokens ADD CONSTRAINT agent_tokens_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.agent_tokens ADD CONSTRAINT agent_tokens_client_id_fkey
    FOREIGN KEY (client_id) REFERENCES paperboat.agent_clients(client_id) ON DELETE CASCADE;

ALTER TABLE paperboat.selfhost_server_accounts ADD CONSTRAINT selfhost_server_accounts_server_id_fkey
    FOREIGN KEY (server_id) REFERENCES paperboat.selfhost_servers(server_id) ON DELETE CASCADE;

ALTER TABLE paperboat.selfhost_share_codes ADD CONSTRAINT selfhost_share_codes_server_id_fkey
    FOREIGN KEY (server_id) REFERENCES paperboat.selfhost_servers(server_id) ON DELETE CASCADE;

ALTER TABLE paperboat.selfhost_share_codes ADD CONSTRAINT selfhost_share_codes_created_by_fkey
    FOREIGN KEY (created_by) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.installation_update_steps ADD CONSTRAINT installation_update_steps_run_id_fkey
    FOREIGN KEY (run_id) REFERENCES paperboat.installation_updates(run_id) ON DELETE CASCADE;

ALTER TABLE paperboat.installation_update_reports ADD CONSTRAINT installation_update_reports_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.installation_machines(machine_id) ON DELETE CASCADE;

ALTER TABLE paperboat.selfhost_join_tokens ADD CONSTRAINT selfhost_join_tokens_operator
    FOREIGN KEY (operator_id) REFERENCES paperboat.operator_accounts(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_sign_ins ADD CONSTRAINT machine_sign_ins_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_sign_ins ADD CONSTRAINT machine_sign_ins_session_id_fkey
    FOREIGN KEY (session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.workspace_names ADD CONSTRAINT workspace_names_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.workspace_names ADD CONSTRAINT workspace_names_service_id_fkey
    FOREIGN KEY (service_id) REFERENCES paperboat.machine_port_names(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_port_names ADD CONSTRAINT machine_port_names_device_fkey
    FOREIGN KEY (device_id) REFERENCES paperboat.machine_port_names(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_port_names ADD CONSTRAINT machine_port_names_network_fkey
    FOREIGN KEY (network_id) REFERENCES paperboat.machine_port_names(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_relay_silence ADD CONSTRAINT machine_relay_silence_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_service_former_targets ADD CONSTRAINT machine_service_former_targets_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.api_token_refusals ADD CONSTRAINT api_token_refusals_token_id_fkey
    FOREIGN KEY (token_id) REFERENCES paperboat.api_tokens(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_entry_domains ADD CONSTRAINT tunnel_entry_domains_tunnel_id_fkey
    FOREIGN KEY (tunnel_id) REFERENCES paperboat.tunnels(id) ON DELETE CASCADE;

ALTER TABLE paperboat.tunnel_entry_domains ADD CONSTRAINT tunnel_entry_domains_domain_id_fkey
    FOREIGN KEY (domain_id) REFERENCES paperboat.workspace_domains(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_exit_offers ADD CONSTRAINT machine_exit_offers_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.machine_exit_offers ADD CONSTRAINT machine_exit_offers_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.recipe_tunnels ADD CONSTRAINT recipe_tunnels_tunnel_id_fkey
    FOREIGN KEY (tunnel_id) REFERENCES paperboat.tunnels(id) ON DELETE CASCADE;

ALTER TABLE paperboat.recipe_tunnels ADD CONSTRAINT recipe_tunnels_recipe_id_fkey
    FOREIGN KEY (recipe_id) REFERENCES paperboat.recipes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_config_syncs ADD CONSTRAINT team_config_syncs_machine_id_fkey
    FOREIGN KEY (machine_id) REFERENCES paperboat.user_machines(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_config_syncs ADD CONSTRAINT team_config_syncs_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_config_syncs ADD CONSTRAINT team_config_syncs_owner_account_fkey
    FOREIGN KEY (owner_account) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_config_syncs ADD CONSTRAINT team_config_syncs_repository_id_fkey
    FOREIGN KEY (repository_id) REFERENCES paperboat.control_config_repositories(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_pairings ADD CONSTRAINT user_machine_pairings_recipe_id_fkey
    FOREIGN KEY (recipe_id) REFERENCES paperboat.recipes(id) ON DELETE CASCADE;

ALTER TABLE paperboat.user_machine_pairings ADD CONSTRAINT user_machine_pairings_api_token_id_fkey
    FOREIGN KEY (api_token_id) REFERENCES paperboat.api_tokens(id) ON DELETE CASCADE;

ALTER TABLE paperboat.sign_in_passkeys ADD CONSTRAINT sign_in_passkeys_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES paperboat.users(id) ON DELETE CASCADE;

ALTER TABLE paperboat.sign_in_passkeys ADD CONSTRAINT sign_in_passkeys_operator_id_fkey
    FOREIGN KEY (operator_id) REFERENCES paperboat.operator_accounts(id) ON DELETE CASCADE;

ALTER TABLE paperboat.environment_vault_passkeys ADD CONSTRAINT environment_vault_passkeys_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES paperboat.environment_password_vaults(account_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_setup_sessions ADD CONSTRAINT team_setup_sessions_link_id_fkey
    FOREIGN KEY (link_id) REFERENCES paperboat.team_setup_links(id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_agents ADD CONSTRAINT team_agents_consent_id_fkey
    FOREIGN KEY (consent_id) REFERENCES paperboat.mcp_authorizations(consent_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_scim_tokens ADD CONSTRAINT team_scim_tokens_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.team_scim(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_scim_users ADD CONSTRAINT team_scim_users_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.team_scim(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_scim_groups ADD CONSTRAINT team_scim_groups_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.team_scim(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_scim_members ADD CONSTRAINT team_scim_members_team_id_group_id_fkey
    FOREIGN KEY (team_id, group_id) REFERENCES paperboat.team_scim_groups(team_id, id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_scim_members ADD CONSTRAINT team_scim_members_team_id_user_id_fkey
    FOREIGN KEY (team_id, user_id) REFERENCES paperboat.team_scim_users(team_id, id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_scim_expected ADD CONSTRAINT team_scim_expected_team_id_group_id_fkey
    FOREIGN KEY (team_id, group_id) REFERENCES paperboat.team_scim_groups(team_id, id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_directory_removed ADD CONSTRAINT team_directory_removed_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.team_scim(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.team_google_directory ADD CONSTRAINT team_google_directory_team_id_fkey
    FOREIGN KEY (team_id) REFERENCES paperboat.team_scim(team_id) ON DELETE CASCADE;

ALTER TABLE paperboat.browser_terminal_tickets ADD CONSTRAINT browser_terminal_tickets_cli_client_session_id_fkey
    FOREIGN KEY (cli_client_session_id) REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE;

ALTER TABLE paperboat.operator_bell_reads ADD CONSTRAINT operator_bell_reads_operator_id_fkey
    FOREIGN KEY (operator_id) REFERENCES paperboat.operator_accounts(id) ON DELETE CASCADE;

-- +goose StatementEnd
