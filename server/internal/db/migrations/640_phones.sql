-- +goose Up
-- small-table: both tables are created here, so they are empty while their indexes are built, and their foreign keys
-- take only brief share locks on the parents.
-- A phone is a machine: its id is a machine id that lasts as long as the app's installation and the account, over
-- sign-outs, sign-ins and updates (as a Tailscale node keeps its id while its node key changes). session_id is its
-- latest sign-in. The id names the phone and gives no access: only an active sign-in does.
SET lock_timeout = '5s';

CREATE TABLE paperboat.phones (
    id text PRIMARY KEY CHECK (id LIKE 'machine\_%'),
    user_id text NOT NULL REFERENCES paperboat.users(id) ON DELETE CASCADE,
    installation_hash text NOT NULL,
    session_id text UNIQUE REFERENCES paperboat.cli_client_sessions(id) ON DELETE SET NULL,
    name text NOT NULL,
    os text NOT NULL,
    model text,
    os_version text,
    app_version text,
    created_at timestamptz NOT NULL,
    UNIQUE (user_id, installation_hash)
);

-- What waits for a phone, held on a machine until the phone collects it (app_deliveries, by the phone's id).
CREATE TABLE paperboat.phone_deliveries (
    id text PRIMARY KEY,
    user_id text NOT NULL REFERENCES paperboat.users(id) ON DELETE CASCADE,
    phone_id text NOT NULL REFERENCES paperboat.phones(id) ON DELETE CASCADE,
    source_machine_id text NOT NULL REFERENCES paperboat.user_machines(id) ON DELETE CASCADE,
    batch_id text NOT NULL CHECK (octet_length(batch_id) BETWEEN 1 AND 128),
    file_count integer NOT NULL CHECK (file_count BETWEEN 1 AND 10000),
    total_bytes bigint NOT NULL CHECK (total_bytes >= 0),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    UNIQUE (phone_id, source_machine_id, batch_id)
);
CREATE INDEX phone_deliveries_source_machine ON paperboat.phone_deliveries (source_machine_id);
CREATE INDEX phone_deliveries_expiry ON paperboat.phone_deliveries (expires_at);
CREATE INDEX phone_deliveries_user ON paperboat.phone_deliveries (user_id);

-- A send from a phone names the phone as its source (572 looked for its sign-in).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.snapshot_machine_history() RETURNS trigger
LANGUAGE plpgsql SET search_path TO paperboat,pg_catalog AS $$
BEGIN
 IF TG_TABLE_NAME='team_inbox_requests' THEN
  SELECT alias INTO NEW.source_machine_name FROM user_machines WHERE id=NEW.source_machine_id;
  IF NOT FOUND THEN
   SELECT name INTO STRICT NEW.source_machine_name FROM phones
    WHERE id=NEW.source_machine_id AND user_id=NEW.sender_account;
  END IF;
  SELECT alias INTO STRICT NEW.destination_machine_name FROM user_machines WHERE id=NEW.destination_machine_id;
 ELSE
  SELECT user_id,alias INTO STRICT NEW.user_id,NEW.machine_name FROM user_machines WHERE id=NEW.user_machine_id;
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
SET lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.snapshot_machine_history() RETURNS trigger
LANGUAGE plpgsql SET search_path TO paperboat,pg_catalog AS $$
BEGIN
 IF TG_TABLE_NAME='team_inbox_requests' THEN
  SELECT alias INTO NEW.source_machine_name FROM user_machines WHERE id=NEW.source_machine_id;
  IF NOT FOUND THEN
   SELECT client_label INTO STRICT NEW.source_machine_name FROM cli_client_sessions
    WHERE id=NEW.source_machine_id AND user_id=NEW.sender_account AND device_type='app';
  END IF;
  SELECT alias INTO STRICT NEW.destination_machine_name FROM user_machines WHERE id=NEW.destination_machine_id;
 ELSE
  SELECT user_id,alias INTO STRICT NEW.user_id,NEW.machine_name FROM user_machines WHERE id=NEW.user_machine_id;
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
DROP TABLE paperboat.phone_deliveries;
DROP TABLE paperboat.phones;
