-- +goose Up
-- DDL only. A public UDP route is shaped like a public TCP one; public_tcp_listener_id and public_tcp_port are its public
-- listener too. proxy_protocol says whether the machine puts the client's address in front of the packets.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843); -- tunnel_routes triggers lock shared 443 names
ALTER TABLE paperboat.tunnel_routes
    ADD COLUMN proxy_protocol text NOT NULL DEFAULT 'off',
    ADD CONSTRAINT tunnel_routes_proxy_protocol_check CHECK (proxy_protocol = 'off' OR protocol = 'udp' AND proxy_protocol IN ('first', 'every')) NOT VALID,
    DROP CONSTRAINT tunnel_routes_protocol_check,
    ADD CONSTRAINT tunnel_routes_protocol_check CHECK (protocol IN ('http', 'tcp', 'udp', 'tls', 'private_tcp')) NOT VALID,
    DROP CONSTRAINT tunnel_routes_origin_scheme_check,
    ADD CONSTRAINT tunnel_routes_origin_scheme_check CHECK (origin_scheme IN ('http', 'https', 'h2c', 'unix', 'tcp', 'udp') AND (origin_scheme = 'udp') = (protocol = 'udp')) NOT VALID,
    DROP CONSTRAINT tunnel_routes_public_tcp_binding_check,
    ADD CONSTRAINT tunnel_routes_public_tcp_binding_check CHECK (
        CASE WHEN protocol IN ('tcp', 'udp', 'tls') THEN
            public_tcp_listener_id IS NOT NULL AND length(trim(public_tcp_listener_id)) BETWEEN 3 AND 128 AND public_tcp_port IS NOT NULL
            AND CASE WHEN protocol = 'tls' THEN public_tcp_port = 443 AND public_tcp_listener_id = 'listener_tls_443'
                ELSE public_tcp_port BETWEEN 1024 AND 65535 END
            AND match_type = 'managed' AND match_hostname IS NOT NULL AND wildcard_suffix IS NULL
            AND origin_scheme = CASE WHEN protocol = 'udp' THEN 'udp' ELSE 'tcp' END
            AND path_prefix IS NULL AND NOT preserve_host AND host_override IS NULL
        ELSE public_tcp_listener_id IS NULL AND public_tcp_port IS NULL END) NOT VALID;
CREATE UNIQUE INDEX tunnel_routes_public_udp_listener_id ON paperboat.tunnel_routes (public_tcp_listener_id) WHERE protocol = 'udp';
CREATE UNIQUE INDEX tunnel_routes_public_udp_port ON paperboat.tunnel_routes (public_tcp_port) WHERE protocol = 'udp' AND desired_state <> 'deleted';

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.tunnel_public_listener_capacity_guard_v1() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.protocol IN ('tcp','udp') AND (NEW.public_tcp_listener_id IS NULL OR NEW.public_tcp_port IS NULL) THEN
 RAISE EXCEPTION 'public listener capacity is exhausted' USING ERRCODE='23514',CONSTRAINT='tunnel_routes_public_listener_capacity_check';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
