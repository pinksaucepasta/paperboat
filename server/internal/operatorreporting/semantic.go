package operatorreporting

import (
	"regexp"
	"strings"
)

// Provider-derived tags reach the admin API only when they are in these fixed sets.
var components = map[string]bool{"paperboat-server": true, "paperboat-cli": true, "paperboat-daemon": true, "paperboat-relay": true, "paperboat-edge": true}
var semanticStages = tokenSet(`http_handler panic service authorize retry handler worker_machines worker_config_warnings worker_config_revocation worker_preview_leases worker_tunnel_expiry worker_connector_rotation worker_connector_drain worker_preview_outbox worker_team_retention worker_transactional_mail worker_team_entitlements worker_team_billing worker_team_inbox worker_edge_assignments worker_machine_events worker_peer_policy worker_edge_sets worker_peer_endpoints worker_stale_nodes worker_edge_dns worker_diagnostic_uploads worker_certificates worker_platform_certificates`)
var semanticCodes = tokenSet(`internal_error timeout panic service_failure http_server_failed worker_failed worker_panic operation_succeeded operation_failed operation_rejected operation_canceled state_changed ready stopped start_failed start_canceled start_deadline shutdown_failed shutdown_canceled shutdown_deadline rollback_failed rollback_canceled rollback_deadline route_state route_stale lifecycle_state ok internal invalid unauthorized capacity unavailable shutdown recovered`)

func tokenSet(values string) map[string]bool {
	out := map[string]bool{}
	for _, v := range strings.Fields(values) {
		out[v] = true
	}
	return out
}
func safeSemantic(value string, allowed map[string]bool) string {
	value = boundedToken(value, 128)
	if !allowed[value] {
		return ""
	}
	return value
}

var fleetRegionPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)
var fleetInstancePattern = regexp.MustCompile(`^slot-(0[1-9]|[1-5][0-9]|6[0-4])$`)

func validFleet(region, instance string) bool {
	return region == "" && instance == "" || fleetRegionPattern.MatchString(region) && fleetInstancePattern.MatchString(instance)
}
func safeFleet(region, instance string) (string, string) {
	if validFleet(region, instance) {
		return region, instance
	}
	return "", ""
}
