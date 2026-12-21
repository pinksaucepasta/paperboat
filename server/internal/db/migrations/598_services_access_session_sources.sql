-- +goose Up
-- A native private grant to a published LAN service (source lan_service, the service ID) or through an exit node
-- (source exit, the machine ID) is an access session like a machine service one; machine_service_port is the target
-- port. NOT VALID: 600 validates.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.user_machine_access_sessions DROP CONSTRAINT machine_access_session_purpose,
 ADD CONSTRAINT machine_access_session_purpose CHECK (helper_terminal_session_id IS NOT NULL OR helper_file_session_id IS NOT NULL
  OR (machine_service_port IS NOT NULL AND capabilities = ARRAY['private_access'::text]
   AND machine_service_source_kind = ANY (ARRAY['automatic'::text, 'lazy_policy'::text, 'tunnel'::text, 'lan_service'::text, 'exit'::text])
   AND machine_service_source_id IS NOT NULL AND machine_service_source_generation > 0)) NOT VALID;

-- +goose Down
-- Forward only.
