-- +goose Up
-- The ENV authority, manifest and transition tables from before password vaults: nothing reads or writes them.
-- Dropping their foreign keys locks users and user_machines for a moment, so the shared lock comes first.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
DROP TABLE paperboat.environment_transition_manifests;
DROP TABLE paperboat.environment_authority_transitions;
DROP TABLE paperboat.environment_authority_heads;
DROP TABLE paperboat.environment_authority_roots;
DROP TABLE paperboat.environment_authorities;
DROP TABLE paperboat.environment_scope_names;
DROP TABLE paperboat.environment_scope_manifests;
DROP TABLE paperboat.environment_scopes;
DROP TABLE paperboat.environment_observations;
DROP TABLE paperboat.environment_host_bootstraps;
DROP TABLE paperboat.environment_key_enrollment_requests;
DROP TABLE paperboat.environment_key_bindings;

-- +goose Down
SELECT 1;
