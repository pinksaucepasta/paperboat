// Package serverfeature names what one Paperboat server has and another may lack: parts of the paid edition, and what its
// operator connected. The server sends its list in GET /v1/client-configuration (features); clients show or offer a thing
// only when its name is there, and never ask for a version or whether a server is self-hosted.
//
// A new name comes with the feature it names and keeps its meaning for good. What every server has needs no name.
package serverfeature

// The parts of the edition with server/ee.
const (
	Billing      = "billing"       // plans, seats and payments
	TeamSSO      = "team_sso"      // a team's own company sign-in and its verified domains
	TeamSCIM     = "team_scim"     // directory sync
	AuditStreams = "audit_streams" // the audit log sent to the customer's own storage
	ServerNodes  = "server_nodes"  // several server machines for one installation
	StatusPage   = "status_page"   // a public status page with incidents
	Releases     = "releases"      // sharing, pausing and stopping releases of pb and pbh
)

// What the operator connected.
const (
	Mail   = "mail"   // the server sends mail
	GitHub = "github" // a GitHub app: picking GitHub repositories
	// GitHubToken: no GitHub app; a person connects GitHub with an access token of their own and picks from its
	// repositories, and a team connects a repository with a token for only that one.
	GitHubToken  = "github_token"
	ErrorTracker = "error_tracker" // the admin panel reads an error tracker
	Analytics    = "analytics"     // the admin panel's Analytics page reads PostHog, which also has the website's visits
)

// Pbh is a server that pbh installed: its settings file, its backups and its other machines are changed with pbh. A server
// without it was started by hand (make dev, make start).
const Pbh = "pbh"

// OwnAccounts is a server with its own accounts: passwords, sign-in rules and providers. The hosted service never has it.
const OwnAccounts = "own_accounts"

// ClientReports is a server that takes the error reports of pb and the app itself (shared/clientreport). The hosted
// service never has it: there they go to its error tracker.
const ClientReports = "client_reports"

// Where files go on a self-hosted server. On the hosted service only a team has a bucket, its own.
const (
	ServerStorage  = "server_storage"  // files go to the server's storage unless the workspace connected a bucket
	PersonalBucket = "personal_bucket" // a person may connect a bucket for the personal workspace
)

// MissingCode is the error code, with HTTP 404, of a request this server has no endpoint for: it is older, or lacks the
// feature. It never means that a thing was removed; that is not_found or a code of its own.
const MissingCode = "not_on_this_server"
