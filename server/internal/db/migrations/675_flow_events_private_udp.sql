-- +goose Up
-- The flow log names private UDP as what it is. Validated by 676.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.flow_events
 DROP CONSTRAINT flow_events_consumer_check,
 ADD CONSTRAINT flow_events_consumer_check CHECK (consumer IN ('terminal','exec','ssh','file_transfer','private_tcp','private_udp','private_http','inspector','recording','config_compare','unknown')) NOT VALID;

-- +goose Down
-- Forward only.
