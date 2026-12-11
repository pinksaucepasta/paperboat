-- +goose Up
-- Leases outside the machine block (565) get new slots from the allocator, one account at a time (a few test
-- machines pre-launch). The insert publishes the account's inventory, so daemons pick up the new address.
-- +goose StatementBegin
DO $$
DECLARE
 acct text;
 ids text[];
BEGIN
 FOR acct, ids IN SELECT account_id, array_agg(machine_id) FROM paperboat.control_sync_leases
   WHERE NOT (address_slot BETWEEN 257 AND 32766 AND address_slot % 256 BETWEEN 1 AND 254) GROUP BY account_id LOOP
  DELETE FROM paperboat.control_sync_leases WHERE account_id = acct AND machine_id = ANY (ids);
  PERFORM paperboat.ensure_machine_address_leases(acct, ids);
 END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
