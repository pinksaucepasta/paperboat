-- +goose Up
-- The previews topic of a lease moves for the owner machine only, which alone reads it (carrier attachment and lease
-- observer). machine_services, inventory, peer_network and private_routes stay audience-wide.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_machine_preview() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(ARRAY[NEW.owner_machine_id], 'previews');
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_machine_preview() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_account_topic(paperboat.machine_audience_accounts(NEW.owner_machine_id), 'previews');
  RETURN NEW;
END $$;
-- +goose StatementEnd
