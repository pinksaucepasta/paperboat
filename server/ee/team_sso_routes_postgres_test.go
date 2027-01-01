package ee

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/ee/legalconsent"
	"github.com/pinksaucepasta/paperboat/server/ee/settings"
	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

const (
	ssoTeam, ssoBoss, ssoAdmin = "sso-walk", "ssowalk_boss", "ssowalk_admin"
	ssoMachine, ssoTerminal    = "ssowalk_machine", "ssowalk_terminal"
	// ssoOwnMachine is the admin's own computer, which they brought into the team.
	ssoOwnMachine                 = "ssowalk_brought"
	ssoTunnel, ssoDomain          = "ssowalk_tunnel", "wsd_ssowalk1"
	ssoRecording                  = "rec_00000000-0000-4000-8000-0000000000f1"
	ssoSessionKey, ssoClientToken = "sso-walk-session-key", "sso-walk-client-token"
)

// ssoOpenRoutes answer a member whose SSO sign-in is due, each for the reason given, and give nothing of the team's away.
var ssoOpenRoutes = map[string]string{
	"GET /v1/teams":                      "that the sign-in is due is seen here",
	"GET /v1/workspaces":                 "that the sign-in is due is seen here",
	"GET /v1/team-invitations":           "one's own invitations",
	"GET /v1/machine-services":           "leaves the team's machines out",
	"GET /v1/lazy-policies":              "one's own machines",
	"GET /v1/private-names/{name}":       "says whether a name is a private one, to anybody",
	"POST /v1/terminal-sessions/details": "leaves the team's terminals out",
	"POST /v1/machines/setup":            "one's own computer in Personal, whatever the workspace",
	"PUT /v1/machines/{machine_id}/config-assignment/team-request": "one's own answer about one's own computer; a request that needs the sign-in is not shown",
	"DELETE /v1/inspector/credentials/{credential_id}":             "giving one's own credential back",
	"DELETE /v1/machines/{machine_id}":                             "removing a machine",
	"POST /v1/machines/{machine_id}/disconnect":                    "disconnecting a machine",
	"POST /v1/machine-enrollments/{enrollment_id}/cancel":          "taking an install line back",
	"POST /v1/auth/device/requests/{user_code}/deny":               "refusing a sign-in of one's own",
	"POST /v1/team-invitations/{invitation_id}/accept":             "one's own invitation",
	"POST /v1/team-invitations/{invitation_id}/decline":            "one's own invitation",
	"GET /v1/machines/events":                                      "only says that one's list changed",
	"POST /v1/machines/{machine_id}/replace":                       "removing the old record of one's own computer",
	"DELETE /v1/config-repositories/{repository_id}":               "taking a repository off one's own list",
	"GET /v1/team-inbox/policy":                                    ssoInboxOwn,
	"PUT /v1/team-inbox/policy":                                    ssoInboxOwn,
	"GET /v1/team-inbox/manifest-grants":                           ssoInboxList,
	"GET /v1/team-inbox/requests":                                  ssoInboxList,
	"POST /v1/teams":                                               "a new team of one's own",
	"POST /v1/team-inbox/requests/{request_id}/cancel":             "taking a send of one's own back",
}

const (
	ssoInboxOwn = "one's own setting for every team"
	// With the team selected it is the team's list and refused; the walk below asks for both.
	ssoInboxList = "leaves the team's requests out where the team is not selected"
	ssoOwnVault  = "one's own ENV vault, which no team is a workspace of"
	ssoOwn       = "the account's own"
	ssoPublic    = "asks nobody to sign in"
	ssoSignIn    = "signing in"
	ssoMachines  = "a machine or a server asks with its own key"
	ssoOperator  = "an operator's sign-in"
	ssoLink      = "whoever has the link or the code comes in, a member or not"
)

// ssoElsewhere are the routes that have nothing of a team's, by name or by the start of their path, and are not walked.
var ssoElsewhere = map[string]string{
	"/.well-known/": ssoPublic, "/healthz": ssoPublic, "/readyz": ssoPublic, "/metrics": ssoPublic, "/tuf/": ssoPublic, "/helper-releases/": ssoPublic, "/selfhost/address": ssoPublic,
	"/v1/abuse-reports": ssoPublic, "/v1/announcements": ssoPublic, "/v1/client": ssoPublic, "/v1/schemas/": ssoPublic, "/v1/server-version": ssoPublic, "/v1/support/": ssoPublic,
	"/v1/team-roles": ssoPublic, "/v1/trust/": ssoPublic, "/v1/test-fixtures/": ssoPublic, "/v1/webhooks/": ssoPublic, "GET /v1/edges": ssoPublic, "GET /v1/relays": ssoPublic,
	"/oauth2/": ssoSignIn, "/v1/auth/": ssoSignIn, "/v1/browser-access/i": ssoSignIn,
	"/v1/operator/": ssoOperator, "/v1/operations/status/nodes": ssoOperator,
	"/v1/account": ssoOwn, "/v1/me": ssoOwn, "/v1/e2ee/": ssoOwn, "/v1/endpoints/": ssoOwn, "/v1/github/": ssoOwn, "/v1/mcp-": ssoOwn, "/v1/peer-": ssoOwn,
	"/v1/billing/workspaces/personal": ssoOwn, "/v1/diagnostic-upload-intents": ssoOwn, "/v1/error-reports": ssoOwn, "/v1/transfer-destination-default": ssoOwn, "/v1/apps/{app_id}/device": ssoOwn, "/v1/apps/{app_id}/deliveries": ssoOwn, "GET /v1/selfhost/ports": ssoPublic, "/v1/app-deliveries": ssoOwn,
	"/v1/file-transfer-sessions/release": ssoOwn, "/v1/operation-access-sessions/release": ssoOwn,
	"/v1/environment-vault": ssoOwnVault, "/v1/environment/grants": ssoOwnVault, "GET /v1/environment/scopes": ssoOwnVault, "POST /v1/environment/teams": ssoOwnVault,
	"/v1/environment/users/": ssoOwnVault, "/v1/environment/rotate-personal": ssoOwnVault,
	"/v1/recording-shares/": ssoLink, "/v1/setup-link": ssoLink, "POST /v1/terminal-sessions/{session_id}/code-join": ssoLink, "POST /v1/terminal-sessions/{session_id}/guest-browser-ticket": ssoLink,
	"/v1/config/": ssoMachines, "/v1/edge/": ssoMachines, "/v1/nodes/": ssoMachines, "/v1/relay/": ssoMachines, "/v1/runtime": ssoMachines, "/v1/helper-": ssoMachines, "/v1/machine/": ssoMachines,
	"/v1/machine-control-": ssoMachines, "/v1/machine-events/": ssoMachines, "/v1/machine-installation-failures": ssoMachines, "/v1/machine-peer-": ssoMachines, "/v1/machine-recipe": ssoMachines,
	"/v1/recipe-machine": ssoMachines, "/v1/usage/native": ssoMachines, "/v1/private-access/routes": ssoMachines, "/v1/inspector/a": ssoMachines, "/v1/machines/{id}/": ssoMachines,
	"/v1/environment/hosts/": ssoMachines, "GET /v1/environment/layers/{machine_id}/records": ssoMachines, "POST /v1/machines/{machine_id}/ssh-user-cas": ssoMachines,
	"PUT /v1/machines/{machine_id}/ssh-host-keys": ssoMachines, "PUT /v1/machines/{machine_id}/network-latency": ssoMachines, "POST /v1/tunnels": ssoMachines, "POST /v1/tunnel-lease-renewals": ssoMachines,
	"POST /v1/machines/{machine_id}/control-credentials": ssoMachines, "/v1/machines/pairings": ssoMachines, "/v1/selfhost/installation/": ssoMachines, "POST /v1/selfhost/join": ssoMachines, "/v1/selfhost/port-": ssoMachines,
	"/v1/selfhost/runtime-readiness": ssoMachines, "/v1/selfhost/update/": ssoMachines,
}

// ssoInWorkspace are found only in the workspace that has them: without one they are nobody's.
var ssoInWorkspace = map[string]bool{
	"GET /v1/domains/{domain_id}": true, "DELETE /v1/domains/{domain_id}": true, "POST /v1/domains/{domain_id}/check": true,
	"GET /v1/environment/scopes/{kind}/{owner_id}": true, "PUT /v1/environment/scopes/{kind}/{owner_id}": true,
	"GET /v1/environment/scopes/{owner_kind}/{owner_id}/records": true, "PUT /v1/environment/scopes/{owner_kind}/{owner_id}/records": true,
	"GET /v1/environment/scopes/{owner_kind}/{owner_id}/records/{record_id}": true,
	"POST /v1/team-inbox/files": true, // of the account's own list it leaves the team's requests out
}

// ssoWalked are walked although the start of their path is in ssoElsewhere.
var ssoWalked = map[string]bool{"POST /v1/auth/device/requests/{user_code}/approve": true, "POST /v1/auth/device/requests/{user_code}/deny": true}

// ssoQueries are what a route asks for besides the workspace.
func ssoQueries() map[string]string {
	now := time.Now().UTC().Truncate(time.Hour)
	return map[string]string{
		"GET /v1/activity/export":                                  "format=csv",
		"GET /v1/flows/export":                                     "format=csv",
		"GET /v1/environment/layers":                               "workspace_id=" + ssoTeam + "&owner_kind=team&owner_id=" + ssoTeam,
		"GET /v1/environment/layers/{machine_id}":                  "workspace_id=" + ssoTeam,
		"PUT /v1/environment/layers/{machine_id}":                  "workspace_id=" + ssoTeam,
		"GET /v1/environment/scopes/{kind}/{owner_id}":             "workspace_id=" + ssoTeam,
		"PUT /v1/environment/scopes/{kind}/{owner_id}":             "workspace_id=" + ssoTeam,
		"GET /v1/machines/{machine_id}/ssh-host-keys":              "machine_generation=1",
		"GET /v1/machines/{machine_id}/ssh-target":                 "machine_generation=1",
		"GET /v1/usage":                                            "start=" + now.Add(-time.Hour).Format(time.RFC3339) + "&end=" + now.Format(time.RFC3339),
		"DELETE /v1/machines/{machine_id}/config-assignment":       "expected_version=1",
		"GET /v1/search":                                           "q=box",
		"GET /v1/billing/workspaces/teams/{team_id}/seats/preview": "quantity=2",
		"GET /v1/team-inbox/send-mode":                             "source_machine_id=ssowalk_own&destination_machine_id=" + ssoMachine,
		"GET /v1/team-inbox/holders":                               "source_machine_id=ssowalk_own&destination_machine_id=" + ssoMachine,
		"GET /v1/team-inbox/manifest-grants":                       "request_id=ssowalk_request",
		"GET /v1/tunnels/subdomain-availability":                   "subdomain=walk&protocol=http",
		"GET /v1/tunnels/{tunnel_id}/subdomain-availability":       "subdomain=walk",
	}
}

// ssoBodies are the bodies of the routes that look at their details before they ask who the person is. The other routes
// that take one get {}.
func ssoBodies() map[string]string {
	raw := func(n int) string { return base64.StdEncoding.EncodeToString(make([]byte, n)) }
	const op = `"operation_id":"OPERATION"`
	const browserKey = `"browser_public_key_sha256":"47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU"`
	soon := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	const digest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const change = op + `,"expected_generation":GENERATION`
	const from = rolesOrigin + "/billing"
	pay := `{"product_code":"team-pro","product_version":1,"quantity":1,"success_url":"` + from + `","cancel_url":"` + from + `","terms_version":"` + legalconsent.Version + `"}`
	const source = `"source":"{\"tags\":[\"ci\"]}"`
	grants := `"grants":[{"account_id":"` + ssoAdmin + `","sharing_public_key":"` + raw(hybridkem.PublicKeySize) + `","sealed":"` + raw(recording.SealedBytes) + `"}]`
	return map[string]string{
		"POST /v1/billing/workspaces/teams/{team_id}/checkout":                     `{` + strings.Replace(pay[1:], `"quantity":1,`, "", 1),
		"POST /v1/billing/workspaces/teams/{team_id}/topups":                       pay,
		"POST /v1/billing/workspaces/teams/{team_id}/portal":                       `{"return_url":"` + from + `"}`,
		"POST /v1/billing/workspaces/teams/{team_id}/seats":                        `{"quantity":2,"shown":{}}`,
		"PUT /v1/billing/workspaces/teams/{team_id}/addon":                         `{"addon":"saml","accept_refund_policy":true}`,
		"POST /v1/environment/teams/{team_id}/members":                             `{` + op + `,"account_id":"` + ssoBoss + `","expected_team_generation":1,"expected_membership_generation":1,"grant_envelope":"AA"}`,
		"POST /v1/environment/teams/{team_id}/rotate":                              `{` + op + `,"expected_team_generation":1,"remove_account_ids":[],"scope_envelope":"AA","vault_envelope":"AA","grant_envelopes":[],"records":{"expected_sequence":0,"document_ids":[],"envelopes":[]}}`,
		"PUT /v1/environment/scopes/{kind}/{owner_id}":                             `{` + op + `,"envelope":"AA"}`,
		"PUT /v1/environment/scopes/{owner_kind}/{owner_id}/records":               `{` + op + `,"records":[{"expected_revision":0,"envelope":"AA"}]}`,
		"POST /v1/teams/{team_id}/actions":                                         `{` + change + `,"action":"rename","name":"Renamed"}`,
		"PUT /v1/teams/{team_id}/audit-streams/{kind}":                             `{"url":"https://logs.example.test/in"}`,
		"PUT /v1/teams/{team_id}/bucket":                                           `{"endpoint":"https://s3.example.test","region":"auto","bucket":"team-files","prefix":"","path_style":true,"access_key_id":"AKIAEXAMPLE","secret_access_key":"not-a-secret"}`,
		"POST /v1/teams/{team_id}/grants":                                          `{` + change + `,"account_id":"` + ssoBoss + `","resource_kind":"env","resource_id":"` + ssoTeam + `","permission":"read","active":true}`,
		"PUT /v1/teams/{team_id}/identity/exempt":                                  `{"account_id":"` + ssoAdmin + `","exempt":true}`,
		"PUT /v1/teams/{team_id}/identity/oidc":                                    `{"kind":"other","address":"https://idp.example.test","client_id":"client","client_secret":"not-a-secret"}`,
		"POST /v1/teams/{team_id}/identity/domains":                                `{"domain":"example.test"}`,
		"POST /v1/teams/{team_id}/identity/portal":                                 `{"intent":"sso"}`,
		"POST /v1/teams/{team_id}/identity/setup-link":                             `{"email":""}`,
		"PUT /v1/teams/{team_id}/identity/sso":                                     `{"required":false}`,
		"POST /v1/teams/{team_id}/invitations":                                     `{` + change + `,"email":"new@example.test"}`,
		"POST /v1/teams/{team_id}/invitations/check":                               `{"emails":["new@example.test"]}`,
		"POST /v1/teams/{team_id}/invitations/{invitation_id}/cancel":              `{` + change + `}`,
		"POST /v1/teams/{team_id}/invitations/{invitation_id}/resend":              `{` + op + `}`,
		"POST /v1/teams/{team_id}/machine-access":                                  `{` + change + `,"machine_id":"` + ssoMachine + `","everyone":true,"add":["exec"]}`,
		"POST /v1/teams/{team_id}/machine-grants":                                  `{` + change + `,"machine_id":"` + ssoMachine + `","audience":"all_members","capabilities":["exec"],"active":true}`,
		"POST /v1/teams/{team_id}/machines":                                        `{` + change + `,"machine_id":"` + ssoMachine + `","action":"share"}`,
		"POST /v1/teams/{team_id}/recording-key":                                   `{"key":{"generation":1,"public_key":"` + raw(hybridkem.PublicKeySize) + `","signing_public_key":"` + raw(32) + `"},` + grants + `}`,
		"PUT /v1/teams/{team_id}/recording-key/grants":                             `{"generation":1,` + grants + `}`,
		"POST /v1/teams/{team_id}/resources":                                       `{` + change + `,"resource_kind":"tunnel","resource_id":"` + ssoTunnel + `","active":true}`,
		"POST /v1/selfhost/regions":                                                `{"name":"Asia"}`,
		"PATCH /v1/selfhost/regions/{regionID}":                                    `{"name":"EU"}`,
		"PUT /v1/selfhost/pools/{capability}":                                      `{"mode":"managed-only","installation_ids":[]}`,
		"POST /v1/selfhost/joins":                                                  `{"region":"eu","node_id":"3","name":"Three"}`,
		"PATCH /v1/selfhost/servers/{serverID}":                                    `{"name":"New"}`,
		"POST /v1/selfhost/shared-servers":                                         `{"code":"0000-0000-0000-0000","region":"eu","node_id":"1","name":"Node"}`,
		"POST /v1/selfhost/share-codes/inspect":                                    `{"code":"0000-0000-0000-0000"}`,
		"POST /v1/workspaces/{ws}/api-tokens":                                      `{"name":"ci"}`,
		"POST /v1/workspaces/{ws}/env-vaults":                                      `{"name":"ci","wraps":[{"recipient_kind":"team","recipient_id":"` + ssoTeam + `","wrapped":"` + raw(64) + `"}]}`,
		"POST /v1/workspaces/{ws}/env-vaults/{name}/rekey":                         `{"expected_key_epoch":1,"envelope":"` + raw(64) + `","wraps":[{"recipient_kind":"team","recipient_id":"` + ssoTeam + `","wrapped":"` + raw(64) + `"}],"recipe_wraps":[]}`,
		"PUT /v1/workspaces/{ws}/env-vaults/{name}/values":                         `{"expected_revision":0,"key_epoch":1,"envelope":"` + raw(64) + `"}`,
		"PUT /v1/workspaces/{ws}/machines/{machine}/tags":                          `{"tags":["tag:db"],"expected_version":0}`,
		"PUT /v1/workspaces/{ws}/policy":                                           `{"policy":"{}","expected_version":1}`,
		"POST /v1/workspaces/{ws}/policy/restore":                                  `{"version":1,"expected_version":1}`,
		"POST /v1/workspaces/{ws}/policy/validate":                                 `{"policy":"{}"}`,
		"POST /v1/workspaces/{ws}/recipes":                                         `{"name":"ci",` + source + `,"token_id":"abcdefghij","auth":"` + raw(32) + `","public_key":"` + raw(hybridkem.PublicKeySize) + `"}`,
		"PUT /v1/workspaces/{ws}/recipes/{name}":                                   `{` + source + `}`,
		"POST /v1/workspaces/{ws}/recipes/{name}/rotate":                           `{"auth":"` + raw(32) + `","public_key":"` + raw(hybridkem.PublicKeySize) + `"}`,
		"POST /v1/machines/{machine_id}/terminal-sessions":                         `{"name":"walk"}`,
		"POST /v1/machines/{machine_id}/terminal-sessions/{session_id}/adopt":      `{}`,
		"PATCH /v1/machines/{machine_id}/terminal-sessions/{session_id}":           `{"name":"renamed"}`,
		"POST /v1/auth/device/requests/{user_code}/approve":                        `{"workspace_id":"` + ssoTeam + `"}`,
		"POST /v1/machine-enrollments":                                             `{"workspace":"` + ssoTeam + `"}`,
		"PUT /v1/browser-access/policies/{resource_kind}/{resource_id}":            `{"audience":"owner","expected_generation":1}`,
		"PUT /v1/favorites":                                                        `{"kind":"machine","resource_id":"` + ssoMachine + `","favorite":true}`,
		"POST /v1/services":                                                        `{"machine_id":"` + ssoMachine + `","name":"api","kind":"port","port":8081}`,
		"PATCH /v1/services/{service_id}":                                          `{"name":"web2"}`,
		"POST /v1/services/{service_id}/hosts":                                     `{"ip":"192.0.2.7"}`,
		"POST /v1/domains":                                                         `{"hostname":"new.example.test"}`,
		"POST /v1/apps/{app_id}/deliveries":                                        `{"terminal_session_id":"` + ssoTerminal + `","file_count":1,"declared_bytes":1}`,
		"POST /v1/apps/{app_id}/file-transfer-descriptor":                          `{"source_machine_id":"` + ssoMachine + `","batch_id":"ssowalk_batch","file_count":1,"transfer_mode":"automatic","declared_bytes":1}`,
		"PUT /v1/environment/layers/{machine_id}":                                  `{` + op + `,"envelope":"AA"}`,
		"POST /v1/teams/{team_id}/config-repositories/git":                         `{"external_ref":"https://git.example.test/a.git"}`,
		"POST /v1/teams/{team_id}/config-repositories":                             `{"token":"x"}`,
		"POST /v1/config-repositories":                                             `{"provider":"git","external_ref":"https://git.example.test/a.git"}`,
		"POST /v1/config-repositories/{repository_id}/read-access":                 `{}`,
		"POST /v1/config-sync/environments/{environment_id}/force":                 `{"scope":"config","expected_remote_revision":"a","expected_assignment_version":1,"action":"force_pull","confirmation":"FORCE PULL"}`,
		"PUT /v1/edges/pair":                                                       `{"kind":"managed","primary_region":"eu"}`,
		"POST /v1/inspector/browser-ticket":                                        `{"credential_id":"ssowalk_credential",` + browserKey + `}`,
		"POST /v1/inspector/credentials":                                           `{"resource_kind":"tunnel","resource_id":"` + ssoTunnel + `","route_id":"ssowalk_route","action":"inspect"}`,
		"POST /v1/inspector/credentials/{credential_id}/renew":                     `{"ttl_seconds":60}`,
		"POST /v1/inspector/targets":                                               `{"selector":"` + ssoTunnel + `","action":"inspect"}`,
		"PUT /v1/lazy-policies":                                                    `{"machine_id":"` + ssoOwnMachine + `","target":{"scheme":"http","address":"127.0.0.1:3000"},"access_mode":"private","ownership_mode":"persistent_port","expires_at":"` + soon + `"}`,
		"DELETE /v1/lazy-policies/{policy_id}":                                     `{"expected_generation":1}`,
		"POST /v1/native-private-access/grants":                                    `{` + op + `,"resource_kind":"machine_service","resource_id":"` + ssoMachine + `","route_id":"tcp:8080","protocol":"tcp"}`,
		"POST /v1/machines/setup":                                                  `{"alias":"new-box","platform":"linux","architecture":"amd64","workspace_root":"/workspace","public_identity_key":"` + strings.Repeat("A", 43) + `","runtime_versions":{}}`,
		"PATCH /v1/machines/{machine_id}":                                          `{"alias":"renamed"}`,
		"PUT /v1/machines/{machine_id}/availability-policy":                        `{"expected_version":1,"mode":"keep_awake"}`,
		"POST /v1/machines/{machine_id}/browser-ticket":                            `{` + browserKey + `}`,
		"PUT /v1/machines/{machine_id}/config-assignment":                          `{"mode":"pull_only","pull_repository_id":"ssowalk_repository","expected_version":0,"configuration_revision":"` + digest + `","source":"machine"}`,
		"POST /v1/machines/{machine_id}/config-assignment/approve":                 `{"remote_revision":"` + digest[:40] + `","expected_version":1}`,
		"POST /v1/machines/{machine_id}/config-assignment/consent":                 `{"warning_revision":"config-sync-warning-v1","expected_version":1}`,
		"POST /v1/config-sync/environments/{environment_id}/conflict-resolutions":  `{"path":".bashrc","conflict_revision":"` + digest + `","expected_remote_revision":"a","expected_assignment_version":1,"action":"keep_local"}`,
		"POST /v1/machines/{machine_id}/connection-descriptor":                     `{"source_machine_id":"ssowalk_own"}`,
		"POST /v1/machines/{machine_id}/control-credentials":                       `{` + op + `}`,
		"POST /v1/machines/{machine_id}/discover":                                  `{}`,
		"POST /v1/machines/{machine_id}/events/wait":                               `{"topics":{}}`,
		"POST /v1/machines/{machine_id}/exec-descriptor":                           `{"source_machine_id":"ssowalk_own",` + op + `}`,
		"PUT /v1/machines/{machine_id}/exit-node":                                  `{"offered":true}`,
		"POST /v1/machines/{machine_id}/file-transfer-descriptor":                  `{"source_machine_id":"ssowalk_own","transfer_mode":"automatic","declared_bytes":1}`,
		"PUT /v1/machines/{machine_id}/front-desk":                                 `{"port":8080,"scheme":"http"}`,
		"POST /v1/machines/{machine_id}/inbox/native":                              `{"operation":"list"}`,
		"POST /v1/machines/{machine_id}/inbox/{file_id}/send":                      `{"app_id":"machine_ssowalk_phone"}`,
		"POST /v1/machines/{machine_id}/inbox/share":                               `{"file_ids":["0123456789abcdef"],"expires_at":"` + soon + `"}`,
		"POST /v1/machines/{machine_id}/machine-installations":                     `{"verifier":"` + strings.Repeat("v", 43) + `","public_identity_key":"` + raw(32) + `","installation_generation":1}`,
		"POST /v1/machines/{machine_id}/maintenance-approvals":                     `{"action":"update","target_version":"1.2.3"}`,
		"PUT /v1/machines/{machine_id}/private-access-policy":                      `{"expected_generation":1,"personal_auto_enabled":true}`,
		"POST /v1/machines/{machine_id}/replace":                                   `{"retired_machine_id":"ssowalk_own"}`,
		"POST /v1/machines/{machine_id}/ssh-certificate":                           `{"machine_generation":1,"public_key":"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`,
		"POST /v1/machines/{machine_id}/ssh-descriptor":                            `{"source_machine_id":"ssowalk_own",` + op + `}`,
		"POST /v1/machines/{machine_id}/ssh-host-keys/{set_id}/promote":            `{"machine_generation":1,"expected_fingerprint":"SHA256:` + strings.Repeat("A", 42) + `E"}`,
		"PUT /v1/machines/{machine_id}/ssh-target":                                 `{"machine_generation":1,"os_user":"dev","port":22}`,
		"POST /v1/machines/{machine_id}/tunnels":                                   `{"workspace":"` + ssoTeam + `","name":"new","access_mode":"team","origin":{"scheme":"http","address":"127.0.0.1:3000"}}`,
		"PUT /v1/recordings/{recording_id}/name":                                   `{"name_sealed":"` + raw(64) + `"}`,
		"POST /v1/recordings/{recording_id}/replay":                                `{"cli_client_session_id":"ssowalk_cli"}`,
		"POST /v1/recordings/{recording_id}/share":                                 `{"audience":"public","ttl_seconds":3600,"secret_sealed":"` + raw(recording.KeySealedBytes) + `","key_sealed":"` + raw(60) + `","name_sealed":null}`,
		"PATCH /v1/recordings/{recording_id}/share":                                `{"ttl_seconds":3600}`,
		"POST /v1/sends/prepare":                                                   `{"destination_machine_id":"` + ssoMachine + `","source_machine_id":"ssowalk_own","request_id":"ssowalk_new",` + op + `,"batch_id":"ssowalk_batch","sealed_manifest":"` + raw(80) + `","file_count":1,"total_bytes":1,"declared_bytes":1,"expires_at":"` + soon + `"}`,
		"POST /v1/team-inbox/files":                                                `{"request_ids":["ssowalk_request"]}`,
		"PUT /v1/team-inbox/policy":                                                `{"acceptance":"manual","receipt_email":false,"expected_generation":0}`,
		"POST /v1/team-inbox/requests":                                             `{"request_id":"ssowalk_new",` + op + `,"source_machine_id":"ssowalk_own","destination_machine_id":"` + ssoMachine + `","batch_id":"ssowalk_batch","sealed_manifest":"` + raw(80) + `","file_count":1,"total_bytes":1,"expires_at":"` + soon + `"}`,
		"POST /v1/team-inbox/requests/{request_id}/approve":                        `{"expected_generation":1}`,
		"POST /v1/team-inbox/requests/{request_id}/decline":                        `{"expected_generation":1}`,
		"POST /v1/team-inbox/requests/{request_id}/complete":                       `{"manifest_digest":"` + digest + `"}`,
		"POST /v1/team-inbox/requests/{request_id}/progress":                       `{"transfer_mode":"automatic","transfer_state":"sending","committed_bytes":0}`,
		"POST /v1/terminal-sessions/details":                                       `{"session_ids":["` + ssoTerminal + `"],"source_machine_id":"ssowalk_own"}`,
		"PUT /v1/terminal-sessions/{session_id}/browser-access-policy":             `{"expected_generation":1,"audience":"owner"}`,
		"POST /v1/terminal-sessions/{session_id}/browser-ticket":                   `{` + browserKey + `}`,
		"PUT /v1/terminal-sessions/{session_id}/code-access":                       `{"expected_generation":1,"enabled":true,"role":"viewer","expires_in_seconds":3600}`,
		"POST /v1/terminal-sessions/{session_id}/connection-descriptor":            `{"source_machine_id":"ssowalk_own"}`,
		"POST /v1/terminal-sessions/{session_id}/participants/{account_id}/remove": `{` + op + `,"expected_generation":1}`,
		"PUT /v1/terminal-sessions/{session_id}/participants/{account_id}/role":    `{"role":"viewer"}`,
		"POST /v1/terminal-sessions/{session_id}/sharing":                          `{` + op + `,"expected_generation":1,"team_id":"` + ssoTeam + `","audience":"all_members","role":"viewer","active":true}`,
		"DELETE /v1/terminal-sessions/{session_id}/sharing":                        `{` + op + `,"expected_generation":1}`,
		"PUT /v1/terminal-sessions/{session_id}/transfer-destination":              `{"machine_id":"` + ssoMachine + `"}`,
		"PATCH /v1/tunnels/{tunnel_id}":                                            `{"name":"renamed"}`,
		"POST /v1/tunnels/{tunnel_id}/access-keys":                                 `{"name":"ci"}`,
		"POST /v1/tunnels/{tunnel_id}/domains":                                     `{"hostname":"app.sso-walk.example.test","route_id":"ssowalk_route"}`,
		"PUT /v1/tunnels/{tunnel_id}/ip-rules":                                     `{"allow":["192.0.2.0/24"],"deny":[]}`,
		"POST /v1/tunnels/{tunnel_id}/make-permanent":                              `{"name":"kept"}`,
		"POST /v1/tunnels/{tunnel_id}/routes":                                      `{"name":"api","protocol":"http","host_match":{"type":"managed_exact"},"path_prefix":"/api","origin":{"scheme":"http","address":"127.0.0.1:3001","preserve_host":false}}`,
		"PATCH /v1/tunnels/{tunnel_id}/routes/{route_id}":                          `{"name":"renamed"}`,
	}
}

// ssoRoute is one documented operation: TestOpenAPIMatchesRegisteredRoutes keeps docs/openapi.json complete.
type ssoRoute struct {
	name, method, path string
	body, workspace    bool
	// scope is naming it with scope_kind and scope_id, as the routes of own servers do.
	scope bool
}

func ssoRoutes(t *testing.T) []ssoRoute {
	t.Helper()
	source, err := os.ReadFile("../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	type parameter struct {
		Ref  string `json:"$ref"`
		Name string `json:"name"`
		In   string `json:"in"`
	}
	type operation struct {
		Parameters  []parameter     `json:"parameters"`
		RequestBody json.RawMessage `json:"requestBody"`
		Planned     json.RawMessage `json:"x-planned"`
	}
	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Parameters map[string]parameter `json:"parameters"`
		} `json:"components"`
	}
	if err := json.Unmarshal(source, &doc); err != nil {
		t.Fatal(err)
	}
	var out []ssoRoute
	for path, item := range doc.Paths {
		var shared []parameter
		if raw := item["parameters"]; raw != nil {
			if err := json.Unmarshal(raw, &shared); err != nil {
				t.Fatal(err)
			}
		}
		for _, method := range []string{"get", "post", "put", "patch", "delete"} {
			raw := item[method]
			if raw == nil || strings.HasPrefix(path, "/v1/admin/") { // an operator's page asks an operator's sign-in
				continue
			}
			var op operation
			if err := json.Unmarshal(raw, &op); err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
			if op.Planned != nil {
				continue
			}
			r := ssoRoute{name: strings.ToUpper(method) + " " + path, method: strings.ToUpper(method), path: path, body: op.RequestBody != nil}
			for _, p := range append(shared, op.Parameters...) {
				if p.Ref != "" {
					p = doc.Components.Parameters[p.Ref[strings.LastIndex(p.Ref, "/")+1:]]
				}
				r.workspace = r.workspace || p.In == "query" && p.Name == "workspace"
				r.scope = r.scope || p.In == "query" && p.Name == "scope_kind"
			}
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b ssoRoute) int { return strings.Compare(a.name, b.name) })
	return out
}

// ssoWalk is the hosted server with a team that requires SSO, whose admin has not signed in with it.
type ssoWalk struct {
	t       *testing.T
	server  *app.App
	paths   *strings.Replacer
	bodies  map[string]string
	queries map[string]string
	counter int
}

func newSSOWalk(t *testing.T) *ssoWalk {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to an isolated *_test database")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a refused request reached a provider: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(provider.Close)
	own := settings.New()
	own.Secrets.WorkOSClientID, own.Secrets.WorkOSAPIKey, own.Secrets.StripeAPIKey = "client_walk", "sk_test_walk", "sk_test_walk"
	own.Providers.WorkOS.BaseURL, own.Providers.Stripe.BaseURL = provider.URL, provider.URL
	cfg := config.Default()
	cfg.Database, cfg.Extension = config.Database{Driver: "postgres", DSN: dsn}, own
	cfg.HTTP.BrowserLoginOrigin, cfg.HTTP.AllowedOrigins = rolesOrigin, []string{rolesOrigin}
	cfg.MCP.AuthorizationServer = "https://sign-in.example.test" // or a team's agents are not on this server
	cfg.Secrets.EdgeControlCredential = "sso-walk-edge-credential-0123456789"
	cfg.Secrets.SessionKeys, cfg.Secrets.EncryptionKey = []string{ssoSessionKey}, "sso-walk-encryption-key-0123456789"
	seed, err := db.Open(cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(t.Context(), seed); err != nil {
		t.Fatal(err)
	}
	_ = seed.Close()
	server, err := app.New(app.Options{Edition: Edition(), Config: cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Store().Close() })
	w := &ssoWalk{t: t, server: server, bodies: ssoBodies(), queries: ssoQueries(), paths: strings.NewReplacer("/v1/config-repositories/{repository_id}", "/v1/config-repositories/ssowalk_repository",
		"{team_id}", ssoTeam, "{ws}", ssoTeam, "{owner_id}", ssoTeam, "{owner_kind}", "team", "/scopes/{kind}", "/scopes/team", "/audit-streams/{kind}", "/audit-streams/https",
		"{machine_id}", ssoMachine, "{machine}", ssoMachine, "{session_id}", ssoTerminal, "{invitation_id}", "ssowalk_invitation", "{service_id}", "ssowalk_service", "{route_id}", "ssowalk_route", "{domain_id}", ssoDomain, "{request_id}", "ssowalk_request", "{operation_id}", "ssowalk_operation",
		"{environment_id}", "env_ssowalk", "{enrollment_id}", "ssowalk_enrollment", "{recording_id}", ssoRecording, "{approval_id}", "ssowalk_approval", "{set_id}", "keyset_00000000-0000-4000-8000-000000000001",
		"{file_id}", "ssowalk_file", "{app_id}", "machine_ssowalk_phone", "{user_code}", "WALK2345", "{policy_id}", "ssowalk_policy", "{credential_id}", "ssowalk_credential", "{resource_kind}", "tunnel", "{resource_id}", ssoTunnel, "{key_id}", "ssowalk_key", "{id}", "ssowalk_token", "{account_id}", ssoBoss,
		"{tunnel_id}", ssoTunnel, "{tunnelID}", ssoTunnel, "{regionID}", "eu", "{serverID}", "ssowalk_server", "{installationID}", "ssowalk_installation", "{joinID}", "ssowalk_join",
		"/pools/{capability}", "/pools/tunnel", "{name}", "ci", "{repository_id}", "42", "{record_id}", strings.Repeat("a", 64), "{document_id}", "sha256:"+strings.Repeat("a", 64))}
	hash := func(value string) string { sum := sha256.Sum256([]byte(value)); return hex.EncodeToString(sum[:]) }
	for _, account := range []string{ssoBoss, ssoAdmin} {
		w.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,display_name,email_verified,status) VALUES($1,$1,$1||'@example.test',$1,true,'active')`, account)
	}
	w.exec(`INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at,workos_session_id,workos_access_expires_at) VALUES('session_'||$1,$1,$2,$3,now()+interval '29 days','session_walk',now()+interval '1 day')`, ssoAdmin, hash(ssoAdmin), hash(ssoAdmin+"-csrf"))
	w.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES('ssowalk_cli',$1,'paperboat','walk','desktop','linux',ARRAY['machines:read','machines:connect','account:read','clients:revoke','tunnels:read','tunnels:write'],'active',now(),now())`, ssoAdmin)
	keyed := func(value string) string {
		mac := hmac.New(sha256.New, []byte(ssoSessionKey))
		mac.Write([]byte(value))
		return hex.EncodeToString(mac.Sum(nil))
	}
	w.exec(`INSERT INTO paperboat.cli_access_tokens(token_hash,cli_client_session_id,expires_at,created_at) VALUES($1,'ssowalk_cli',now()+interval '1 day',now())`, keyed(ssoClientToken))
	w.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES('ssowalk_app',$1,'paperboat','phone','app','android',ARRAY['machines:read'],'active',now(),now())`, ssoAdmin)
	w.exec(`INSERT INTO paperboat.phones(id,user_id,installation_hash,session_id,name,os,created_at) VALUES('machine_ssowalk_phone',$1,'walk','ssowalk_app','Pocket','android',now())`, ssoAdmin)
	w.exec(`INSERT INTO paperboat.device_grants(id,client_id,client_label,device_type,os,scopes,device_code_hash,user_code_hash,state,issued_at,expires_at,poll_interval_seconds,next_poll_at,created_network_hash,enroll,requested_workspace)
 VALUES('ssowalk_grant','paperboat','walk','server','linux',ARRAY['machines:read'],'walk',$1,'pending',now(),now()+interval '10 minutes',5,now(),'walk',true,$2)`, keyed("user-code:WALK2345"), ssoTeam)
	w.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, ssoTeam, ssoBoss)
	w.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) SELECT $1,x,1,'admin',true FROM unnest($2::text[]) x`, ssoTeam, []string{ssoBoss, ssoAdmin})
	w.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1::text,$1,'active','team-pro',10,now()-interval '1 hour',now()+interval '1 day')`, ssoTeam)
	w.exec(`INSERT INTO paperboat.user_machines(id,user_id,owner_team_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
 VALUES($1,$2,$3,'env_ssowalk','team-box','linux','amd64','/workspace','online','occupied',true,ARRAY['terminal_host'],ARRAY['terminal_host'])`, ssoMachine, ssoBoss, ssoTeam)
	w.exec(`INSERT INTO paperboat.user_machines(id,user_id,owner_team_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
 VALUES($1,$2,$3,'env_ssowalk_brought','brought-box','linux','amd64','/workspace','online','occupied',true,ARRAY['terminal_host'],ARRAY['terminal_host'])`, ssoOwnMachine, ssoAdmin, ssoTeam)
	for machine, owner := range map[string]string{ssoMachine: ssoBoss, ssoOwnMachine: ssoAdmin} {
		w.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true) ON CONFLICT DO NOTHING`, ssoTeam, machine, owner)
	}
	w.exec(`INSERT INTO paperboat.lazy_access_policies(id,hostname,account_id,environment_id,machine_id,installation_generation,generation,target_scheme,target_address,access_mode,ownership_mode,expires_at)
 SELECT 'ssowalk_policy','walk.example.test',m.user_id,m.environment_id,m.id,m.installation_generation,1,'http','127.0.0.1:3000','private','persistent_port',now()+interval '1 day' FROM paperboat.user_machines m WHERE m.id=$1`, ssoOwnMachine)
	w.exec(`INSERT INTO paperboat.control_config_repositories(id,owner_user_id,provider,external_ref,display_name,external_repository_id,clone_url,default_branch,authorization_ref,credential_capability)
 VALUES('ssowalk_repository',$1,'github','walk','team-dotfiles','42','https://git.example.test/walk.git','main',$2,'team_repository')`, ssoAdmin, ssoTeam)
	w.exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,desired_state,runtime_state,runtime_generation) VALUES($1,$2,$3,$4,'walk','open','running',1)`, ssoTerminal, ssoMachine, ssoAdmin, ssoTeam)
	w.exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,port,machine_id,created_by) VALUES('ssowalk_service','machine',$3,'web',8080,$1,$2)`, ssoMachine, ssoBoss, ssoTeam)
	w.exec(`INSERT INTO paperboat.user_machine_pairings(id,bootstrap_owner_account,operation_id,idempotency_key,bootstrap_token_hash,bootstrap_token_ciphertext,state,installation_state,generation,expires_at,workspace_team_id)
 VALUES('ssowalk_enrollment',$1,'ssowalk_enrollment','ssowalk_enrollment',sha256('walk'),'sealed','awaiting_bootstrap','awaiting_bootstrap',1,now()+interval '1 hour',$2)`, ssoAdmin, ssoTeam)
	w.exec(`INSERT INTO paperboat.session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at,ended_at,state) VALUES($1,$2,$3,'team-box',$4,'rule',1,now(),now(),'ended')`, ssoRecording, ssoTeam, ssoMachine, ssoTerminal)
	w.exec(`INSERT INTO paperboat.workspace_domains(id,account_id,owner_team_id,hostname,challenge_reference,created_by_actor_id) VALUES($1,$2,$3,'sso-walk.example.test','walk',$2)`, ssoDomain, ssoBoss, ssoTeam)
	endpoint := testutil.EndpointID(ssoTunnel)
	w.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
 VALUES('ssowalk_own',$1,'env_ssowalk_own','own-box','linux','amd64','/workspace','online','occupied',true,ARRAY['tunnel_host'],ARRAY['tunnel_host'])`, ssoAdmin)
	w.exec(`INSERT INTO paperboat.tunnels(id,account_id,owner_team_id,name,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$3,'walk','team',$4,$5,'ssowalk_own',$2)`, ssoTunnel, ssoAdmin, ssoTeam, endpoint, "https://"+testutil.EndpointLabel(endpoint)+".example.test")
	w.exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,origin_scheme,origin_address,created_by_actor_id,updated_by_actor_id) VALUES('ssowalk_route',$1,'web','http','catch_all','http','127.0.0.1:3000',$2,$2)`, ssoTunnel, ssoAdmin)
	w.exec(`INSERT INTO paperboat.operations(id,account_id,idempotency_key,request_hash,operation_type,resource_kind,resource_id,correlation_id) VALUES('ssowalk_operation',$1,'ssowalk_operation',sha256('walk'),'route.patch','route','ssowalk_route','walk')`, ssoAdmin)
	w.exec(`INSERT INTO paperboat.inspector_credentials(credential_id,token_hash,account_id,owner_account_id,resource_kind,resource_id,route_id,action,resource_generation,route_generation,target_generation,issued_at,expires_at)
 SELECT 'ssowalk_credential',sha256('walk'),$2,$2,'tunnel',t.id,r.id,'inspect',t.generation,r.generation,r.generation,now(),now()+interval '5 minutes' FROM paperboat.tunnels t JOIN paperboat.tunnel_routes r ON r.tunnel_id=t.id WHERE t.id=$1`, ssoTunnel, ssoAdmin)
	w.exec(`INSERT INTO paperboat.team_inbox_requests(request_id,operation_id,team_id,sender_account,recipient_account,source_machine_id,destination_machine_id,batch_id,manifest_digest,sealed_manifest,file_count,total_bytes,status,decision_kind,policy_generation,expires_at)
 VALUES('ssowalk_request','ssowalk_request',$1,$2,$3,$4,'ssowalk_own','walk',repeat('a',64),decode(repeat('ab',64),'hex'),1,1,'pending','manual',1,now()+interval '1 hour')`, ssoTeam, ssoBoss, ssoAdmin, ssoMachine)
	w.exec(`INSERT INTO paperboat.selfhost_regions(scope_kind,scope_id,slug,display_name) VALUES('team',$1,'eu','Europe')`, ssoTeam)
	w.exec(`INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address) VALUES('ssowalk_server','team',$1,'eu-1','Frankfurt','eu','93.184.216.35')`, ssoTeam)
	w.exec(`INSERT INTO paperboat.selfhost_server_accounts(server_id,scope_kind,scope_id,region,slug) VALUES('ssowalk_server','team',$1,'eu','eu-1') ON CONFLICT DO NOTHING`, ssoTeam)
	w.exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at) VALUES('ssowalk_node','walk','1.0','walk','ready',true,now())`)
	w.exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete,server_id)
 VALUES('ssowalk_installation','ssowalk_node',decode(repeat('ab',32),'hex'),sha256('walk'),'encrypted','walk','tunnel','team',$1,'walk',true,'ssowalk_server')`, ssoTeam)
	w.exec(`INSERT INTO paperboat.selfhost_join_tokens(id,token_hash,scope_kind,scope_id,region,slug,name,created_by,expires_at) VALUES('ssowalk_join',sha256('walk'),'team',$1,'eu','eu-2','Two',$2,now()+interval '1 hour')`, ssoTeam, ssoBoss)
	w.exec(`INSERT INTO paperboat.team_invitations(invitation_id,team_id,recipient_email,created_by,expires_at) VALUES('ssowalk_invitation',$1,'invited@example.test',$2,now()+interval '1 day')`, ssoTeam, ssoBoss)
	w.exec(`INSERT INTO paperboat.environment_vault_teams(team_id,key_epoch) VALUES($1,1)`, ssoTeam)
	w.exec(`INSERT INTO paperboat.environment_vault_team_members(team_id,account_id,grant_epoch) SELECT $1,x,1 FROM unnest($2::text[]) x`, ssoTeam, []string{ssoBoss, ssoAdmin})
	w.exec(`INSERT INTO paperboat.environment_vault_scopes(workspace_id,owner_kind,owner_id,machine_id,key_epoch,revision,document_id,envelope,writer_public) VALUES($1,'team',$1,'',1,1,'sha256:'||repeat('a',64),decode('01','hex'),decode(repeat('13',32),'hex'))`, ssoTeam)
	if err := server.Store().InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		return teams.ApplyENVAccessTx(ctx, tx, cfg.WorkspacePolicy, ssoTeam, "", ssoAdmin, "write")
	}); err != nil {
		t.Fatal(err)
	}
	return w
}

// turnRequest makes the received request a held one the admin sent, and back.
func (w *ssoWalk) turnRequest() {
	w.exec(`UPDATE paperboat.team_inbox_requests SET sender_account=recipient_account,recipient_account=sender_account,
 held_machine_id=CASE WHEN held_machine_id IS NULL THEN 'ssowalk_own' END,stored_prefix=CASE WHEN held_machine_id IS NULL THEN '' END WHERE request_id='ssowalk_request'`)
}

func (w *ssoWalk) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.server.Store().SQL().ExecContext(w.t.Context(), query, args...); err != nil {
		w.t.Errorf("%s: %v", query, err)
	}
}

const ssoRefusal = "403 team_sso_required"

// ssoLeaks are what an answer may not hold of the team's.
var ssoLeaks = []string{ssoMachine, ssoOwnMachine, "brought-box", "ssowalk_policy", "ssowalk_repository", "team-dotfiles", ssoTerminal, ssoTunnel, ssoRecording, ssoDomain, "team-box", "sso-walk.example.test", "ssowalk_service", "ssowalk_request", "ssowalk_server", "ssowalk_installation"}

// otherSignIn is a refusal of the way the request was signed in: the console's where pb is asked, or the other way round.
// The page of a shared terminal reads the browser's sign-in only.
var otherSignIn = regexp.MustCompile(`^(401 unauthenticated|403 (origin_failed|insufficient_scope|browser_session_required)|404 terminal_access_required)\b`)

// refused is why the route, asked by the admin from the console and from pb, did not ask for the sign-in; empty when it
// did both times, or once and the other time does not take that kind of session.
func (w *ssoWalk) refused(r ssoRoute, query string) string {
	console, client := w.send(r, query, false), w.send(r, query, true)
	if console == ssoRefusal && (client == ssoRefusal || otherSignIn.MatchString(client)) || client == ssoRefusal && otherSignIn.MatchString(console) {
		return ""
	}
	return "console " + console + ", pb " + client
}

// open is what is wrong with the answers of a route that does not ask for the sign-in.
func (w *ssoWalk) open(r ssoRoute, query string) string {
	for _, client := range []bool{false, true} {
		if answer := w.send(r, query, client); answer == ssoRefusal || strings.HasPrefix(answer, "gives away") || strings.HasPrefix(answer, "5") {
			return answer
		}
	}
	return ""
}

func (w *ssoWalk) send(r ssoRoute, query string, client bool) string {
	w.t.Helper()
	w.counter++
	operation := fmt.Sprintf("ssowalk-operation-%d", w.counter)
	body := w.bodies[r.name]
	if body == "" && r.body {
		body = "{}"
	}
	var generation int64
	if err := w.server.Store().SQL().QueryRowContext(w.t.Context(), `SELECT generation FROM paperboat.teams WHERE team_id=$1`, ssoTeam).Scan(&generation); err != nil {
		w.t.Fatal(err)
	}
	body = strings.NewReplacer("OPERATION", operation, "GENERATION", fmt.Sprint(generation)).Replace(body)
	path := w.paths.Replace(r.path)
	if strings.HasSuffix(path, "/adopt") {
		path = strings.Replace(path, ssoTerminal, "terminal_offline_walk", 1)
	}
	ctx, cancel := context.WithTimeout(w.t.Context(), 10*time.Second)
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, r.method, path+query, strings.NewReader(body))
	request.RemoteAddr = fmt.Sprintf("10.0.%d.%d:4000", w.counter/250, w.counter%250+1) // no address asks twice, so none is slowed down
	if client {
		request.Header.Set("Authorization", "Bearer "+ssoClientToken)
	} else {
		request.AddCookie(&http.Cookie{Name: auth.DevSessionCookieName, Value: ssoAdmin})
		request.AddCookie(&http.Cookie{Name: auth.DevCSRFCookieName, Value: ssoAdmin + "-csrf"})
		request.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: ssoAdmin})
		request.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: ssoAdmin + "-csrf"})
		request.Header.Set(auth.CSRFHeaderName, ssoAdmin+"-csrf")
		request.Header.Set("Origin", rolesOrigin)
	}
	request.Header.Set("Idempotency-Key", operation)
	request.Header.Set("If-Match", ssoETag(r.path))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	recorder := httptest.NewRecorder()
	w.server.Handler().ServeHTTP(recorder, request)
	for _, leak := range ssoLeaks {
		if recorder.Code < 300 && strings.Contains(recorder.Body.String(), leak) {
			return "gives away " + leak + ": " + recorder.Body.String()
		}
	}
	var out struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &out)
	switch out.Error.Code {
	case "":
		return fmt.Sprint(recorder.Code)
	case "team_sso_required":
		return fmt.Sprint(recorder.Code, " ", out.Error.Code)
	}
	return fmt.Sprintf("%d %s (%s)", recorder.Code, out.Error.Code, out.Error.Message)
}

// ssoETag is the state of the fixture the path ends at.
func ssoETag(path string) string {
	switch {
	case strings.Contains(path, "/routes/{"):
		return tunnelapi.ETag("route", "ssowalk_route", 1)
	case strings.Contains(path, "/domains/{"):
		return tunnelapi.ETag("domain_binding", ssoDomain, 1)
	}
	return tunnelapi.ETag("tunnel", ssoTunnel, 1)
}

// elsewhere is the entry of ssoElsewhere for the route.
func elsewhere(r ssoRoute) string {
	if ssoElsewhere[r.name] != "" {
		return r.name
	}
	if !ssoWalked[r.name] {
		for start := range ssoElsewhere {
			if strings.HasPrefix(r.path, start) {
				return start
			}
		}
	}
	return ""
}

// Whoever gets something because of a team that requires SSO needs a valid sign-in, and is told so. Every documented route
// is asked for something of the team's, as the workspace and by its name: it answers 403 team_sso_required, never another
// code and never the thing itself. One that does not is in a list above, with the reason; a new route is in neither and
// fails here.
func TestEveryRouteOfATeamAsksForItsSSOSignInPostgres(t *testing.T) {
	w := newSSOWalk(t)
	t.Run("a setup link opens its own routes only", func(t *testing.T) { setupLinkOpensItsOwnRoutesOnly(t, w) })
	var last []ssoRoute
	used, walked := map[string]bool{}, 0
	for _, r := range ssoRoutes(t) {
		if entry := elsewhere(r); entry != "" {
			used[entry] = true
			continue
		}
		if ssoOpenRoutes[r.name] != "" {
			used[r.name] = true
			last = append(last, r) // some of them end what the others are asked for
			continue
		}
		extra := w.queries[r.name]
		ask := func(query string) {
			walked++
			if strings.HasSuffix(r.path, "/held/descriptor") { // of a send of one's own that waits on a machine
				w.turnRequest()
				defer w.turnRequest()
			}
			if answer := w.refused(r, "?"+strings.Trim(query+"&"+extra, "&")); answer != "" {
				t.Errorf("%s (%s): %s", r.name, query, answer)
			}
		}
		if r.workspace {
			ask("workspace=" + ssoTeam)
		}
		if r.scope {
			ask("scope_kind=team&scope_id=" + ssoTeam)
		}
		body := w.bodies[r.name]
		switch named := strings.Contains(r.path, "{") || strings.Contains(body, "ssowalk_") || strings.Contains(extra, "ssowalk_") || strings.Contains(body, `"`+ssoTeam+`"`); {
		case named && !r.scope && !(r.workspace && ssoInWorkspace[r.name]):
			ask("")
		case (r.workspace || r.scope) && r.method == http.MethodGet && !ssoInWorkspace[r.name]:
			if answer := w.open(r, "?"+extra); answer != "" {
				t.Errorf("%s of one's own: %s", r.name, answer)
			}
		case !r.workspace && !r.scope:
			t.Errorf("%s: what of a team does it give? Ask it for that here, or give the reason in a list above", r.name)
		}
	}
	for _, r := range last {
		queries := []string{""}
		if strings.HasPrefix(r.path, "/v1/team-inbox/") {
			queries = append(queries, "workspace=personal", "workspace="+ssoTeam)
		}
		for _, query := range queries {
			if ssoOpenRoutes[r.name] == ssoInboxList && query == "workspace="+ssoTeam {
				if answer := w.refused(r, "?"+strings.Trim(query+"&"+w.queries[r.name], "&")); answer != "" {
					t.Errorf("%s (%s): %s", r.name, query, answer)
				}
				continue
			}
			if answer := w.open(r, "?"+strings.Trim(query+"&"+w.queries[r.name], "&")); answer != "" {
				t.Errorf("%s stays open (%s, %q): %s", r.name, ssoOpenRoutes[r.name], query, answer)
			}
		}
	}
	for _, list := range []map[string]string{ssoElsewhere, ssoOpenRoutes} {
		for entry := range list {
			if !used[entry] {
				t.Errorf("%s is in a list above and no route", entry)
			}
		}
	}
	if walked < 250 {
		t.Fatalf("%d routes were walked; docs/openapi.json names them in a way this test no longer reads", walked)
	}
}
