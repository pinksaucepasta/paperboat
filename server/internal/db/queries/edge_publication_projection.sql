-- name: ListEdgeDNSPublicationResourcesV1 :many
-- Edge owners whose DNS records are still to be withdrawn (managed names are covered by wildcards).
SELECT owner_id AS id, max(resource_generation)::bigint AS generation FROM edge_dns_publications
WHERE (state<>'verified' OR desired_addresses<>'[]'::jsonb OR provider_records<>'[]'::jsonb)
 AND owner_id NOT LIKE 'server_region:%' -- regional server-node names are published by servernodes.RegionalDNS
 AND owner_id NOT LIKE 'selfhost_node:%' -- paired nodes' own names are published by selfhost.NodeNames
 AND owner_id NOT LIKE 'selfhost_node_tunnel:%' -- and their carrier-tunnel names
 AND owner_id NOT LIKE 'edge_wildcard:%' -- the managed wildcard names are published by the app's edge wildcard sync
 AND owner_id NOT LIKE 'tunnel_region:%' -- the regions of TCP and UDP tunnels are published by selfhost.NodeNames
 AND owner_id NOT LIKE 'installation_part:%' -- and so are the names of the installation's own parts
 AND owner_id NOT LIKE 'local_access:%' -- and the wildcard of its private names
 AND owner_id > sqlc.arg(after_id)::text
GROUP BY owner_id ORDER BY owner_id LIMIT sqlc.arg(batch_size);
