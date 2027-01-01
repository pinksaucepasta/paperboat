-- +goose Up
-- The network log names exit node traffic and the console's files channel as kinds of their own, and says why the
-- server refused: the port, the team's switch, an API token's scope or a recipe's reach. Validated by 1191.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.flow_events
 DROP CONSTRAINT flow_events_consumer_check,
 ADD CONSTRAINT flow_events_consumer_check CHECK (consumer IN ('terminal','exec','ssh','file_transfer','private_tcp','private_udp','inspector','recording','config_compare','exit_node','files','unknown')) NOT VALID,
 DROP CONSTRAINT flow_events_reason_check,
 ADD CONSTRAINT flow_events_reason_check CHECK (reason IN ('header_invalid','deadline_passed','credential','scope','unavailable','login_not_allowed','revoked','policy','machine_not_in_workspace','team_sso_required','port_not_allowed','private_access_off','outside_token_scope','outside_recipe_reach')) NOT VALID;

-- +goose Down
-- Forward only.
