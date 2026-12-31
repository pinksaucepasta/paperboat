-- +goose Up
-- Revoking one account E2EE key fences only the endpoint it belongs to: fencing every endpoint of the account cuts off
-- its other machines. All of them still move to a new configuration generation. A root revocation (account reset)
-- still fences all.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.advance_peer_network_for_account_key() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  UPDATE peer_network_identities n
  SET relay_revocation_generation = CASE WHEN n.endpoint_id = NEW.cli_client_session_id OR n.endpoint_id = NEW.user_machine_id
        THEN n.config_generation + 1 ELSE n.relay_revocation_generation END,
      config_generation = n.config_generation + 1, updated_at = now()
  WHERE n.user_id = NEW.user_id;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.advance_peer_network_for_account_key() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  UPDATE peer_network_identities n
  SET relay_revocation_generation = n.config_generation + 1, config_generation = n.config_generation + 1, updated_at = now()
  WHERE n.user_id = NEW.user_id;
  RETURN NEW;
END $$;
-- +goose StatementEnd
