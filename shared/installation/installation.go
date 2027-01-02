// Package installation names the parts of a self-hosted Paperboat and the settings pbh itself reads from its one settings
// file, /etc/paperboat/paperboat.env. Every other name in the file belongs to the server, whose image lists what it reads.
package installation

import (
	"encoding/json"
	"strings"
)

// Part is one thing pbh runs on a machine.
type Part string

const (
	Server   Part = "server"
	Console  Part = "console"
	Admin    Part = "admin"
	Database Part = "database"
	Storage  Part = "storage" // Garage
	Tracker  Part = "tracker" // the error tracker, GlitchTip
	Node     Part = "node"    // tunnels, relay or both; which of them is a switch in the admin panel
	Watcher  Part = "watcher"
)

// Parts are all parts, in the order pbh starts them.
var Parts = []Part{Database, Storage, Tracker, Server, Console, Admin, Node, Watcher}

// AwayParts are the parts a machine without the server can run.
var AwayParts = []Part{Database, Storage, Tracker, Console, Admin, Node, Watcher}

// SettingsFile is the one settings file: owner root, mode 0600, KEY=VALUE lines with comments. A secret is NAME=value or
// NAME_FILE=path.
const SettingsFile = "/etc/paperboat/paperboat.env"

// The settings pbh reads.
const (
	PartsHere     = "PAPERBOAT_PARTS"       // the parts on this machine, separated by commas
	ServerAddress = "PAPERBOAT_SERVER_URL"  // the installation's server, on a machine that does not run it
	Address       = "PAPERBOAT_ADDRESS"     // where others reach this machine: its public address when missing, or one inside a private network
	RegionName    = "PAPERBOAT_REGION_NAME" // display name of the first region (for example Mumbai)
	RegionID      = "PAPERBOAT_REGION_ID"   // ID of the first region in addresses (for example mumbai), fixed once created
	NodeID        = "PAPERBOAT_NODE_ID"     // full ID of this machine's node (for example mumbai-1), fixed once created

	// TrackerHost is the public name of the error tracker pbh runs, errors.<domain> when missing. The server reads it too.
	TrackerHost = "PAPERBOAT_ERROR_TRACKER_HOST"
	// TrackerDatabase is the tracker's own database when the owner had to make it on their own database server.
	TrackerDatabase = "PAPERBOAT_ERROR_TRACKER_DATABASE_DSN"

	DNSProvider = "PAPERBOAT_DNS_PROVIDER" // the libdns module's name; its fields follow DNSPrefix

	ServerImage    = "PAPERBOAT_SERVER_IMAGE" // without a version, which always comes from the signed list
	RegistryUser   = "PAPERBOAT_REGISTRY_USER"
	RegistryToken  = "PAPERBOAT_REGISTRY_TOKEN"
	ReleaseChannel = "PAPERBOAT_RELEASE_CHANNEL" // stable (default) or next

	// DatabaseClients are the addresses of the server machines a database alone on its machine lets in, separated by commas.
	DatabaseClients = "PAPERBOAT_DATABASE_CLIENTS"

	HTTPProxy  = "PAPERBOAT_HTTP_PROXY"
	HTTPSProxy = "PAPERBOAT_HTTPS_PROXY"
	NoProxy    = "PAPERBOAT_NO_PROXY"

	LogMaxSize   = "PAPERBOAT_LOG_MAX_SIZE"
	LogKeepFree  = "PAPERBOAT_LOG_KEEP_FREE"
	UpgradeHold  = "PAPERBOAT_UPGRADE_HOLD"
	UpgradeSteps = "PAPERBOAT_UPGRADE_STEPS"
	AddressURL   = "PAPERBOAT_SELFHOST_ADDRESS_URL" // answers this machine's public address; built in when missing
	Debug        = "PAPERBOAT_DEBUG"
	Telemetry    = "PAPERBOAT_TELEMETRY" // off: pbh sends Paperboat no reports of its own errors, and the node's programs send their server none

	// The console and the admin panel; what they share with the server (its error tracker aside) they get from its settings.
	// Where the pages report; pbh makes these two from the server's error tracker, nobody writes them.
	ConsoleSentryDSN = "PAPERBOAT_CONSOLE_SENTRY_DSN"
	AdminSentryDSN   = "PAPERBOAT_ADMIN_SENTRY_DSN"
	StatusAdminURL   = "PAPERBOAT_STATUS_ADMIN_URL"   // the status page the admin panel writes on
	StatusAdminToken = "PAPERBOAT_STATUS_ADMIN_TOKEN" // goes to that address only
	StripeDashboard  = "PAPERBOAT_STRIPE_DASHBOARD_URL"
)

// Prefixes of settings whose fields depend on another setting: the DNS company, the place of the backups (a second one is
// optional). The rest of the name is the field in capitals: PAPERBOAT_DNS_API_TOKEN.
const (
	DNSPrefix        = "PAPERBOAT_DNS_"
	BackupToPrefix   = "PAPERBOAT_BACKUP_TO_"
	BackupAlsoPrefix = "PAPERBOAT_BACKUP_ALSO_TO_"
)

var settings = map[string]bool{
	PartsHere: true, ServerAddress: true, Address: true, RegionName: true, RegionID: true, NodeID: true, DNSProvider: true,
	ServerImage: true, RegistryUser: true, RegistryToken: true, ReleaseChannel: true,
	DatabaseClients: true, TrackerDatabase: true,
	HTTPProxy: true, HTTPSProxy: true, NoProxy: true,
	LogMaxSize: true, LogKeepFree: true, UpgradeHold: true, UpgradeSteps: true, AddressURL: true, Debug: true, Telemetry: true,
	StatusAdminURL: true, StatusAdminToken: true, StripeDashboard: true,
}

// PbhReads reports whether name (without _FILE) is a setting of pbh. Any other name is the server's to know.
func PbhReads(name string) bool {
	if settings[name] {
		return true
	}
	for _, prefix := range []string{DNSPrefix, BackupToPrefix, BackupAlsoPrefix} {
		if strings.HasPrefix(name, prefix) && len(name) > len(prefix) {
			return true
		}
	}
	return false
}

// SetByPbh are the server's settings pbh gives it itself (its address, its proxy, slots, state and release directories, the storage it
// runs, and error reporting on only with the owner's own DSN); the file may not.
var SetByPbh = []string{
	"PAPERBOAT_ENV", "PAPERBOAT_PUBLIC_BASE_URL", "PAPERBOAT_HTTP_ADDRESS", "PAPERBOAT_STATE_DIRECTORY",
	"PAPERBOAT_RELEASE_DIRECTORY", "PAPERBOAT_TRUSTED_PROXY_CIDRS", "PAPERBOAT_SENTRY_ENABLED", "PAPERBOAT_SENTRY_INTERNAL_ADDRESS", "PAPERBOAT_SENTRY_PROJECT_DSNS",
	"PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT", "PAPERBOAT_DIAGNOSTICS_OBJECT_REGION", "PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET", "PAPERBOAT_DIAGNOSTICS_OBJECT_INTERNAL_ADDRESS",
	"PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE", "PAPERBOAT_DIAGNOSTICS_ACCESS_KEY", "PAPERBOAT_DIAGNOSTICS_SECRET_KEY",
}

// ShownSettingsFile is what pbh apply leaves in the server's state directory for the admin panel: the settings file as a JSON list
// of ShownSetting.
const ShownSettingsFile = "settings-file.json"

// PageSettings are the settings the console and the admin panel read that every browser may see: the server hands them to a machine
// that runs a page without it.
var PageSettings = []string{"PAPERBOAT_BROWSER_LOGIN_ORIGIN", "PAPERBOAT_ADMIN_ORIGIN", "PAPERBOAT_WORKOS_CLIENT_ID", "PAPERBOAT_MAIL_SITE_URL",
	ConsoleSentryDSN, AdminSentryDSN, StatusAdminURL, StripeDashboard}

// StorageKeys are how the server signs in to the file storage pbh runs on another machine, which made them and gives them to the server.
type StorageKeys struct {
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
}

// TrackerMachine is the machine without the server that runs the error tracker, or is about to.
type TrackerMachine struct {
	ID      string `json:"id"`
	Address string `json:"address"`
}

// TrackerSetupFile is what pbh apply leaves in the server's state directory for that machine: a TrackerSetup.
const TrackerSetupFile = "tracker-machine.json"

// TrackerSetup is what Machine needs to run the error tracker; the server hands it to nobody else.
type TrackerSetup struct {
	Machine    string          `json:"machine"`
	Host       string          `json:"host"`       // the tracker's public name
	Email      string          `json:"email"`      // of its first account
	Connection string          `json:"connection"` // its database's connection string
	CA         []byte          `json:"ca,omitempty"`
	Keys       json.RawMessage `json:"keys"`
}

// ShownSetting is one setting as the admin panel shows it; a secret comes without its value.
type ShownSetting struct {
	Name   string `json:"name"`
	Value  string `json:"value,omitempty"`
	Secret bool   `json:"secret"`
}
