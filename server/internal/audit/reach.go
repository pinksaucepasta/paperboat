package audit

import (
	"fmt"
	"slices"
)

// ResourceTypes are the kinds of target the database can file under a workspace (the function
// paperboat.snapshot_activity_scope). An event a customer should see is written with one of them; a new one needs its
// rule in a migration and its case in TestEveryCustomerEventReachesALog, or nobody ever sees the event.
var ResourceTypes = []string{
	"account", "account_e2ee_root", "api_token", "billing_workspace", "billing_workspace_operation", "client_session",
	"config_environment", "config_repository", "device_grant", "diagnostic_upload", "environment", "environment_vault",
	"helper", "machine", "machine_access", "machine_service", "machine_ssh_host_key_set", "machine_ssh_target",
	"operation", "pairing", "peer_endpoint_certificate", "peer_endpoint_enrollment", "peer_network_identity",
	"personal_bucket", "personal_inbox", "personal_recording", "private_access", "recipe", "selfhost_installation",
	"support_reference", "team", "terminal_session", "tunnel", "user", "user_machine",
	"user_machine_maintenance_approval", "workspace_domain", "workspace_policy",
}

// reachesALog refuses, under test, a customer's kind of event written so that no log would show it.
func reachesALog(eventType, resourceType string, actor ActorType) error {
	// Staff's export of the whole server's log is about no workspace.
	if Describe(eventType).Area == Operators || actor == ActorAdmin && resourceType == "audit_log" || slices.Contains(ResourceTypes, resourceType) {
		return nil
	}
	return fmt.Errorf("audit event %q: no log shows an event about a %q (server/internal/audit/reach.go)", eventType, resourceType)
}
