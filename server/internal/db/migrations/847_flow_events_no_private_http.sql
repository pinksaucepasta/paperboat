-- +goose Up
-- No stream was ever private_http: private access to a tunnel goes through the edge. Validated by 848.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.flow_events
 DROP CONSTRAINT flow_events_consumer_check,
 ADD CONSTRAINT flow_events_consumer_check CHECK (consumer IN ('terminal','exec','ssh','file_transfer','private_tcp','private_udp','inspector','recording','config_compare','unknown')) NOT VALID;

-- +goose Down
-- Forward only.
