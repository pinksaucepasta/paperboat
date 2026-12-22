-- +goose Up
-- The machine's UDP ports, beside its TCP ones (services): browsers, names and front desks concern TCP only. An access
-- rule names a port, so it covers both. The topic trigger tells viewers of a change in either list.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_service_snapshots ADD COLUMN udp_services jsonb NOT NULL DEFAULT '[]'::jsonb;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_machine_services_changed() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  changed_machines text[];
BEGIN
  IF TG_OP = 'INSERT' THEN
    changed_machines := ARRAY(SELECT DISTINCT machine_id FROM new_snapshots);
  ELSE
    changed_machines := ARRAY(SELECT DISTINCT c.machine_id FROM (
      SELECT machine_id, services, udp_services FROM new_snapshots EXCEPT SELECT machine_id, services, udp_services FROM old_snapshots) c);
  END IF;
  IF cardinality(changed_machines) > 0 THEN
    PERFORM paperboat.publish_account_topic(paperboat.machines_audience_accounts(changed_machines), 'machine_services');
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
