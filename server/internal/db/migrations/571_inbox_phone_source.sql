-- +goose Up
-- A send may come from the sender's signed-in phone: its source endpoint is the phone's cli session, not a machine
-- row, so the history snapshot names it by the phone's label. Replacing the function takes no table lock.
SET lock_timeout = '5s';

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.snapshot_machine_history() RETURNS trigger
LANGUAGE plpgsql SET search_path TO paperboat,pg_catalog AS $$
BEGIN
 IF TG_TABLE_NAME='team_inbox_requests' THEN
  SELECT alias INTO NEW.source_machine_name FROM user_machines WHERE id=NEW.source_machine_id;
  IF NOT FOUND THEN
   SELECT client_label INTO STRICT NEW.source_machine_name FROM cli_client_sessions
    WHERE id=NEW.source_machine_id AND user_id=NEW.sender_account AND device_type='phone';
  END IF;
  SELECT alias INTO STRICT NEW.destination_machine_name FROM user_machines WHERE id=NEW.destination_machine_id;
 ELSE
  SELECT user_id,alias INTO STRICT NEW.user_id,NEW.machine_name FROM user_machines WHERE id=NEW.user_machine_id;
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.snapshot_machine_history() RETURNS trigger
LANGUAGE plpgsql SET search_path TO paperboat,pg_catalog AS $$
BEGIN
 IF TG_TABLE_NAME='team_inbox_requests' THEN
  SELECT alias INTO STRICT NEW.source_machine_name FROM user_machines WHERE id=NEW.source_machine_id;
  SELECT alias INTO STRICT NEW.destination_machine_name FROM user_machines WHERE id=NEW.destination_machine_id;
 ELSE
  SELECT user_id,alias INTO STRICT NEW.user_id,NEW.machine_name FROM user_machines WHERE id=NEW.user_machine_id;
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
