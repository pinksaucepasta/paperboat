// Package config loads and validates the server's configuration from its environment (and _FILE secret
// files): database, HTTP, browser session lifetimes, business-plan values, client discovery,
// recordings, retention, mail and operator integrations. Changeable values live here once; secrets are
// redacted when the configuration is printed.
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/shared/edgelimits"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/peeridentity"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type Environment string

const (
	EnvironmentDevelopment Environment = "development"
	EnvironmentTest        Environment = "test"
	EnvironmentProduction  Environment = "production"
)

// DefaultTracesSampleRate is the share of the server's requests whose trace goes to GlitchTip (reporting.traces_sample_rate
// overrides it). GlitchTip runs on 512 MB, CPU-capped, beside the server, and the budget is about 0.2 transactions a second
// across every component: at the 135 requests a second the fleet makes today (PLAN.md PR-03) 0.05% is 0.07 a second, 5.8k
// a day. Traffic ten times higher needs a rate ten times lower.
const DefaultTracesSampleRate float64 = 0.0005

type Reporting struct {
	WorkerStallTimeout time.Duration `json:"worker_stall_timeout"`
	HealthMonitor      string        `json:"health_monitor"`
	Region             string        `json:"region"`
	Instance           string        `json:"instance"`
	APIBaseURL         string        `json:"api_base_url"`
	Organization       string        `json:"organization"`
	Projects           []string      `json:"projects"`
	Enabled            bool          `json:"enabled"`
	LogsEnabled        *bool         `json:"logs_enabled,omitempty"`
	MetricsEnabled     *bool         `json:"metrics_enabled,omitempty"`
	TracesSampleRate   *float64      `json:"traces_sample_rate,omitempty"`
	Release            string        `json:"release"`
	IssueURL           string        `json:"issue_url"`
}

// Analytics locates the PostHog project the operator panel reads, and where the server captures its own events:
// the capture host (the ingestion origin) and the project's public capture key, both or neither.
type Analytics struct {
	PostHogHost        string `json:"posthog_host"`
	PostHogProjectID   string `json:"posthog_project_id"`
	PostHogCaptureHost string `json:"posthog_capture_host"`
	PostHogCaptureKey  string `json:"posthog_capture_key"`
}

type Config struct {
	Mail                   TransactionalMail `json:"mail"`
	Analytics              Analytics         `json:"analytics"`
	OperatorBootstrapEmail string            `json:"operator_bootstrap_email"`
	Reporting              Reporting         `json:"reporting"`
	Environment            Environment       `json:"environment"`
	// LogLevel is the lowest level the server writes. Every answered request is a Debug line.
	LogLevel slog.Level `json:"log_level"`
	// Domain is the preview and tunnel domain, the one domain every other public name derives from (domain.go).
	// Required in production.
	Domain string `json:"domain"`
	// StateDirectory holds the keys the server makes itself (state.go), created once with mode 0600. Empty: nothing is
	// generated and every key must be configured.
	StateDirectory string `json:"state_directory"`
	// ServerInstances is how many server instances share this database (0 or 1: one). Above one, every
	// per-process secret must be shared configuration: startup refuses generated signing keys (F21-56).
	ServerInstances int `json:"server_instances"`
	// SelfhostAllowPrivateIngress lets self-hosted node claim and ingress verification (and server-node enrollment) accept private
	// (RFC 1918 / ULA) addresses: a staging stack on a LAN. Refused in production, where it would open the
	// claim dialer to internal addresses.
	SelfhostAllowPrivateIngress bool `json:"selfhost_allow_private_ingress"`
	// EdgeIngressLimits are the per-publication and per-account byte pacing every edge applies (T11), sent
	// to edges in the heartbeat answer. One set for all plans, from this one place.
	EdgeIngressLimits     edgelimits.IngressLimits `json:"edge_ingress_limits"`
	LocalAccessBaseDomain string                   `json:"local_access_base_domain"`
	// SSHEndings are the endings a machine's SSH name works under, the one clients show first. The local access domain
	// always works and is added last when it is not listed. They are for ssh only: browser names and the local CA stay on
	// the local access domain.
	SSHEndings        []string `json:"ssh_endings,omitempty"`
	RuntimeBaseDomain string   `json:"runtime_base_domain"`
	// RegionalDomain names each server-node region's API origin, https://<region>.<regional_domain>; empty
	// publishes no control regions.
	RegionalDomain string `json:"regional_domain"`
	// RegionalDNSZoneID is the Cloudflare zone holding <region>.<regional_domain>; empty publishes no records.
	RegionalDNSZoneID string `json:"regional_dns_zone_id"`
	// RegionalHTTPSAddress is where a regional node serves its name (empty: :443).
	RegionalHTTPSAddress string           `json:"regional_https_address"`
	BrowserSessions      BrowserSessions  `json:"browser_sessions"`
	HTTP                 HTTPConfig       `json:"http"`
	Database             Database         `json:"database"`
	Billing              Billing          `json:"billing"`
	Business             Business         `json:"business"`
	APITokens            APITokens        `json:"api_tokens"`
	RateLimits           RateLimits       `json:"rate_limits"`
	UserMachines         UserMachines     `json:"user_machines"`
	ManagedSSH           ManagedSSH       `json:"managed_ssh"`
	BreakGlass           BreakGlass       `json:"break_glass"`
	TerminalSessions     TerminalSessions `json:"terminal_sessions"`
	Preview              Preview          `json:"preview"`
	Tunnel               Tunnel           `json:"tunnel"`
	TestFixtures         TestFixtures     `json:"test_fixtures"`
	Certificates         Certificates     `json:"certificates"`
	ConfigSync           ConfigSync       `json:"config_sync"`
	CLIAuth              CLIAuth          `json:"cli_auth"`
	GitHub               GitHub           `json:"github"`
	Access               Access           `json:"access"`
	Diagnostics          Diagnostics      `json:"diagnostics"`
	Retention            Retention        `json:"retention"`
	NodeCapacity         NodeCapacity     `json:"node_capacity"`
	Recordings           Recordings       `json:"recordings"`
	Notifications        Notifications    `json:"notifications"`
	Providers            Providers        `json:"providers"`
	MCP                  MCP              `json:"mcp"`
	Secrets              Secrets          `json:"secrets"`
	ReleaseDirectory     string           `json:"release_directory"`
	ReleaseBaseURL       string           `json:"release_base_url"`
	ReleaseAuthority     ReleaseAuthority `json:"release_authority"`
	WorkspacePolicy      WorkspacePolicy  `json:"workspace_policy"`
}

type HTTPConfig struct {
	BrowserLoginOrigin string `json:"browser_login_origin"`
	// BrowserLoginExtraOrigins are further consoles that may sign in (a dev console next to the production one); the primary is
	// BrowserLoginOrigin, the one clients and links name and the only one edges send browsers to for a preview or tunnel
	// sign-in. PAPERBOAT_BROWSER_LOGIN_ORIGIN takes them as a comma list.
	BrowserLoginExtraOrigins []string      `json:"browser_login_extra_origins"`
	Address                  string        `json:"address"`
	PublicBaseURL            string        `json:"public_base_url"`
	AllowedOrigins           []string      `json:"allowed_origins"`
	ReadHeaderTimeout        time.Duration `json:"read_header_timeout"`
	RequestTimeout           time.Duration `json:"request_timeout"`
	ShutdownTimeout          time.Duration `json:"shutdown_timeout"`
	IdleTimeout              time.Duration `json:"idle_timeout"`
	MaxHeaderBytes           int           `json:"max_header_bytes"`
	MaxBodyBytes             int64         `json:"max_body_bytes"`
	TrustedProxyCIDRs        []string      `json:"trusted_proxy_cidrs"`
}

// NormalizeIssuer returns the canonical server identity used in CLI
// connection descriptors and helper credentials. It intentionally mirrors
// the CLI's issuer normalization so equivalent URLs cannot fail validation.
func NormalizeIssuer(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return strings.TrimRight(strings.TrimSpace(raw), "/")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	hostname := strings.ToLower(u.Hostname())
	port := u.Port()
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	if port == "" {
		if strings.Contains(hostname, ":") {
			u.Host = "[" + hostname + "]"
		} else {
			u.Host = hostname
		}
	} else {
		u.Host = net.JoinHostPort(hostname, port)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

type Database struct {
	Driver string `json:"driver"`
	DSN    string `json:"dsn"`
	// DirectDSN reaches PostgreSQL without a connection pooler (empty: DSN). Session state (advisory locks held
	// across statements, LISTEN) and migrations use that direct pool, because a transaction-pooled connection can
	// hand the next statement of a session to another backend.
	DirectDSN string `json:"direct_dsn"`
	// ReplicaDSN is this region's read replica (empty: reads use the primary). Only reads that allow it use it,
	// and only once the replica has replayed past the client's Paperboat-Commit-Position (PLAN 3b replicas).
	ReplicaDSN string `json:"replica_dsn"`
	// StartupParams sends search_path, jit and the timeouts as connection startup parameters. Unset means true. False is
	// the PgBouncer setting: the role defaults carry them (db-role-defaults) and the pooled pool uses unnamed statements.
	// Set it false behind a pooler that rejects startup parameters, after `paperboat-server db-role-defaults` has
	// stored the same values as role defaults; the pooled pool then also uses unnamed statements, not cached named ones.
	StartupParams *bool `json:"startup_params"`
	// MaxConns bounds the request pool (0: 20). Statement, lock and idle-in-transaction timeouts bound every
	// connection of it (0: 30 s, 10 s, 60 s), so a stuck query or a lock queue cannot hold a connection forever;
	// migrations run on their own pool without them.
	MaxConns                 int32         `json:"max_conns"`
	StatementTimeout         time.Duration `json:"statement_timeout"`
	LockTimeout              time.Duration `json:"lock_timeout"`
	IdleInTransactionTimeout time.Duration `json:"idle_in_transaction_timeout"`
	// AcquireTimeout bounds the wait for a request-pool connection (0: 3 s): a full pool answers 503 with
	// Retry-After instead of holding the request until its own deadline.
	AcquireTimeout time.Duration `json:"acquire_timeout"`
	// DirectMaxConns bounds the direct pool (0: 6). Each session lock (InTxUnderSessionLock: plan limits, a node's
	// usage accounting) holds one of its connections for its transaction.
	DirectMaxConns int32 `json:"direct_max_conns"`
}

// SendsStartupParams reports whether connections start with the session settings as startup parameters.
func (d Database) SendsStartupParams() bool { return d.StartupParams == nil || *d.StartupParams }

// APITokens bounds workspace API tokens (F18).
type APITokens struct {
	MaxLifetimeDays     int `json:"max_lifetime_days"`
	DefaultLifetimeDays int `json:"default_lifetime_days"`
	MaxPerMember        int `json:"max_per_member"`
	// RetrySeconds is how long a create with an Idempotency-Key can be repeated and gets the same
	// token and once-shown secret back (held encrypted for this window only).
	RetrySeconds int `json:"retry_seconds"`
}

// RateLimits bound sign-in and credential attempts per client network, in memory, before any
// database work (PLAN F21-14).
type RateLimits struct {
	SDKSessionPerMinute    int `json:"sdk_session_per_minute"`
	SDKSessionBurst        int `json:"sdk_session_burst"`
	SDKDescriptorPerMinute int `json:"sdk_descriptor_per_minute"`
	SDKDescriptorBurst     int `json:"sdk_descriptor_burst"`
	// SignInPerMinute/SignInBurst: browser, CLI device, API-token and operator sign-in requests.
	SignInPerMinute int `json:"sign_in_per_minute"`
	SignInBurst     int `json:"sign_in_burst"`
	// TokenFailuresPerMinute/TokenFailuresBurst: failed API-token authentications on any route.
	TokenFailuresPerMinute int `json:"token_failures_per_minute"`
	TokenFailuresBurst     int `json:"token_failures_burst"`
	// MCPCallsPerMinute/MCPCallsBurst: hosted MCP requests per signed-in user.
	MCPCallsPerMinute int `json:"mcp_calls_per_minute"`
	MCPCallsBurst     int `json:"mcp_calls_burst"`
	// MachinePeerNetworkConfigPerMinute/Burst: a machine's signed-network configuration refreshes (about 6 a minute
	// when idle, more right after changes); a looping client gets 429.
	MachinePeerNetworkConfigPerMinute int `json:"machine_peer_network_config_per_minute"`
	MachinePeerNetworkConfigBurst     int `json:"machine_peer_network_config_burst"`
	// MachineCarrierAttachmentPerMinute/Burst: a machine's requests for its runtime carriers. A healthy machine asks
	// every 5 minutes and once per route change, one whose carrier is still connecting asks every second; past the
	// burst a looping client (905 requests in 15 minutes on 2026-12-22) gets 429 with Retry-After.
	MachineCarrierAttachmentPerMinute int `json:"machine_carrier_attachment_per_minute"`
	MachineCarrierAttachmentBurst     int `json:"machine_carrier_attachment_burst"`
	// MachineUsageUploadPerMinute/Burst: a machine's usage and flow uploads (POST /v1/usage/native and
	// /v1/usage/native-flows), one bucket per route and verified machine. A healthy host sends each about once per
	// 5 minutes and retries a failed one every 10 s from each of its two recorders (hostd and carrier: 12 a minute);
	// a flush after an outage sends one usage request per 64 counters, at most 2 x 8192/64 = 256 for two full
	// recorders. 30 a minute with a burst of 300 never refuses that, while a looping client gets 429 with Retry-After
	// (a refused flush keeps what was delivered and resumes after it).
	MachineUsageUploadPerMinute int `json:"machine_usage_upload_per_minute"`
	MachineUsageUploadBurst     int `json:"machine_usage_upload_burst"`
	// DiagnosticUpload*: diagnostic bundle upload intents (POST /v1/diagnostic-upload-intents). A bundle (at most
	// 25 MiB) is made only when a person runs pb bugreport, so an honest machine (one CLI session) creates a few a
	// day. Requests: 6 an hour per machine and 20 an hour per account (token buckets, bursts of the same size) leave
	// room to retry a failed upload, while a looping client gets 429 with Retry-After. Bytes: the bundle sizes the
	// intents authorize in any rolling 24 hours, 100 MiB per machine (four full bundles) and 1 GiB per account (40),
	// counted in the database so a restart never resets them; the intent that would cross either is refused.
	DiagnosticUploadMachinePerHour     int   `json:"diagnostic_upload_machine_per_hour"`
	DiagnosticUploadAccountPerHour     int   `json:"diagnostic_upload_account_per_hour"`
	DiagnosticUploadMachineBytesPerDay int64 `json:"diagnostic_upload_machine_bytes_per_day"`
	DiagnosticUploadAccountBytesPerDay int64 `json:"diagnostic_upload_account_bytes_per_day"`
	// PeerNetworkConfigMaxInflight: signed-network configuration requests being built or waiting for their endpoint's
	// build lock, across all clients. Past it the server answers 503 with a jittered Retry-After, so a restart's
	// reconnect burst into a cold policy cache is spread out instead of exhausting the database pool.
	PeerNetworkConfigMaxInflight int `json:"peer_network_config_max_inflight"`
	// AbuseReportsPerMinute/Burst: anonymous abuse reports from one client network.
	AbuseReportsPerMinute int `json:"abuse_reports_per_minute"`
	AbuseReportsBurst     int `json:"abuse_reports_burst"`
	// PrivateNamesPerMinute/Burst: checks of private names from one client network (an office of computers shares one).
	PrivateNamesPerMinute int `json:"private_names_per_minute"`
	PrivateNamesBurst     int `json:"private_names_burst"`
	// BrowserBeginPerMinute/Burst: anonymous browser sign-in starts (one row each, kept two minutes) from one visitor address;
	// BrowserBeginGlobal* the same for all visitors together; BrowserBeginMaxLive caps the rows alive at once, evicting the
	// oldest decoys first. Past a limit the answer is the one an unknown name gets, so a flood learns nothing.
	BrowserBeginPerMinute       int `json:"browser_begin_per_minute"`
	BrowserBeginBurst           int `json:"browser_begin_burst"`
	BrowserBeginGlobalPerMinute int `json:"browser_begin_global_per_minute"`
	BrowserBeginGlobalBurst     int `json:"browser_begin_global_burst"`
	BrowserBeginMaxLive         int `json:"browser_begin_max_live"`
	// TunnelAddressPerMinute/Burst: one account's address changes and availability checks, so the public
	// names cannot be scanned or churned.
	TunnelAddressPerMinute int `json:"tunnel_address_per_minute"`
	TunnelAddressBurst     int `json:"tunnel_address_burst"`
	// SearchPerMinute/Burst: one account's searches. The console asks at most five times a second while someone types,
	// so typing without a pause stays inside it.
	SearchPerMinute int `json:"search_per_minute"`
	SearchBurst     int `json:"search_burst"`
	// SelfhostPortProbePerMinute/Burst: control-plane dials one self-hosted node may ask for.
	SelfhostPortProbePerMinute int `json:"selfhost_port_probe_per_minute"`
	SelfhostPortProbeBurst     int `json:"selfhost_port_probe_burst"`
	// MaxClients bounds the memory of each limiter.
	MaxClients int `json:"max_clients"`
}

type Billing struct {
	TopupMaxQuantity              int    `json:"topup_max_quantity"`
	PersonalPortalConfigurationID string `json:"personal_portal_configuration_id,omitempty"`
	TeamPortalConfigurationID     string `json:"team_portal_configuration_id,omitempty"`
	PersonalAllowanceBytes        *int64 `json:"personal_allowance_bytes,omitempty"`
	TeamAllowanceBytes            *int64 `json:"team_allowance_bytes,omitempty"`
	// Limits are the per-plan count limits (user decision 2026-10-23), the one place they live.
	Limits PlanLimits `json:"limits"`
	// FairUse is what happens to public traffic past a plan's included amount: slowed, never cut off or billed.
	FairUse FairUse `json:"fair_use"`
}

// FairUse holds the allowance pool's speeds (user decision 2026-11-19): ONE combined pool per workspace counts the traffic through
// Paperboat's edges and relays together (Free 5 GB; Pro 100 GB; Team 100 GB per seat, pooled; self-hosted traffic never counts). Until
// the pool is used, relays run at RelayMbitFree (Free) or RelayMbitPaid (Pro, Team) per account and edges at full speed; once it is, both are slowed to the plan's slow speed
// (Free 512 kbit/s, Pro and Team 1 Mbit/s) until the workspace's next billing date. Never cut off, never billed extra. The pool is the
// plans' allowance (PersonalAllowanceBytes for Free, the products' allowance_bytes for Pro, TeamPerSeatBytes times seats for a team).
type FairUse struct {
	// EdgeFreeBytesPerSecond and EdgeBytesPerSecond are the slow speed of a Free, and of a Pro or Team, workspace across all its
	// Paperboat edges together; the edges each get a share (controlplane: rate divided by the edges carrying the workspace). On
	// relays it is the account's speed on each relay (not divided).
	EdgeFreeBytesPerSecond int64 `json:"edge_free_bytes_per_second"`
	EdgeBytesPerSecond     int64 `json:"edge_bytes_per_second"`
	// TeamPerSeatBytes is a paid team's pool per seat and month: the pool is this times its seats, shared by the team.
	TeamPerSeatBytes int64 `json:"team_per_seat_bytes"`
	// RelayMbitFree and RelayMbitPaid are one account's speed through Paperboat's relays while its workspace pool is not used up, on a
	// Free and on a paid (Pro, Team) plan, applied in full by every relay it is on. User decision 2026-11-20: Free 10, paid 100, not divided by relays.
	RelayMbitFree float64 `json:"relay_mbit_free"`
	RelayMbitPaid float64 `json:"relay_mbit_paid"`
	// TerminalMbit is the anti-abuse cap on all browser-terminal traffic of one workspace together (one shared bucket, however many
	// sessions are open); the edges each get a share. Typing and terminal output never count toward the pool and are never slowed by it;
	// the file uploads the browser marks do (they meet the pool's bucket like any edge traffic).
	TerminalMbit float64 `json:"terminal_mbit"`
}

func (f FairUse) valid() bool {
	return f.EdgeFreeBytesPerSecond >= 1024 && f.EdgeBytesPerSecond >= f.EdgeFreeBytesPerSecond && f.TeamPerSeatBytes > 0 && f.RelayMbitFree*125_000 >= float64(f.EdgeFreeBytesPerSecond) && f.RelayMbitPaid >= f.RelayMbitFree && f.RelayMbitPaid*125_000 >= float64(f.EdgeBytesPerSecond) && f.TerminalMbit > 0
}

// PlanLimit is one count limit per plan. Free and Pro apply to a personal workspace. Teams are
// advertised as unlimited; TeamCeiling is a hidden per-team safety ceiling, never shown on pricing.
type PlanLimit struct {
	Free        int `json:"free"`
	Pro         int `json:"pro"`
	TeamCeiling int `json:"team_ceiling"`
}

// PlanLimits counts only live things (revoked, deleted, closed or expired ones never count);
// existing ones keep working when a workspace is over, only a new one is refused.
type PlanLimits struct {
	SDK      SDKLimits `json:"sdk"`
	Machines PlanLimit `json:"machines"`
	// Publications are previews and tunnels together, concurrently active.
	Publications PlanLimit `json:"publications"`
	// BrowserTerminals are console terminals open through the edge; native terminals are unlimited.
	BrowserTerminals PlanLimit `json:"browser_terminals"`
	// ViewersPerSharedTerminal caps one shared terminal's viewers (abuse protection; the shared
	// terminal itself counts as one session, its viewers do not).
	ViewersPerSharedTerminal int `json:"viewers_per_shared_terminal"`
	// SelfHostedCeiling is the internal anti-abuse ceiling on live previews and tunnels, and on held public ports, of a workspace whose edges are all
	// self-hosted (console browser terminals always go through Paperboat's edges and keep the plan limit). It protects the database and the projections, is never shown as a plan limit,
	// and is the only limit such a workspace meets (user decision 2026-11-19).
	SelfHostedCeiling int `json:"self_hosted_ceiling"`
	// RawTunnels bounds concurrent tunnels with public TCP or UDP, one count for both (user decision 2026-12-23).
	RawTunnels RawTunnelLimit `json:"raw_tunnels"`
}

// SDKLimits counts live token sessions per creator and token, and outstanding operation reservations
// of token and recipe sessions per creator and token or recipe.
type SDKLimits struct {
	SessionsPerToken     int `json:"sessions_per_token"`
	SessionsPerAccount   int `json:"sessions_per_account"`
	OperationsPerToken   int `json:"operations_per_token"`
	OperationsPerAccount int `json:"operations_per_account"`
}

func (l SDKLimits) valid() bool {
	return l.SessionsPerToken > 0 && l.SessionsPerAccount >= l.SessionsPerToken && l.OperationsPerToken > 0 && l.OperationsPerAccount >= l.OperationsPerToken
}

// RawTunnelLimit is the limit on concurrent tunnels with a public TCP or UDP route: Free and Pro per personal workspace, a team
// gets TeamPerSeat for every paid seat, pooled. A workspace on its own (self-hosted) edge is not limited.
// Free is 0 by default (user decision 2026-11-28): they need Pro; Free uses private access through pb.
// Only new ones are refused: a Free workspace's tunnels made before keep serving until stopped.
type RawTunnelLimit struct {
	Free        int `json:"free"`
	Pro         int `json:"pro"`
	TeamPerSeat int `json:"team_per_seat"`
}

func (l RawTunnelLimit) valid() bool {
	return l.Free >= 0 && l.Pro >= max(l.Free, 1) && l.TeamPerSeat >= 1
}

func (l PlanLimit) valid() bool {
	return l.Free > 0 && l.Pro >= l.Free && l.TeamCeiling >= l.Pro
}

// ManagedSSH configures managed SSH. CertificateValidity is how long a managed SSH user certificate lets a client log in, so how long
// clients keep starting new sessions while the control plane is unreachable. Revocation reaches hosts at once
// (the machine refuses revoked certificates by key ID), not at expiry.
type ManagedSSH struct {
	CertificateValidity time.Duration `json:"certificate_validity"`
}

// BreakGlass tunes the guarded recovery run (internal/breakglass). The pickup timeout is longer than the managed SSH
// CA propagation (15 minutes), which is longer than a host's fallback refresh of its CAs (10 minutes).
type BreakGlass struct {
	PickupThreshold float64       `json:"pickup_threshold"`
	PickupTimeout   time.Duration `json:"pickup_timeout"`
	OnlineWindow    time.Duration `json:"online_window"`
	// MintDrain is how long after a run starts the old mint keys are withdrawn: longer than the one hour a machine
	// credential lives plus clock skew.
	MintDrain time.Duration `json:"mint_drain"`
	Batch     int           `json:"batch"`
	Interval  time.Duration `json:"interval"`
}

type UserMachines struct {
	PairingLifetime time.Duration `json:"pairing_lifetime"`
	OfflineAfter    time.Duration `json:"offline_after"`
	// ExpiredAccessSessionRetention is how long an expired access session may still be named as
	// admitted before it is retired.
	ExpiredAccessSessionRetention time.Duration `json:"expired_access_session_retention"`
	AllowedPlatforms              []string      `json:"allowed_platforms"`
	RuntimeListenPort             int32         `json:"runtime_listen_port"`
}

type TerminalSessions struct {
	OperationTimeout       time.Duration `json:"operation_timeout"`
	RetryBackoff           time.Duration `json:"retry_backoff"`
	WorkerInterval         time.Duration `json:"worker_interval"`
	MaxAttemptsBeforeAlert int           `json:"max_attempts_before_alert"`
	// OperationMaxAge ends a close or delete_history the host has not applied for this long (the machine stayed
	// unreachable); the host's orphan reconcile handles the session if it returns.
	OperationMaxAge time.Duration `json:"operation_max_age"`
}

type Preview struct {
	BaseDomain string `json:"base_domain"`
	// SharedFileMaxBytes is the largest Inbox file that can be shared as a link (a file preview).
	SharedFileMaxBytes int64 `json:"shared_file_max_bytes"`
}

// TestFixtures confines the final re-check runner's DNS records: names must sit under Domain, in the Cloudflare zone
// ZoneID (the server's own DNS token writes them). The runner's token is Secrets.TestFixturesToken; without it nothing
// is mounted.
type TestFixtures struct {
	Domain string `json:"domain"`
	ZoneID string `json:"zone_id"`
}

type Tunnel struct {
	BaseDomain string `json:"base_domain"`
	// ReservedSubdomains are labels under BaseDomain no tunnel owner may choose as their address (our own
	// hostnames and names that read as official). Replacing the list in the configuration replaces these.
	ReservedSubdomains []string `json:"reserved_subdomains"`
	// AddressMoveTimeout is how long every edge gets to serve a tunnel's new address next to the old one before the
	// change is undone; AddressCooldown is how long the old name stays reserved to the tunnel afterwards, so a
	// visitor with the old link cannot land on another account's tunnel.
	AddressMoveTimeout time.Duration `json:"address_move_timeout"`
	AddressCooldown    time.Duration `json:"address_cooldown"`
}

func defaultReservedSubdomains() []string {
	return []string{
		"www", "api", "admin", "app", "mail", "edge", "relay", "console", "dashboard", "status", "help", "support",
		"docs", "blog", "static", "assets", "cdn", "metrics", "health", "smtp", "imap", "ftp", "ns1", "ns2",
		"login", "signin", "auth", "oauth", "sso", "verify", "secure", "account", "billing", "payment", "paperboat",
		"security", "abuse", "postmaster", "hostmaster", "dns", "vpn", "portal", "signup", "password", "webmail", "autodiscover",
		"domains", "staging", "dev", "test", "demo", "beta", "root", "ssh", "git", "download", "downloads", "install", "update", "updates",
		// names domain.go derives under the infrastructure domain
		"get", "runtime", "local", "challenges", "smoke",
	}
}

// Certificates contains references and public endpoints only. It never
// carries an ACME account key, DNS token, envelope key, or edge credential.
// Values are resolved by the server process from its configured secret
// provider when the managed lifecycle is enabled.
type Certificates struct {
	Enabled      bool   `json:"enabled"`
	DirectoryURL string `json:"directory_url"`
	AccountKID   string `json:"account_kid"`
	AccountEmail string `json:"account_email"`
	Issuer       string `json:"issuer"`
	// Challenge selects the ACME challenge type: dns-01 (default, Cloudflare)
	// or http-01 (staging only; the edge answers /.well-known/acme-challenge).
	Challenge           string `json:"challenge"`
	AccountKeyReference string `json:"account_key_reference"`
	MasterKeyReference  string `json:"master_key_reference"`
	DNSProvider         string `json:"dns_provider"`
	// CloudflareAPIURL is the DNS provider's API base; empty is Cloudflare's own (tests point it at a local fake).
	CloudflareAPIURL  string `json:"cloudflare_api_url"`
	DNSZoneID         string `json:"dns_zone_id"`
	PublicDNSZoneID   string `json:"public_dns_zone_id"`
	DNSTokenReference string `json:"dns_token_reference"`
	ChallengeZone     string `json:"challenge_zone"`
	// DNSWriteBase, when set, confines every Cloudflare write to TXT records at or under this name
	// (a staging server sharing a token with a production zone).
	DNSWriteBase string `json:"dns_write_base"`
	// ManageEdgeWildcards makes the server publish the preview and runtime wildcard names (A/AAAA of every ready,
	// non-draining managed edge). A hand-made wildcard record makes the first publication conflict until it is deleted.
	ManageEdgeWildcards             bool          `json:"manage_edge_wildcards"`
	CAAResolver                     string        `json:"caa_resolver"`
	DistributionCredentialReference string        `json:"distribution_credential_reference"`
	OwnerID                         string        `json:"owner_id"`
	LockTTL                         time.Duration `json:"lock_ttl"`
	DistributionTimeout             time.Duration `json:"distribution_timeout"`
	MaxCertificateLifetime          time.Duration `json:"max_certificate_lifetime"`
	ACMETimeout                     time.Duration `json:"acme_timeout"`
	PropagationTimeout              time.Duration `json:"propagation_timeout"`
	CleanupTimeout                  time.Duration `json:"cleanup_timeout"`
	PollInterval                    time.Duration `json:"poll_interval"`
	MaxAttempts                     int           `json:"max_attempts"`
	RetryBase                       time.Duration `json:"retry_base"`
	RetryMax                        time.Duration `json:"retry_max"`
}

type ConfigSync struct {
	Mode                    string        `json:"mode"`
	ManifestContract        string        `json:"manifest_contract"`
	ManifestMaxBytes        int           `json:"manifest_max_bytes"`
	ManifestMaxLines        int           `json:"manifest_max_lines"`
	ManifestMaxPatternBytes int           `json:"manifest_max_pattern_bytes"`
	MaxFileBytes            int64         `json:"max_file_bytes"`
	MaxBatchBytes           int64         `json:"max_batch_bytes"`
	Debounce                time.Duration `json:"debounce"`
	MinPushInterval         time.Duration `json:"min_push_interval"`
	MaxDirtyDelay           time.Duration `json:"max_dirty_delay"`
	RemotePollInterval      time.Duration `json:"remote_poll_interval"`
	RetryLimit              int           `json:"retry_limit"`
	ShutdownFlushTimeout    time.Duration `json:"shutdown_flush_timeout"`
	StaleHeartbeatAfter     time.Duration `json:"stale_heartbeat_after"`
	SummaryLimit            int           `json:"summary_limit"`
	PolicyRevision          string        `json:"policy_revision"`
	WarningRevision         string        `json:"warning_revision"`
}

type CLIAuth struct {
	VerificationURL          string        `json:"verification_url"`
	MachinesURL              string        `json:"machines_url"`
	ClientID                 string        `json:"client_id"`
	AllowedScopes            []string      `json:"allowed_scopes"`
	DeviceGrantLifetime      time.Duration `json:"device_grant_lifetime"`
	AccessTokenLifetime      time.Duration `json:"access_token_lifetime"`
	RefreshTokenLifetime     time.Duration `json:"refresh_token_lifetime"`
	PollInterval             time.Duration `json:"poll_interval"`
	MaxClientLabelLength     int           `json:"max_client_label_length"`
	NetworkRequestsPerMinute int           `json:"network_requests_per_minute"`
	GrantPollsPerMinute      int           `json:"grant_polls_per_minute"`
	AccountActionsPerMinute  int           `json:"account_actions_per_minute"`
	MintActiveKeyID          string        `json:"mint_active_key_id"`
	MintJWKSMaxAge           time.Duration `json:"mint_jwks_max_age"`
	// MintWithdrawnKeyIDs are signing keys no longer trusted: verification refuses them and the trust document
	// lists them in withdrawn_key_ids. The active key cannot be withdrawn.
	MintWithdrawnKeyIDs []string      `json:"mint_withdrawn_key_ids"`
	MintProofLifetime   time.Duration `json:"mint_proof_lifetime"`
	// ClientSessionTouchInterval throttles last_used_at writes for CLI client
	// sessions. Authenticated requests only rewrite the touch timestamp when
	// it is older than this interval, so hot request bursts do not pay a
	// write per request.
	ClientSessionTouchInterval time.Duration `json:"client_session_touch_interval"`
}

type GitHub struct {
	OAuthAuthorizeURL string   `json:"oauth_authorize_url"`
	OAuthTokenURL     string   `json:"oauth_token_url"`
	OAuthScopes       []string `json:"oauth_scopes"`
	AppID             string   `json:"app_id"`
	// AppSlug is the App's name in its GitHub address; people install it from there.
	AppSlug          string `json:"app_slug"`
	ConfigRepoName   string `json:"config_repo_name"`
	ConfigRepoBranch string `json:"config_repo_branch"`
}

// MCP configures the hosted MCP endpoint (/v1/mcp). WorkOS AuthKit is its OAuth authorization server; this server
// only checks the access tokens AuthKit issues for the endpoint (the resource server side, RFC 9728).
type MCP struct {
	// AuthorizationServer is the AuthKit issuer, https://<authkit domain> (PAPERBOAT_MCP_AUTHORIZATION_SERVER).
	// Empty turns the hosted MCP endpoint off.
	AuthorizationServer string `json:"authorization_server"`
	// MaxAuthorizationAge ends a client's authorization this long after it first called the endpoint: WorkOS refresh
	// tokens never expire, so this server revokes the authorization at WorkOS and the client signs in again.
	MaxAuthorizationAge time.Duration `json:"max_authorization_age"`
	// ApprovalTTL is how long the person has to decide a risky call's approval, and then to run the call: long enough to
	// notice the agent's request and open the link, short enough that an approval nobody remembers cannot be used later.
	ApprovalTTL time.Duration `json:"approval_ttl"`
	// MaxPendingApprovals bounds the approvals one account has waiting, so an agent cannot bury the person in requests.
	MaxPendingApprovals int `json:"max_pending_approvals"`
	// MaxInFlightCalls bounds one account's hosted tool calls running at once on one server.
	MaxInFlightCalls int `json:"max_in_flight_calls"`
}

type Providers struct {
	WorkOS ProviderConfig `json:"workos"`
	Stripe ProviderConfig `json:"stripe"`
	GitHub ProviderConfig `json:"github"`
}

type ProviderConfig struct {
	BaseURL string `json:"base_url"`
}

type Access struct {
	ConnectReadyTimeout time.Duration      `json:"connect_ready_timeout,omitempty"`
	ConnectPollInterval time.Duration      `json:"connect_poll_interval,omitempty"`
	FileTransfer        FileTransferPolicy `json:"file_transfer"`
}

type FileTransferPolicy struct {
	Revision               string        `json:"revision"`
	MaxBatchFiles          int           `json:"max_batch_files"`
	MaxConcurrentTransfers int           `json:"max_concurrent_transfers"`
	Retention              time.Duration `json:"retention"`
	DeliveryTimeout        time.Duration `json:"delivery_timeout"`
	MaxPendingSpoolBytes   int64         `json:"max_pending_spool_bytes"`
	// AutomaticMaxBatchBytes bounds one Automatic `pb send` (every file summed, so also any one
	// file); Unlimited has no bound but never uses a Paperboat-hosted relay. Published to clients.
	AutomaticMaxBatchBytes int64 `json:"automatic_max_batch_bytes"`
}

type Diagnostics struct {
	ObjectEndpoint string        `json:"object_endpoint"`
	ObjectRegion   string        `json:"object_region"`
	ObjectBucket   string        `json:"object_bucket"`
	ForcePathStyle bool          `json:"force_path_style"`
	Retention      time.Duration `json:"retention"`
}

type Notifications struct {
	ReceiptEmailEndpoint string `json:"receipt_email_endpoint"`
	ReceiptEmailFrom     string `json:"receipt_email_from"`
}

// ReleaseAuthority holds only public verification material. The independent
// release authority keeps the threshold private signing keys outside this
// service and submits already signed policy bundles for audit and visibility.
type ReleaseAuthority struct {
	PublicKeys []string `json:"public_keys"`
	Threshold  int      `json:"threshold"`
}

type Secrets struct {
	ResendAPIKey        string   `json:"resend_api_key"`
	SentryAPIToken      string   `json:"sentry_api_token"`
	PostHogPersonalKey  string   `json:"posthog_personal_api_key"`
	StatusNodesToken    string   `json:"status_nodes_token"`
	TestFixturesToken   string   `json:"test_fixtures_token"`
	SentryDSN           string   `json:"sentry_dsn"`
	SessionKeys         []string `json:"session_keys"`
	EncryptionKey       string   `json:"encryption_key"`
	WorkOSAPIKey        string   `json:"workos_api_key"`
	WorkOSClientID      string   `json:"workos_client_id"`
	WorkOSActionsSecret string   `json:"workos_actions_secret"`
	// ConsoleClientIPKey signs the browser client IP the console forwards (X-Paperboat-Client-IP),
	// so per-network limits key on the visitor instead of the console host. Empty: header ignored.
	ConsoleClientIPKey  string `json:"console_client_ip_key"`
	StripeAPIKey        string `json:"stripe_api_key"`
	StripeWebhookSecret string `json:"stripe_webhook_secret"`
	GitHubClientID      string `json:"github_client_id"`
	GitHubClientSecret  string `json:"github_client_secret"`
	// GitHubAppPrivateKey (PEM) signs the App's requests for tokens of a team's config repositories.
	GitHubAppPrivateKey   string `json:"github_app_private_key"`
	EdgeControlCredential string `json:"edge_control_credential"`
	// CertificateDNSToken is the Cloudflare DNS token (PAPERBOAT_CERTIFICATES_DNS_TOKEN_FILE) used when no
	// certificates.dns_token_reference is given.
	CertificateDNSToken string `json:"-"`
	// CertificateReferences maps a certificate reference the server derived (state:acme_account_key, ...) to its
	// value; it is resolved before the PAPERBOAT_CERT_SECRET_* environment names. It is in the JSON so an enrolled
	// server node gets the same keys.
	CertificateReferences map[string]string `json:"certificate_references,omitempty"`
	MintSigningKeys       []string          `json:"mint_signing_keys"`
	DiagnosticsAccessKey  string            `json:"diagnostics_access_key"`
	DiagnosticsSecretKey  string            `json:"diagnostics_secret_key"`
	ReceiptEmailToken     string            `json:"receipt_email_token"`
}

type LoadOptions struct {
	Environment string
	FilePath    string
	LookupEnv   func(string) (string, bool)
	ReadFile    func(string) ([]byte, error)
}

var githubAppSlug = regexp.MustCompile(`^[a-z0-9-]{1,100}$`)

// DefaultSentryDSN and DefaultSentryRelease are populated only in official
// release artifacts. Source builds leave both empty and keep reporting off.
// DefaultReleaseBaseURL is the official release feed (installers and update
// metadata) an official image serves its clients unless
// PAPERBOAT_RELEASE_BASE_URL names another; empty falls back to the public URL.
var (
	DefaultSentryDSN      string
	DefaultSentryRelease  string
	DefaultReleaseBaseURL string
)

func Load(ctx context.Context, opts LoadOptions) (Config, error) {
	_ = ctx
	cfg := Default()
	if opts.LookupEnv == nil {
		opts.LookupEnv = os.LookupEnv
	}
	if opts.ReadFile == nil {
		opts.ReadFile = os.ReadFile
	}
	if opts.Environment != "" {
		cfg.Environment = Environment(opts.Environment)
	}
	if opts.FilePath != "" {
		b, err := opts.ReadFile(opts.FilePath)
		if err != nil {
			return Config{}, fmt.Errorf("read config file: %w", err)
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			return Config{}, fmt.Errorf("parse config file: %w", err)
		}
	}
	if err := overlayEnv(&cfg, opts.LookupEnv, opts.ReadFile); err != nil {
		return Config{}, err
	}
	cfg.applyDomain()
	// Production refuses to run without managed certificates, so they are on there unless the environment says.
	if _, set := opts.LookupEnv("PAPERBOAT_CERTIFICATES_ENABLED"); !set && cfg.Environment == EnvironmentProduction {
		cfg.Certificates.Enabled = true
	}
	if err := cfg.loadGeneratedSecrets(); err != nil {
		return Config{}, err
	}
	cfg.deriveCertificates()
	return cfg, nil
}

func Default() Config {
	reportingEnabled := DefaultSentryDSN != "" && DefaultSentryRelease != ""
	return Config{
		Certificates: Certificates{
			Challenge: CertificateChallengeDNS01,
			LockTTL:   5 * time.Minute, DistributionTimeout: 2 * time.Minute, MaxCertificateLifetime: 90 * 24 * time.Hour,
			ACMETimeout: 5 * time.Minute, PropagationTimeout: 5 * time.Minute, CleanupTimeout: time.Minute,
			PollInterval: 10 * time.Second, MaxAttempts: 5, RetryBase: time.Minute, RetryMax: 2 * time.Minute,
		},
		EdgeIngressLimits: limits.EdgeIngress(),
		Mail:              TransactionalMail{Endpoint: "https://api.resend.com/emails", InvitationLifetimeSeconds: 2592000, InvitationMailDedupSeconds: 86400},
		Reporting: Reporting{
			Enabled: reportingEnabled,
			Release: DefaultSentryRelease,
			// Logs and metrics stay off (the server's own logs already go to journald, and the log bridge sends its Error records as
			// events): errors and sampled traces only.
			LogsEnabled: new(false), MetricsEnabled: new(false), TracesSampleRate: new(DefaultTracesSampleRate),
		},
		Environment:     EnvironmentDevelopment,
		BrowserSessions: DefaultBrowserSessions(),
		HTTP: HTTPConfig{
			Address:           "127.0.0.1:8080",
			PublicBaseURL:     "http://127.0.0.1:8080",
			AllowedOrigins:    []string{"http://localhost:3000", "http://127.0.0.1:3000"},
			ReadHeaderTimeout: 5 * time.Second,
			RequestTimeout:    15 * time.Second,
			ShutdownTimeout:   10 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    64 << 10,
			MaxBodyBytes:      1 << 20,
		},
		Database: Database{
			Driver: "postgres",
			DSN:    "postgres://postgres:postgres@127.0.0.1:5432/postgres?sslmode=disable",
		},
		RateLimits:        RateLimits{SDKSessionPerMinute: 30, SDKSessionBurst: 10, SDKDescriptorPerMinute: 120, SDKDescriptorBurst: 32, SignInPerMinute: 30, SignInBurst: 10, TokenFailuresPerMinute: 20, TokenFailuresBurst: 10, MCPCallsPerMinute: 120, MCPCallsBurst: 30, MachinePeerNetworkConfigPerMinute: 30, MachinePeerNetworkConfigBurst: 20, MachineCarrierAttachmentPerMinute: 20, MachineCarrierAttachmentBurst: 60, MachineUsageUploadPerMinute: 30, MachineUsageUploadBurst: 300, DiagnosticUploadMachinePerHour: 6, DiagnosticUploadAccountPerHour: 20, DiagnosticUploadMachineBytesPerDay: 100 << 20, DiagnosticUploadAccountBytesPerDay: 1 << 30, PeerNetworkConfigMaxInflight: 64, AbuseReportsPerMinute: 5, AbuseReportsBurst: 10, PrivateNamesPerMinute: 120, PrivateNamesBurst: 300, BrowserBeginPerMinute: 60, BrowserBeginBurst: 20, BrowserBeginGlobalPerMinute: 3000, BrowserBeginGlobalBurst: 500, BrowserBeginMaxLive: 20000, TunnelAddressPerMinute: 6, TunnelAddressBurst: 10, SearchPerMinute: 300, SearchBurst: 60, SelfhostPortProbePerMinute: 6, SelfhostPortProbeBurst: 12, MaxClients: 100000},
		MCP:               MCP{MaxAuthorizationAge: 30 * 24 * time.Hour, ApprovalTTL: 10 * time.Minute, MaxPendingApprovals: 20, MaxInFlightCalls: 4},
		APITokens:         APITokens{MaxLifetimeDays: 365, DefaultLifetimeDays: 90, MaxPerMember: 100, RetrySeconds: 600},
		Billing:           Billing{FairUse: FairUse{EdgeFreeBytesPerSecond: 64_000, EdgeBytesPerSecond: 125_000, TeamPerSeatBytes: 100_000_000_000, RelayMbitFree: 10, RelayMbitPaid: 100, TerminalMbit: 10}, TopupMaxQuantity: 100, PersonalAllowanceBytes: new(int64(5_000_000_000)), Limits: PlanLimits{SDK: SDKLimits{SessionsPerToken: 10, SessionsPerAccount: 100, OperationsPerToken: 32, OperationsPerAccount: 128}, Machines: PlanLimit{Free: limits.Default(limits.Free).Machines, Pro: limits.Default(limits.Pro).Machines, TeamCeiling: limits.Default(limits.Team).Machines}, Publications: PlanLimit{Free: limits.Default(limits.Free).Publications, Pro: limits.Default(limits.Pro).Publications, TeamCeiling: limits.Default(limits.Team).Publications}, BrowserTerminals: PlanLimit{Free: limits.Default(limits.Free).BrowserTerminals, Pro: limits.Default(limits.Pro).BrowserTerminals, TeamCeiling: limits.Default(limits.Team).BrowserTerminals}, ViewersPerSharedTerminal: limits.Default(limits.Team).ViewersPerSharedTerminal, SelfHostedCeiling: 10000, RawTunnels: RawTunnelLimit{Free: limits.Default(limits.Free).RawTunnels, Pro: limits.Default(limits.Pro).RawTunnels, TeamPerSeat: limits.Default(limits.Team).RawTunnels}}},
		Business:          defaultBusiness(),
		WorkspacePolicy:   defaultWorkspacePolicy(),
		RuntimeBaseDomain: "localhost",
		ReleaseBaseURL:    DefaultReleaseBaseURL,
		ManagedSSH:        ManagedSSH{CertificateValidity: 12 * time.Hour},
		BreakGlass:        BreakGlass{PickupThreshold: 0.9, PickupTimeout: 20 * time.Minute, OnlineWindow: 2 * time.Hour, MintDrain: 65 * time.Minute, Batch: 500, Interval: 2 * time.Second},
		UserMachines:      UserMachines{PairingLifetime: 10 * time.Minute, OfflineAfter: 90 * time.Second, ExpiredAccessSessionRetention: 7 * 24 * time.Hour, AllowedPlatforms: []string{"darwin", "linux", "windows"}, RuntimeListenPort: 38080},
		TerminalSessions:  TerminalSessions{OperationTimeout: 15 * time.Second, RetryBackoff: time.Second, WorkerInterval: time.Second, MaxAttemptsBeforeAlert: 10, OperationMaxAge: 30 * 24 * time.Hour},
		Preview:           Preview{BaseDomain: "preview.localhost", SharedFileMaxBytes: 2 << 30},
		Tunnel:            Tunnel{BaseDomain: "tunnels.localhost", ReservedSubdomains: defaultReservedSubdomains(), AddressMoveTimeout: 5 * time.Minute, AddressCooldown: 24 * time.Hour},
		ConfigSync: ConfigSync{
			Mode:             "disabled",
			ManifestContract: "paperboat-manifest-v1", ManifestMaxBytes: 256 << 10,
			ManifestMaxLines: 4096, ManifestMaxPatternBytes: 1024,
			MaxFileBytes: 5 << 20, MaxBatchBytes: 25 << 20,
			// A watched write publishes after Debounce; repeated writes at most every MinPushInterval
			// (Syncthing: fsWatcherDelayS 10 s, no push floor).
			Debounce: 2 * time.Second, MinPushInterval: 10 * time.Second, MaxDirtyDelay: time.Minute,
			RemotePollInterval: time.Minute, RetryLimit: 5, ShutdownFlushTimeout: 30 * time.Second,
			StaleHeartbeatAfter: 2 * time.Minute, SummaryLimit: 50, PolicyRevision: "1", WarningRevision: "config-sync-warning-v1",
		},
		CLIAuth: CLIAuth{
			VerificationURL:            "http://localhost:3000/cli/authorize",
			MachinesURL:                "http://localhost:3000/dashboard/machines",
			ClientID:                   "paperboat",
			MintActiveKeyID:            "current",
			AllowedScopes:              []string{"account:read", "clients:revoke", "machines:read", "machines:connect", "session:refresh", "diagnostics:upload", "previews:read", "previews:write", "tunnels:read", "tunnels:write", "operations:read", "operations:write"},
			DeviceGrantLifetime:        30 * time.Minute,
			AccessTokenLifetime:        15 * time.Minute,
			RefreshTokenLifetime:       peeridentity.MaxCertificateLifetime, // idle time a session survives: as long as a machine certificate lives
			PollInterval:               5 * time.Second,
			MaxClientLabelLength:       120,
			NetworkRequestsPerMinute:   30,
			GrantPollsPerMinute:        30,
			AccountActionsPerMinute:    30,
			MintJWKSMaxAge:             time.Hour,
			MintProofLifetime:          admission.DefaultLifetime,
			ClientSessionTouchInterval: time.Minute,
		},
		Access: Access{
			ConnectReadyTimeout: 2 * time.Second,
			ConnectPollInterval: 100 * time.Millisecond,
			FileTransfer: FileTransferPolicy{
				Revision: "file-transfer-v1", MaxBatchFiles: 10_000, AutomaticMaxBatchBytes: 2_000_000_000,
				MaxConcurrentTransfers: 2, Retention: 7 * 24 * time.Hour,
				DeliveryTimeout: 10 * time.Minute, MaxPendingSpoolBytes: 2_000_000_000,
			},
		},
		Diagnostics:  Diagnostics{Retention: 14 * 24 * time.Hour},
		Retention:    defaultRetention(),
		NodeCapacity: defaultNodeCapacity(),
		Recordings:   defaultRecordings(),
		Providers: Providers{
			WorkOS: ProviderConfig{BaseURL: "https://api.workos.com"},
			Stripe: ProviderConfig{BaseURL: "https://api.stripe.com"},
			GitHub: ProviderConfig{
				BaseURL: "https://api.github.com",
			},
		},
		GitHub: GitHub{
			OAuthAuthorizeURL: "https://github.com/login/oauth/authorize",
			OAuthTokenURL:     "https://github.com/login/oauth/access_token",
			OAuthScopes:       []string{"repo"},
			ConfigRepoName:    "paperboat-config",
			ConfigRepoBranch:  "main",
		},
		Secrets: Secrets{
			SentryDSN:     DefaultSentryDSN,
			SessionKeys:   []string{"development-session-key-change-me"},
			EncryptionKey: "development-encryption-key-change-me",
		},
	}
}

func (c Config) Validate() error {
	if err := c.Recordings.validate(c.Retention.Recordings); err != nil {
		return err
	}
	if err := c.NodeCapacity.validate(); err != nil {
		return err
	}
	if err := c.Retention.validate(c.UserMachines.ExpiredAccessSessionRetention); err != nil {
		return err
	}
	if err := c.BrowserSessions.Validate(); err != nil {
		return err
	}
	var errs []error
	if c.ServerInstances < 0 || c.ServerInstances > 64 {
		errs = append(errs, errors.New("server_instances must be between 0 and 64"))
	}
	if c.ServerInstances > 1 && len(c.Secrets.MintSigningKeys) == 0 {
		errs = append(errs, errors.New("server_instances above 1 requires shared mint signing keys (secrets.mint_signing_keys); generated keys differ per instance"))
	}
	if err := c.Mail.Validate(c.Secrets.ResendAPIKey); err != nil {
		errs = append(errs, err)
	}
	if c.Reporting.WorkerStallTimeout != 0 && (c.Reporting.WorkerStallTimeout < time.Minute || c.Reporting.WorkerStallTimeout > 24*time.Hour) {
		errs = append(errs, errors.New("reporting.worker_stall_timeout must be between one minute and 24 hours"))
	}
	if c.Reporting.HealthMonitor != "" && (!c.Reporting.Enabled || !regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`).MatchString(c.Reporting.HealthMonitor)) {
		errs = append(errs, errors.New("reporting.health_monitor requires enabled reporting and a valid public monitor slug"))
	}
	if (c.Reporting.Region != "" || c.Reporting.Instance != "") && (!regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`).MatchString(c.Reporting.Region) || !regexp.MustCompile(`^slot-(0[1-9]|[1-5][0-9]|6[0-4])$`).MatchString(c.Reporting.Instance)) {
		errs = append(errs, errors.New("reporting region and instance require a public region and slot-01 through slot-64"))
	}
	if rate := c.Reporting.TracesSampleRate; rate != nil && !(*rate >= 0 && *rate <= 1) {
		errs = append(errs, errors.New("reporting.traces_sample_rate must be between 0 and 1"))
	}
	if err := c.validateOperatorIntegrations(); err != nil {
		errs = append(errs, err)
	}
	if c.Reporting.Enabled {
		u, err := url.Parse(c.Secrets.SentryDSN)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User == nil || c.Reporting.Release == "" {
			errs = append(errs, errors.New("enabled reporting requires an HTTPS Sentry DSN and release"))
		}
	}
	if (c.Secrets.SentryDSN == "") != (c.Reporting.Release == "") {
		errs = append(errs, errors.New("reporting Sentry DSN and release must be configured together"))
	}
	if c.Reporting.IssueURL != "" {
		u, err := url.Parse(c.Reporting.IssueURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			errs = append(errs, errors.New("reporting.issue_url must be an HTTPS Sentry issues URL without credentials, query or fragment"))
		}
	}

	if c.Environment != EnvironmentDevelopment && c.Environment != EnvironmentTest && c.Environment != EnvironmentProduction {
		errs = append(errs, fmt.Errorf("environment must be development, test, or production"))
	}
	if _, _, err := net.SplitHostPort(c.HTTP.Address); err != nil {
		errs = append(errs, fmt.Errorf("http.address must be host:port: %w", err))
	}
	if c.HTTP.PublicBaseURL == "" {
		errs = append(errs, fmt.Errorf("http.public_base_url is required"))
	} else if _, err := url.ParseRequestURI(c.HTTP.PublicBaseURL); err != nil {
		errs = append(errs, fmt.Errorf("http.public_base_url must be a valid absolute URL"))
	}
	if c.HTTP.ReadHeaderTimeout <= 0 || c.HTTP.RequestTimeout <= 0 || c.HTTP.ShutdownTimeout <= 0 || c.HTTP.IdleTimeout <= 0 {
		errs = append(errs, fmt.Errorf("http timeouts must be positive"))
	}
	if c.HTTP.MaxHeaderBytes <= 0 {
		errs = append(errs, fmt.Errorf("http.max_header_bytes must be positive"))
	}
	for _, loginOrigin := range append([]string{c.HTTP.BrowserLoginOrigin}, c.HTTP.BrowserLoginExtraOrigins...) {
		if loginOrigin == "" {
			continue
		}
		origin, e := url.Parse(loginOrigin)
		if e != nil || origin.Host == "" || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" || (origin.Scheme != "https" && (origin.Scheme != "http" || c.Environment == EnvironmentProduction)) {
			errs = append(errs, fmt.Errorf("http.browser_login_origin must be an exact trusted origin; production requires HTTPS"))
			continue
		}
		// The origin must be written as a browser sends it in an Origin header (lower case, no default port, no
		// trailing dot): the console's sign-in checks and the browser-access redeem compare it exactly.
		if port := origin.Port(); loginOrigin != strings.ToLower(loginOrigin) || strings.HasSuffix(origin.Hostname(), ".") || (origin.Scheme == "https" && port == "443") || (origin.Scheme == "http" && port == "80") {
			errs = append(errs, fmt.Errorf("http.browser_login_origin must be written as a browser sends it: lower case, no default port, no trailing dot"))
			continue
		}
		// The console must not live inside a preview or tunnel domain: those hosts run customer apps. A reserved
		// label directly under it (app.<domain> on a one-domain install) is no customer app: no tunnel or preview
		// can take it, and the session cookies are __Host- cookies a sibling host cannot set.
		for _, domain := range []string{c.Preview.BaseDomain, c.Tunnel.BaseDomain} {
			label, inside := strings.CutSuffix(origin.Hostname(), "."+domain)
			if domain != "" && (origin.Hostname() == domain || inside && (strings.Contains(label, ".") || !slices.Contains(c.Tunnel.ReservedSubdomains, label))) {
				errs = append(errs, fmt.Errorf("http.browser_login_origin must not be inside a preview or tunnel domain"))
			}
		}
	}
	if c.HTTP.MaxBodyBytes <= 0 {
		errs = append(errs, fmt.Errorf("http.max_body_bytes must be positive"))
	}
	for _, raw := range c.HTTP.TrustedProxyCIDRs {
		if _, _, err := net.ParseCIDR(strings.TrimSpace(raw)); err != nil {
			errs = append(errs, fmt.Errorf("http.trusted_proxy_cidrs contains invalid CIDR %q", raw))
		}
	}
	if c.Database.Driver == "" || c.Database.DSN == "" {
		errs = append(errs, fmt.Errorf("database.driver and database.dsn are required"))
	} else if c.Database.Driver != "postgres" && c.Database.Driver != "pgx" {
		errs = append(errs, fmt.Errorf("database.driver must be postgres"))
	}
	if err := c.WorkspacePolicy.validate(); err != nil {
		errs = append(errs, err)
	}
	if t := c.APITokens; t.MaxLifetimeDays < 1 || t.DefaultLifetimeDays < 1 || t.DefaultLifetimeDays > t.MaxLifetimeDays || t.MaxPerMember < 1 || t.RetrySeconds < 60 || t.RetrySeconds > 3600 {
		errs = append(errs, fmt.Errorf("api_tokens limits must be positive, default_lifetime_days at most max_lifetime_days and retry_seconds between 60 and 3600"))
	}
	if l := c.RateLimits; l.SDKSessionPerMinute < 1 || l.SDKSessionBurst < 1 || l.SDKDescriptorPerMinute < 1 || l.SDKDescriptorBurst < 1 || l.SignInPerMinute < 1 || l.SignInBurst < 1 || l.TokenFailuresPerMinute < 1 || l.TokenFailuresBurst < 1 || l.MCPCallsPerMinute < 1 || l.MCPCallsBurst < 1 || l.MachinePeerNetworkConfigPerMinute < 1 || l.MachinePeerNetworkConfigBurst < 1 || l.MachineCarrierAttachmentPerMinute < 1 || l.MachineCarrierAttachmentBurst < 1 || l.MachineUsageUploadPerMinute < 1 || l.MachineUsageUploadBurst < 1 || l.DiagnosticUploadMachinePerHour < 1 || l.DiagnosticUploadAccountPerHour < 1 || l.DiagnosticUploadMachineBytesPerDay < 1 || l.DiagnosticUploadAccountBytesPerDay < 1 || l.PeerNetworkConfigMaxInflight < 1 || l.AbuseReportsPerMinute < 1 || l.AbuseReportsBurst < 1 || l.PrivateNamesPerMinute < 1 || l.PrivateNamesBurst < 1 || l.BrowserBeginPerMinute < 1 || l.BrowserBeginBurst < 1 || l.BrowserBeginGlobalPerMinute < 1 || l.BrowserBeginGlobalBurst < 1 || l.BrowserBeginMaxLive < 1000 || l.TunnelAddressPerMinute < 1 || l.TunnelAddressBurst < 1 || l.SearchPerMinute < 1 || l.SearchBurst < 1 || l.SelfhostPortProbePerMinute < 1 || l.SelfhostPortProbeBurst < 1 || l.MaxClients < 1000 {
		errs = append(errs, errors.New("rate_limits must be positive, browser_begin_max_live and max_clients at least 1000"))
	}
	if err := c.Business.validate(); err != nil {
		errs = append(errs, err)
	}
	if c.Billing.TopupMaxQuantity < 1 {
		return errors.New("billing.topup_max_quantity must be positive")
	}
	if (c.Billing.PersonalAllowanceBytes != nil && *c.Billing.PersonalAllowanceBytes < 0) || (c.Billing.TeamAllowanceBytes != nil && *c.Billing.TeamAllowanceBytes < 0) {
		errs = append(errs, fmt.Errorf("configured billing allowances must be nonnegative"))
	}
	if !c.Billing.Limits.SDK.valid() {
		errs = append(errs, fmt.Errorf("billing.limits.sdk: positive token limits and account limits at least as large are required"))
	}
	if !c.Billing.FairUse.valid() {
		errs = append(errs, fmt.Errorf("billing fair-use speeds are invalid"))
	}
	if l := c.Billing.Limits; !l.Machines.valid() || !l.Publications.valid() || !l.BrowserTerminals.valid() || l.ViewersPerSharedTerminal < 1 || l.SelfHostedCeiling < l.Publications.TeamCeiling || !l.RawTunnels.valid() {
		errs = append(errs, fmt.Errorf("billing.limits: each plan limit needs free > 0, pro >= free and team_ceiling >= pro, raw_tunnels needs free >= 0, pro >= 1 and team_per_seat >= 1, and viewers_per_shared_terminal > 0"))
	}
	if c.UserMachines.ExpiredAccessSessionRetention < time.Hour {
		errs = append(errs, fmt.Errorf("user_machines expired access session retention must be at least one hour"))
	}
	if c.ManagedSSH.CertificateValidity < time.Minute || c.ManagedSSH.CertificateValidity > 24*time.Hour {
		errs = append(errs, fmt.Errorf("managed_ssh certificate validity must be between one minute and 24 hours"))
	}
	if c.UserMachines.PairingLifetime <= 0 || c.UserMachines.OfflineAfter <= 0 || len(c.UserMachines.AllowedPlatforms) == 0 {
		errs = append(errs, fmt.Errorf("user_machines pairing lifetime, offline timeout, and allowed platforms are required"))
	} else {
		for _, platform := range c.UserMachines.AllowedPlatforms {
			if platform != "darwin" && platform != "linux" && platform != "windows" {
				errs = append(errs, fmt.Errorf("user_machines allowed platform %q is unsupported", platform))
			}
		}
	}
	if err := c.EdgeIngressLimits.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("edge_ingress_limits: %w", err))
	}
	if c.Environment == EnvironmentProduction && c.SelfhostAllowPrivateIngress {
		errs = append(errs, errors.New("selfhost_allow_private_ingress (PAPERBOAT_SELFHOST_ALLOW_PRIVATE_INGRESS) is for staging only and is refused in production"))
	}
	if c.Domain != "" && !validEndpointBaseDomain(c.Domain) && !(c.Environment != EnvironmentProduction && c.Domain == "localhost") {
		errs = append(errs, fmt.Errorf("domain (PAPERBOAT_DOMAIN) must be a DNS hostname"))
	}
	if c.Environment == EnvironmentProduction && c.Domain == "" {
		errs = append(errs, fmt.Errorf("domain (PAPERBOAT_DOMAIN) is required in production"))
	}
	if c.Environment == EnvironmentProduction {
		publicURL, publicURLErr := url.Parse(c.HTTP.PublicBaseURL)
		if publicURLErr != nil || publicURL.Scheme != "https" || publicURL.User != nil || publicURL.Hostname() == "" || (publicURL.Path != "" && publicURL.Path != "/") || publicURL.RawQuery != "" || publicURL.Fragment != "" {
			errs = append(errs, fmt.Errorf("http.public_base_url must be an HTTPS origin in production"))
		}
		if strings.TrimSpace(c.RuntimeBaseDomain) == "" || c.UserMachines.RuntimeListenPort < 1024 {
			errs = append(errs, fmt.Errorf("the user-machine runtime route is required in production"))
		}
		// An edge refuses to start with a runtime domain equal to, inside or above the preview or tunnel domain, and the
		// server hands these three to every edge it enrols: fail here, naming the setting, not on the edge.
		if err := edgeports.CheckRouteDomains(c.Preview.BaseDomain, c.Tunnel.BaseDomain, c.RuntimeBaseDomain); err != nil {
			errs = append(errs, fmt.Errorf("runtime_base_domain (PAPERBOAT_RUNTIME_BASE_DOMAIN) overlaps the preview or tunnel domain (PAPERBOAT_DOMAIN sets both; set PAPERBOAT_RUNTIME_BASE_DOMAIN to a name outside it): %w", err))
		}
		if c.Preview.BaseDomain != c.Tunnel.BaseDomain {
			errs = append(errs, fmt.Errorf("separate tunnel domain not supported yet; set the tunnel domain (%s) equal to the preview domain (%s): the platform certificate and wildcard DNS cover one preview and tunnel domain", c.Tunnel.BaseDomain, c.Preview.BaseDomain))
		}
		if strings.TrimSpace(c.ReleaseBaseURL) == "" {
			errs = append(errs, fmt.Errorf("release_base_url (PAPERBOAT_RELEASE_BASE_URL) is required in production: build the image with PAPERBOAT_DEFAULT_RELEASE_BASE_URL or set it"))
		}
		if strings.TrimSpace(c.Preview.BaseDomain) == "" || strings.TrimSpace(c.Tunnel.BaseDomain) == "" {
			errs = append(errs, fmt.Errorf("preview and tunnel base domains are required in production"))
		}
	}
	if c.ReleaseDirectory != "" && !filepath.IsAbs(c.ReleaseDirectory) {
		errs = append(errs, fmt.Errorf("release_directory (PAPERBOAT_RELEASE_DIRECTORY) must be an absolute path"))
	}
	if strings.TrimSpace(c.ReleaseBaseURL) != "" {
		releaseURL, releaseURLErr := url.Parse(c.ReleaseBaseURL)
		if releaseURLErr != nil || releaseURL.Scheme != "https" || releaseURL.User != nil || releaseURL.Hostname() == "" || (releaseURL.Path != "" && releaseURL.Path != "/") || releaseURL.RawQuery != "" || releaseURL.Fragment != "" {
			errs = append(errs, fmt.Errorf("release_base_url must be an HTTPS origin"))
		}
	}
	if len(c.ReleaseAuthority.PublicKeys) == 0 {
		if c.ReleaseAuthority.Threshold != 0 {
			errs = append(errs, fmt.Errorf("release_authority.threshold requires public keys"))
		}
	} else if c.ReleaseAuthority.Threshold < 2 || c.ReleaseAuthority.Threshold > len(c.ReleaseAuthority.PublicKeys) || len(c.ReleaseAuthority.PublicKeys) > 16 {
		errs = append(errs, fmt.Errorf("release_authority.threshold must be between 2 and the number of public keys"))
	}
	if c.TerminalSessions.OperationTimeout <= 0 || c.TerminalSessions.RetryBackoff <= 0 || c.TerminalSessions.WorkerInterval <= 0 || c.TerminalSessions.MaxAttemptsBeforeAlert <= 0 || c.TerminalSessions.OperationMaxAge < time.Hour {
		errs = append(errs, fmt.Errorf("terminal_sessions limits and timings must be positive"))
	}

	if c.Preview.SharedFileMaxBytes < 1<<20 || c.Preview.SharedFileMaxBytes > 1<<40 {
		errs = append(errs, fmt.Errorf("preview.shared_file_max_bytes must be between 1 MiB and 1 TiB"))
	}
	if c.ConfigSync.MaxFileBytes < 1 || c.ConfigSync.MaxFileBytes > 100<<20 ||
		c.ConfigSync.MaxBatchBytes < c.ConfigSync.MaxFileBytes || c.ConfigSync.MaxBatchBytes > 500<<20 ||
		c.ConfigSync.ManifestContract != "paperboat-manifest-v1" ||
		c.ConfigSync.ManifestMaxBytes < 1 || c.ConfigSync.ManifestMaxBytes > 4<<20 ||
		c.ConfigSync.ManifestMaxLines < 1 || c.ConfigSync.ManifestMaxLines > 65536 ||
		c.ConfigSync.ManifestMaxPatternBytes < 1 || c.ConfigSync.ManifestMaxPatternBytes > 8192 {
		errs = append(errs, fmt.Errorf("config_sync manifest and size limits are invalid"))
	}
	if c.ConfigSync.Mode != "disabled" && c.ConfigSync.Mode != "read_only" && c.ConfigSync.Mode != "leased_writes" {
		errs = append(errs, fmt.Errorf("config_sync.mode must be disabled, read_only, or leased_writes"))
	}
	if c.ConfigSync.Debounce < time.Second || c.ConfigSync.Debounce > 5*time.Minute ||
		c.ConfigSync.MinPushInterval < c.ConfigSync.Debounce || c.ConfigSync.MinPushInterval > 24*time.Hour ||
		c.ConfigSync.MaxDirtyDelay < c.ConfigSync.Debounce || c.ConfigSync.MaxDirtyDelay > 24*time.Hour ||
		c.ConfigSync.RemotePollInterval < time.Second || c.ConfigSync.RemotePollInterval > time.Hour ||
		c.ConfigSync.RetryLimit < 1 || c.ConfigSync.RetryLimit > 20 ||
		c.ConfigSync.ShutdownFlushTimeout < time.Second || c.ConfigSync.ShutdownFlushTimeout > 10*time.Minute ||
		c.ConfigSync.StaleHeartbeatAfter <= 0 || c.ConfigSync.SummaryLimit < 1 || c.ConfigSync.SummaryLimit > 1000 ||
		strings.TrimSpace(c.ConfigSync.PolicyRevision) == "" || strings.TrimSpace(c.ConfigSync.WarningRevision) == "" {
		errs = append(errs, fmt.Errorf("config_sync timing, retention, and policy revision are required"))
	}
	if strings.TrimSpace(c.CLIAuth.VerificationURL) == "" || strings.TrimSpace(c.CLIAuth.MachinesURL) == "" || strings.TrimSpace(c.CLIAuth.ClientID) == "" || len(c.CLIAuth.AllowedScopes) == 0 {
		errs = append(errs, fmt.Errorf("cli_auth verification_url, machines_url, client_id, and allowed_scopes are required"))
	}
	for _, requiredScope := range []string{"machines:read", "machines:connect", "previews:read", "previews:write", "tunnels:read", "tunnels:write", "operations:read", "operations:write"} {
		found := false
		for _, configuredScope := range c.CLIAuth.AllowedScopes {
			if configuredScope == requiredScope {
				found = true
				break
			}
		}
		if !found {
			errs = append(errs, fmt.Errorf("cli_auth.allowed_scopes must include %s for one-shot CLI enrollment", requiredScope))
		}
	}
	if verificationURL, err := url.Parse(c.CLIAuth.VerificationURL); err != nil || (verificationURL.Scheme != "http" && verificationURL.Scheme != "https") || verificationURL.Host == "" {
		errs = append(errs, fmt.Errorf("cli_auth.verification_url must be an absolute http or https URL"))
	}
	if machinesURL, err := url.Parse(c.CLIAuth.MachinesURL); err != nil || (machinesURL.Scheme != "http" && machinesURL.Scheme != "https") || machinesURL.Host == "" {
		errs = append(errs, fmt.Errorf("cli_auth.machines_url must be an absolute http or https URL"))
	}
	if c.CLIAuth.DeviceGrantLifetime <= 0 || c.CLIAuth.AccessTokenLifetime <= 0 || c.CLIAuth.RefreshTokenLifetime <= 0 || c.CLIAuth.PollInterval <= 0 || c.CLIAuth.ClientSessionTouchInterval <= 0 {
		errs = append(errs, fmt.Errorf("cli_auth lifetimes and poll_interval must be positive"))
	}
	if c.CLIAuth.MaxClientLabelLength <= 0 || c.CLIAuth.NetworkRequestsPerMinute <= 0 || c.CLIAuth.GrantPollsPerMinute <= 0 || c.CLIAuth.AccountActionsPerMinute <= 0 {
		errs = append(errs, fmt.Errorf("cli_auth limits must be positive"))
	}
	if c.CLIAuth.MintJWKSMaxAge <= 0 {
		errs = append(errs, fmt.Errorf("cli_auth.mint_jwks_max_age must be positive"))
	}
	if c.CLIAuth.MintProofLifetime <= 0 || c.CLIAuth.MintProofLifetime > 5*time.Minute {
		errs = append(errs, fmt.Errorf("cli_auth.mint_proof_lifetime must be positive and at most five minutes"))
	}
	if c.Access.ConnectReadyTimeout <= 0 {
		errs = append(errs, fmt.Errorf("access.connect_ready_timeout must be positive"))
	}
	if c.Access.ConnectPollInterval <= 0 || c.Access.ConnectPollInterval > c.Access.ConnectReadyTimeout {
		errs = append(errs, fmt.Errorf("access.connect_poll_interval must be positive and no greater than connect_ready_timeout"))
	}
	transfer := c.Access.FileTransfer
	if strings.TrimSpace(transfer.Revision) == "" || transfer.AutomaticMaxBatchBytes < 1 || transfer.AutomaticMaxBatchBytes > 2_000_000_000 || transfer.MaxBatchFiles < 1 || transfer.MaxBatchFiles > 10_000 || transfer.MaxConcurrentTransfers < 1 || transfer.MaxConcurrentTransfers > 2 || transfer.Retention <= 0 || transfer.DeliveryTimeout <= 0 || transfer.MaxPendingSpoolBytes < transfer.AutomaticMaxBatchBytes {
		errs = append(errs, fmt.Errorf("access.file_transfer policy is invalid"))
	}
	diagnosticsConfigured := strings.TrimSpace(c.Diagnostics.ObjectEndpoint) != "" || strings.TrimSpace(c.Diagnostics.ObjectRegion) != "" || strings.TrimSpace(c.Diagnostics.ObjectBucket) != "" || strings.TrimSpace(c.Secrets.DiagnosticsAccessKey) != "" || strings.TrimSpace(c.Secrets.DiagnosticsSecretKey) != ""
	if diagnosticsConfigured {
		endpoint, err := url.Parse(c.Diagnostics.ObjectEndpoint)
		if err != nil || endpoint.Host == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || endpoint.Path != "" || endpoint.Scheme != "https" && !(c.Environment != EnvironmentProduction && endpoint.Scheme == "http") {
			errs = append(errs, fmt.Errorf("diagnostics.object_endpoint must be an HTTPS origin"))
		}
		if !validStorageName(c.Diagnostics.ObjectRegion, 1, 128) || !validStorageName(c.Diagnostics.ObjectBucket, 3, 63) || c.Diagnostics.Retention < 24*time.Hour || c.Diagnostics.Retention > 30*24*time.Hour || len(c.Secrets.DiagnosticsAccessKey) < 3 || len(c.Secrets.DiagnosticsSecretKey) < 8 {
			errs = append(errs, fmt.Errorf("diagnostics object storage configuration is incomplete or invalid"))
		}
	} else if c.Environment == EnvironmentProduction {
		errs = append(errs, fmt.Errorf("diagnostics object storage is required in production"))
	}
	receiptEmailConfigured := strings.TrimSpace(c.Notifications.ReceiptEmailEndpoint) != "" || strings.TrimSpace(c.Notifications.ReceiptEmailFrom) != "" || strings.TrimSpace(c.Secrets.ReceiptEmailToken) != ""
	if receiptEmailConfigured {
		endpoint, err := url.Parse(c.Notifications.ReceiptEmailEndpoint)
		if err != nil || endpoint.Host == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || endpoint.Scheme != "https" && !(c.Environment != EnvironmentProduction && endpoint.Scheme == "http") || strings.TrimSpace(c.Notifications.ReceiptEmailFrom) == "" || strings.ContainsAny(c.Notifications.ReceiptEmailFrom, "\r\n\x00") || len(c.Secrets.ReceiptEmailToken) < 8 {
			errs = append(errs, fmt.Errorf("receipt email delivery configuration is incomplete or invalid"))
		}
	}
	if strings.TrimSpace(c.GitHub.OAuthAuthorizeURL) == "" || strings.TrimSpace(c.GitHub.OAuthTokenURL) == "" {
		errs = append(errs, fmt.Errorf("github oauth urls are required"))
	}
	if len(c.GitHub.OAuthScopes) == 0 {
		errs = append(errs, fmt.Errorf("github.oauth_scopes is required"))
	}
	if strings.TrimSpace(c.GitHub.AppID) != "" && !githubAppSlug.MatchString(c.GitHub.AppSlug) {
		errs = append(errs, fmt.Errorf("github.app_slug is required with github.app_id: the App's name in its GitHub address"))
	}
	if strings.TrimSpace(c.GitHub.ConfigRepoName) == "" || strings.TrimSpace(c.GitHub.ConfigRepoBranch) == "" {
		errs = append(errs, fmt.Errorf("github config repo name and branch are required"))
	}
	if runtimeDomain, err := url.Parse("https://" + strings.TrimSpace(c.RuntimeBaseDomain)); err != nil || runtimeDomain.Hostname() != strings.TrimSpace(c.RuntimeBaseDomain) || runtimeDomain.Port() != "" {
		errs = append(errs, fmt.Errorf("runtime_base_domain must be a DNS hostname"))
	}
	if (c.LocalAccessBaseDomain != "" || c.Environment == EnvironmentProduction) && !validEndpointBaseDomain(c.LocalAccessBaseDomain) {
		errs = append(errs, fmt.Errorf("local_access_base_domain must be a DNS hostname"))
	}
	if c.LocalAccessBaseDomain != "" || len(c.SSHEndings) != 0 {
		if _, err := sshnames.New(c.LocalAccessBaseDomain, c.PublishedSSHEndings()); err != nil {
			errs = append(errs, fmt.Errorf("ssh_endings: %w", err))
		}
	}
	if !validEndpointBaseDomain(c.Preview.BaseDomain) {
		errs = append(errs, fmt.Errorf("preview.base_domain must be a DNS hostname"))
	}
	if !validEndpointBaseDomain(c.Tunnel.BaseDomain) {
		errs = append(errs, fmt.Errorf("tunnel.base_domain must be a DNS hostname"))
	}
	if c.Tunnel.AddressMoveTimeout < 30*time.Second || c.Tunnel.AddressCooldown < time.Minute {
		errs = append(errs, fmt.Errorf("tunnel.address_move_timeout must be at least 30s and tunnel.address_cooldown at least 1m"))
	}
	if err := c.Certificates.Validate(c.Environment); err != nil {
		errs = append(errs, err)
	}
	if len(c.Secrets.SessionKeys) == 0 || c.Secrets.EncryptionKey == "" {
		errs = append(errs, fmt.Errorf("session and encryption secrets are required"))
	}
	if c.Secrets.EncryptionKey != "" && !secrets.ValidRing(c.Secrets.EncryptionKey) {
		errs = append(errs, fmt.Errorf("the encryption key ring must be keys separated by single commas, newest first, none empty"))
	}
	if c.Secrets.EdgeControlCredential != "" && len(c.Secrets.EdgeControlCredential) < 32 {
		errs = append(errs, fmt.Errorf("edge control credential must be at least 32 characters"))
	}
	workOSClientID := strings.TrimSpace(c.Secrets.WorkOSClientID)
	workOSAPIKey := strings.TrimSpace(c.Secrets.WorkOSAPIKey)
	if (workOSClientID == "") != (workOSAPIKey == "") {
		errs = append(errs, errors.New("WorkOS client ID and API key must be configured together"))
	}
	if issuer := strings.TrimSpace(c.MCP.AuthorizationServer); issuer != "" {
		u, err := url.Parse(issuer)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			errs = append(errs, errors.New("the MCP authorization server must be the AuthKit issuer, https://<authkit domain> (PAPERBOAT_MCP_AUTHORIZATION_SERVER)"))
		}
		if c.MCP.MaxAuthorizationAge < time.Hour {
			errs = append(errs, errors.New("mcp.max_authorization_age must be at least one hour"))
		}
		if c.MCP.ApprovalTTL < time.Minute || c.MCP.ApprovalTTL > time.Hour || c.MCP.MaxPendingApprovals < 1 || c.MCP.MaxInFlightCalls < 1 {
			errs = append(errs, errors.New("mcp.approval_ttl must be one minute to one hour; mcp.max_pending_approvals and mcp.max_in_flight_calls at least 1"))
		}
		if workOSAPIKey == "" {
			errs = append(errs, errors.New("the hosted MCP endpoint needs the WorkOS API key, to revoke expired authorizations"))
		}
	}
	// GitHub OAuth serves config sync, an optional feature: both or neither, in every environment.
	if (strings.TrimSpace(c.Secrets.GitHubClientID) == "") != (strings.TrimSpace(c.Secrets.GitHubClientSecret) == "") {
		errs = append(errs, errors.New("GitHub client ID and secret must be configured together (PAPERBOAT_GITHUB_CLIENT_ID, PAPERBOAT_GITHUB_CLIENT_SECRET)"))
	}
	if workOSClientID != "" && workOSAPIKey != "" {
		providerURL, err := url.Parse(c.Providers.WorkOS.BaseURL)
		if err != nil || providerURL.Scheme != "https" || !strings.EqualFold(providerURL.Host, "api.workos.com") || providerURL.Path != "" && providerURL.Path != "/" || providerURL.RawQuery != "" || providerURL.Fragment != "" || providerURL.User != nil {
			errs = append(errs, errors.New("WorkOS base URL must be https://api.workos.com"))
		}
	}
	if c.Environment == EnvironmentProduction {
		if !c.Certificates.Enabled {
			errs = append(errs, fmt.Errorf("managed certificates are required in production"))
		}
		if len(c.HTTP.AllowedOrigins) == 0 {
			errs = append(errs, fmt.Errorf("http.allowed_origins is required in production"))
		}
		if c.Secrets.WorkOSAPIKey == "" || c.Secrets.WorkOSClientID == "" {
			errs = append(errs, fmt.Errorf("production provider secrets are required: PAPERBOAT_WORKOS_CLIENT_ID and PAPERBOAT_WORKOS_API_KEY"))
		}
		if len(c.Secrets.EdgeControlCredential) < 32 {
			errs = append(errs, fmt.Errorf("production edge control credential is required: set PAPERBOAT_STATE_DIRECTORY or PAPERBOAT_EDGE_CONTROL_CREDENTIAL_FILE"))
		}
		if strings.TrimSpace(c.CLIAuth.MintActiveKeyID) == "" || len(c.Secrets.MintSigningKeys) == 0 {
			errs = append(errs, fmt.Errorf("production mint active key id and signing keys are required: set PAPERBOAT_STATE_DIRECTORY or PAPERBOAT_MINT_SIGNING_KEYS_FILE"))
		}
		// The encryption key is a ring ("newest,older"): every key in it must be strong.
		for _, secret := range append(slices.Clone(c.Secrets.SessionKeys), secrets.Split(c.Secrets.EncryptionKey)...) {
			if strings.Contains(secret, "development") || len(secret) < 32 {
				errs = append(errs, fmt.Errorf("production secrets must be strong and non-development: set PAPERBOAT_STATE_DIRECTORY to generate them"))
				break
			}
		}
	}
	return errors.Join(errs...)
}

func (c Certificates) Validate(environment Environment) error {
	if !c.Enabled {
		return nil
	}
	var errs []error
	if strings.TrimSpace(c.DirectoryURL) == "" {
		errs = append(errs, fmt.Errorf("certificates.directory_url is required when certificates are enabled"))
	} else if parsed, err := url.Parse(c.DirectoryURL); err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Scheme != "https" && !(environment != EnvironmentProduction && parsed.Scheme == "http" && net.ParseIP(parsed.Hostname()) != nil && net.ParseIP(parsed.Hostname()).IsLoopback()) {
		errs = append(errs, fmt.Errorf("certificates.directory_url must be HTTPS (or loopback HTTP outside production)"))
	}
	for name, value := range map[string]string{
		"account_key_reference":             c.AccountKeyReference,
		"master_key_reference":              c.MasterKeyReference,
		"distribution_credential_reference": c.DistributionCredentialReference,
		"owner_id":                          c.OwnerID,
	} {
		if !validCertificateReference(value) {
			errs = append(errs, fmt.Errorf("certificates.%s is required and must be a safe reference: set PAPERBOAT_STATE_DIRECTORY to generate it", name))
		}
	}
	if c.ChallengeType() == CertificateChallengeDNS01 && !validCertificateReference(c.DNSTokenReference) {
		errs = append(errs, fmt.Errorf("certificates.dns_token_reference is required and must be a safe reference: set PAPERBOAT_CERTIFICATES_DNS_TOKEN_FILE to a file holding the Cloudflare DNS token"))
	}
	switch c.ChallengeType() {
	case CertificateChallengeDNS01:
		errs = append(errs, c.validateDNS01()...)
	case CertificateChallengeHTTP01:
		if environment == EnvironmentProduction {
			errs = append(errs, fmt.Errorf("certificates.challenge %s (PAPERBOAT_CERTIFICATES_CHALLENGE) is for staging only and is refused in production", CertificateChallengeHTTP01))
		}
	default:
		errs = append(errs, fmt.Errorf("certificates.challenge must be %s or %s", CertificateChallengeDNS01, CertificateChallengeHTTP01))
	}
	if host, port, err := net.SplitHostPort(strings.TrimSpace(c.CAAResolver)); err != nil || host == "" || port == "" {
		errs = append(errs, fmt.Errorf("certificates.caa_resolver must be host:port"))
	}
	if strings.TrimSpace(c.Issuer) == "" || !validConfigMetadata(c.Issuer, 128) {
		errs = append(errs, fmt.Errorf("certificates.issuer is required"))
	}
	if c.AccountEmail != "" && (strings.TrimSpace(c.AccountEmail) != c.AccountEmail || strings.ContainsAny(c.AccountEmail, "\r\n\x00") || len(c.AccountEmail) > 256) {
		errs = append(errs, fmt.Errorf("certificates.account_email is invalid"))
	}
	if c.LockTTL < 0 || c.LockTTL > 15*time.Minute || c.DistributionTimeout < 0 || c.DistributionTimeout > 2*time.Minute || c.MaxCertificateLifetime < 0 || c.MaxCertificateLifetime > 90*24*time.Hour || c.ACMETimeout < 0 || c.ACMETimeout > 10*time.Minute || c.PropagationTimeout < 0 || c.PropagationTimeout > 10*time.Minute || c.CleanupTimeout < 0 || c.CleanupTimeout > 2*time.Minute || c.PollInterval < 0 || c.PollInterval > time.Minute || c.RetryBase < 0 || c.RetryBase > time.Minute || c.RetryMax < 0 || c.RetryMax > 2*time.Minute || c.MaxAttempts < 0 || c.MaxAttempts > 8 {
		errs = append(errs, fmt.Errorf("certificates timing and retry bounds are invalid"))
	}
	return errors.Join(errs...)
}

// CertificateChallengeDNS01 and CertificateChallengeHTTP01 are the only ACME
// challenge types. http-01 is a staging path: it is refused in production.
const (
	CertificateChallengeDNS01  = "dns-01"
	CertificateChallengeHTTP01 = "http-01"
)

// ChallengeType is the ACME challenge in use: the configured one, or dns-01 when none is set, so a configuration
// written before the switch (or a test fixture) keeps its meaning.
func (c Certificates) ChallengeType() string {
	if strings.TrimSpace(c.Challenge) == "" {
		return CertificateChallengeDNS01
	}
	return c.Challenge
}

// validateDNS01 checks the Cloudflare zones and challenge delegation that only
// the DNS-01 challenge needs.
func (c Certificates) validateDNS01() []error {
	var errs []error
	if strings.TrimSpace(c.DNSProvider) != "cloudflare" {
		errs = append(errs, fmt.Errorf("certificates.dns_provider must be cloudflare"))
	}
	if !validConfigMetadata(c.DNSZoneID, 128) {
		errs = append(errs, fmt.Errorf("certificates.dns_zone_id is required: set PAPERBOAT_CERTIFICATES_DNS_ZONE_ID to the Cloudflare zone id"))
	}
	if !validConfigMetadata(c.PublicDNSZoneID, 128) {
		errs = append(errs, fmt.Errorf("certificates.public_dns_zone_id is required"))
	}
	if !validEndpointBaseDomain(c.ChallengeZone) {
		errs = append(errs, fmt.Errorf("certificates.challenge_zone must be a DNS hostname"))
	}
	if c.DNSWriteBase != "" && !validEndpointBaseDomain(c.DNSWriteBase) {
		errs = append(errs, fmt.Errorf("certificates.dns_write_base must be a DNS hostname"))
	}
	return errs
}

func validCertificateReference(value string) bool {
	if !validConfigMetadata(value, 256) {
		return false
	}
	if strings.Contains(strings.ToLower(value), "begin ") || strings.Contains(strings.ToLower(value), "private key") {
		return false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '-' || character == '_' || character == '.' || character == ':' || character == '/') {
			return false
		}
	}
	return true
}

func validConfigMetadata(value string, maximum int) bool {
	return value != "" && len(value) <= maximum && strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\r\n\x00")
}

func validStorageName(value string, minimum, maximum int) bool {
	value = strings.TrimSpace(value)
	if len(value) < minimum || len(value) > maximum {
		return false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '-' || character == '.' || character == '_') {
			return false
		}
	}
	return true
}

func splitCSV(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func validEndpointBaseDomain(raw string) bool {
	domain := strings.TrimSpace(raw)
	if domain == "" || domain != raw || domain != strings.ToLower(domain) || len(domain) > 253 || strings.HasSuffix(domain, ".") {
		return false
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, char := range label {
			if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
				return false
			}
		}
	}
	return true
}

// Published is the file transfer policy as clients receive it (the access descriptor).
func (p FileTransferPolicy) Published() terminalprotocol.FileTransferPolicy {
	return terminalprotocol.FileTransferPolicy{
		Revision: p.Revision, MaxBatchFiles: p.MaxBatchFiles, AutomaticMaxBatchBytes: p.AutomaticMaxBatchBytes,
		MaxConcurrentTransfers: p.MaxConcurrentTransfers, RetentionSeconds: int64(p.Retention / time.Second),
		DeliveryTimeoutSeconds: int64(p.DeliveryTimeout / time.Second), MaxPendingSpoolBytes: p.MaxPendingSpoolBytes,
	}
}

// TrustedBrowserOrigins lists every origin allowed to sign in and to send cookie-authenticated unsafe requests, primary first.
func (h HTTPConfig) TrustedBrowserOrigins() []string {
	var out []string
	for _, o := range append([]string{h.BrowserLoginOrigin}, h.BrowserLoginExtraOrigins...) {
		if o = strings.TrimSuffix(strings.TrimSpace(o), "/"); o != "" {
			out = append(out, o)
		}
	}
	return out
}
