-- +goose Up
-- Machine addresses move to their own block of each account's 127.100/16 (user decision 2026-12-11):
-- 127.100.0.0/24 is for Paperboat's local services (127.100.0.1 is the browser gateway), 127.100.1.1 .. 127.100.127.254
-- are machines (slots 257..32766, last octet 1..254), and 127.100.128.0/17 is kept for agentless devices. The check is
-- NOT VALID: new rows must use the block at once, 566 moves the rows outside it and 567 validates. The allocator starts
-- at slot 257 and stops at 32766; otherwise it is 199's.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.control_sync_leases DROP CONSTRAINT control_sync_leases_address_slot_check,
 ADD CONSTRAINT control_sync_leases_address_slot_check
  CHECK (address_slot BETWEEN 257 AND 32766 AND address_slot % 256 BETWEEN 1 AND 254) NOT VALID;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.ensure_machine_address_leases(account text, machine_ids text[])
    RETURNS TABLE(leased_machine text, leased_slot integer) LANGUAGE plpgsql AS $$
DECLARE
 missing text[];
 free integer[];
BEGIN
 PERFORM pg_advisory_xact_lock(hashtextextended('machine_address:' || account, 0));
 missing := ARRAY(SELECT m.id FROM paperboat.user_machines m WHERE m.id = ANY (machine_ids)
   AND NOT EXISTS (SELECT 1 FROM paperboat.control_sync_leases l WHERE l.account_id = account AND l.machine_id = m.id) ORDER BY m.id);
 IF cardinality(missing) > 0 THEN
  -- The lowest free slots lie below the highest one in use plus what is needed (two numbers per 256 are never
  -- leased); scanning the whole block for every pairing cost 24 ms under the account's lock.
  free := ARRAY(SELECT s FROM generate_series(257, least(32766, (SELECT coalesce(max(l.address_slot), 256) FROM paperboat.control_sync_leases l
      WHERE l.account_id = account) + 2 * cardinality(missing) + 4)) s WHERE s % 256 BETWEEN 1 AND 254
    AND NOT EXISTS (SELECT 1 FROM paperboat.control_sync_leases l WHERE l.account_id = account AND l.address_slot = s)
    ORDER BY s LIMIT cardinality(missing));
  IF cardinality(free) < cardinality(missing) THEN
   RAISE EXCEPTION 'machine address pool of the account is exhausted' USING ERRCODE = '54000';
  END IF;
  INSERT INTO paperboat.control_sync_leases(account_id, machine_id, address_slot)
   SELECT account, missing[i], free[i] FROM generate_subscripts(missing, 1) i;
 END IF;
 RETURN QUERY SELECT l.machine_id, l.address_slot FROM paperboat.control_sync_leases l
  WHERE l.account_id = account AND l.machine_id = ANY (machine_ids);
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
