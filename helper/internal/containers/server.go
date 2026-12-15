package containers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A server installation runs the Paperboat control plane on this host: a one-shot migration against the database the
// owner runs (production's own database host), then the server, and Caddy in front of it for public HTTPS. It lives
// in the same protected state directory and systemd unit as a relay or edge installation, with its own configuration
// file, so pbh's update, rollback, status, logs and uninstall paths serve every mode. Prior art: NetBird's
// getting-started.sh writes Caddy plus management from a domain and an email
// (~/ref/netbird/infrastructure_files/getting-started.sh); Headscale needs only server_url and generates its keys
// (~/ref/headscale/docs/ref/config-example.yaml).

// TLSACME has Caddy take Let's Encrypt certificates (the names must resolve to this host and ports 80/443 be open to
// the internet); TLSInternal has it sign them with its own CA, for a private or LAN install Let's Encrypt cannot reach.
const (
	TLSACME     = "acme"
	TLSInternal = "internal"
)

// ProxyCAFile is where install copies the proxy's own CA certificate with TLSInternal, for clients to trust.
func ProxyCAFile(dir string) string { return filepath.Join(dir, "server", "internal-ca.crt") }

// proxyCAInContainer is the root certificate of Caddy's local CA in its data volume.
const proxyCAInContainer = "/data/caddy/pki/authorities/local/root.crt"

// ServerConfigFile is the server installation's configuration in the state directory.
const ServerConfigFile = "server.json"

// ServerImages are the container images of a server installation; each pbh release names its own.
type ServerImages struct {
	Server string `json:"server"`
	Proxy  string `json:"proxy"`
}

// ServerConfig is what the owner chose at install. Secrets never appear here: they are files in ServerSecretsDir.
type ServerConfig struct {
	Domain string `json:"domain"`
	Email  string `json:"email"`
	TLS    string `json:"tls,omitempty"` // TLSACME (default) or TLSInternal
	// The Cloudflare zones the server issues its certificates in with DNS-01 (the server requires managed certificates
	// in production). PublicDNSZoneID (previews and tunnels) defaults to DNSZoneID. The API token is a secret file.
	DNSZoneID       string `json:"dns_zone_id"`
	PublicDNSZoneID string `json:"public_dns_zone_id,omitempty"`
	MailFrom        string `json:"mail_from,omitempty"`
	// The S3-compatible object store support diagnostics are uploaded to (the server requires all three in production,
	// and refuses an endpoint that is not an https origin). Its keys are secrets.
	DiagnosticsEndpoint string       `json:"diagnostics_endpoint"`
	DiagnosticsRegion   string       `json:"diagnostics_region"`
	DiagnosticsBucket   string       `json:"diagnostics_bucket"`
	Images              ServerImages `json:"images"`
}

// Secret files of a server installation, in ServerSecretsDir.
const (
	SecretWorkOSClientID = "workos-client-id"
	SecretWorkOSAPIKey   = "workos-api-key"
	SecretDNSToken       = "dns-token"
	SecretDatabaseURL    = "database-url"
	SecretStripeAPIKey   = "stripe-api-key"
	SecretStripeWebhook  = "stripe-webhook-secret"
	SecretResendAPIKey   = "resend-api-key"
	SecretDiagAccessKey  = "diagnostics-access-key"
	SecretDiagSecretKey  = "diagnostics-secret-key"
	maxServerSecretBytes = 64 << 10
	maxServerConfigBytes = 64 << 10
)

// serverSlots are the two loopback addresses a server runs on: the serving one, and during an upgrade the new one
// beside it. The proxy is the only way in, so which slot serves changes only in its configuration.
var serverSlots = map[string]string{"a": "127.0.0.1:8080", "b": "127.0.0.1:8081"}

// otherSlot is the slot an upgrade starts the new server in.
func otherSlot(slot string) string {
	if slot == "a" {
		return "b"
	}
	return "a"
}

// ServerEnvFile holds the operator's extra, non-secret server settings (pbh install --env-file), owner-only.
func ServerEnvFile(dir string) string { return filepath.Join(dir, "server", "env") }

// ServerSecretsDir holds the owner-only secret files; the server reads them by path (*_FILE), never from env values.
func ServerSecretsDir(dir string) string { return filepath.Join(dir, "server", "secrets") }

// serverDataDir is the server's own writable state (the keys it generates on first start).
func serverDataDir(dir string) string { return filepath.Join(dir, "server", "data") }

func caddyfilePath(dir string) string { return filepath.Join(dir, "server", "Caddyfile") }

// APIHost is the public name of the server's API under the base domain (the server derives the same name).
func (c ServerConfig) APIHost() string { return "api." + c.Domain }

// DownloadHost serves the installer and release metadata (the server's derived release base URL).
func (c ServerConfig) DownloadHost() string { return "get." + c.Domain }

// ReleasesRoot is the host directory the release workflow publishes the signed TUF origin into
// (.github/workflows/release.yml, as releases/current, swapped atomically). The server and the proxy mount the parent,
// so a swap is seen without a restart. A variable so tests use their own directory.
var ReleasesRoot = "/opt/paperboat/releases"

// releasesInContainer is where both containers see ReleasesRoot; the server's production release directory is its
// current/ (server/internal/config/domain.go).
const releasesInContainer = "/srv/paperboat-releases"

var (
	bucketPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionPattern   = regexp.MustCompile(`^[a-z0-9-]{1,128}$`)
	endpointPattern = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?$`)
	domainLabel     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	dnsZonePattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// ValidDomain reports whether d is a lowercase DNS name of at least two labels, without port or trailing dot.
func ValidDomain(d string) bool {
	labels := strings.Split(d, ".")
	if len(d) > 240 || len(labels) < 2 || net.ParseIP(d) != nil {
		return false
	}
	for _, label := range labels {
		if !domainLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// ValidEmail accepts a bare address that is safe to write into the Caddyfile and the server environment.
func ValidEmail(e string) bool {
	address, err := mail.ParseAddress(e)
	return err == nil && address.Address == e && address.Name == "" && len(e) <= 254 && !strings.ContainsAny(e, " \t\r\n{}\"'#`")
}

// Validate checks every field that reaches a command line, a file or the server's environment.
func (c ServerConfig) Validate() error {
	if !ValidDomain(c.Domain) {
		return errors.New("the domain must be a lowercase DNS name such as paperboat.example.com")
	}
	if !ValidEmail(c.Email) {
		return errors.New("the email must be a plain address such as ops@example.com")
	}
	if c.TLS != TLSACME && c.TLS != TLSInternal {
		return errors.New("--tls must be acme or internal")
	}
	if !dnsZonePattern.MatchString(c.DNSZoneID) || (c.PublicDNSZoneID != "" && !dnsZonePattern.MatchString(c.PublicDNSZoneID)) {
		return errors.New("the server needs the Cloudflare zone ID its certificates are issued in: give --dns-zone-id (one word) and --dns-token-file")
	}
	if !bucketPattern.MatchString(c.DiagnosticsBucket) || !regionPattern.MatchString(c.DiagnosticsRegion) {
		return errors.New("the server needs an S3-compatible object store for support diagnostics: give --diagnostics-bucket (3-63 lowercase letters, digits, dots, hyphens), --diagnostics-region and the two key files")
	}
	if !endpointPattern.MatchString(c.DiagnosticsEndpoint) {
		return errors.New("--diagnostics-endpoint must be the https origin of the object store (no path), such as https://s3.example.com")
	}
	if c.MailFrom != "" && !ValidEmail(c.MailFrom) {
		return errors.New("the mail sender must be a plain address")
	}
	if !imagePattern.MatchString(c.Images.Server) || !imagePattern.MatchString(c.Images.Proxy) {
		return errors.New("the server and proxy images are missing or invalid")
	}
	return nil
}

// ServerInstalled reports whether dir holds a server installation.
func ServerInstalled(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ServerConfigFile))
	return err == nil
}

// LoadServerConfig reads and validates the owner-only server configuration.
func LoadServerConfig(dir string) (ServerConfig, error) {
	var c ServerConfig
	data, err := readPrivateFile(filepath.Join(dir, ServerConfigFile), maxServerConfigBytes)
	if err != nil {
		return c, err
	}
	// A field another pbh release wrote is ignored (an update, or a rollback to this one).
	if err := json.Unmarshal(data, &c); err != nil {
		return c, errors.New("the server configuration is not valid JSON")
	}
	if err := c.Validate(); err != nil {
		return c, fmt.Errorf("the server configuration is invalid: %w", err)
	}
	return c, nil
}

// SaveServerConfig replaces the configuration atomically, owner-only.
func SaveServerConfig(dir string, c ServerConfig) error {
	if err := c.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return WritePrivateFile(filepath.Join(dir, ServerConfigFile), data)
}

// WritePrivateFile publishes data at path whole and owner-only, creating its directory owner-only.
func WritePrivateFile(path string, data []byte) error {
	if !filepath.IsAbs(path) {
		return errors.New("installation path must be absolute")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(0o600); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// readPrivateFile reads an owner-only regular file of at most limit bytes.
func readPrivateFile(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > limit {
		return nil, fmt.Errorf("%s must be an owner-only regular file of at most %d bytes", path, limit)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, limit))
}

// ReadServerSecret returns one secret's value, or "" when the installation has none.
func ReadServerSecret(dir, name string) (string, error) {
	data, err := readPrivateFile(filepath.Join(ServerSecretsDir(dir), name), maxServerSecretBytes)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(data)), err
}

// WriteServerSecret stores one secret owner-only. Empty or multi-line values are refused.
func WriteServerSecret(dir, name, value string) error {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, "\r\n\x00") || len(value) > maxServerSecretBytes {
		return fmt.Errorf("the %s must be one non-empty line", name)
	}
	return WritePrivateFile(filepath.Join(ServerSecretsDir(dir), name), []byte(value+"\n"))
}

func serverSecretPath(dir, name string) string { return filepath.Join(ServerSecretsDir(dir), name) }

// serverEnvironment is the server container's whole configuration: the few real inputs, and the paths of the secret
// files. Everything else the server derives from the domain or generates itself on first start.
func serverEnvironment(dir string, c ServerConfig, address string, in ServerInputs) []string {
	secret := func(name string) string { return serverSecretPath(dir, name) }
	env := []string{
		"PAPERBOAT_ENV=production",
		"PAPERBOAT_HTTP_ADDRESS=" + address,
		"PAPERBOAT_DOMAIN=" + c.Domain, // the server derives api., app., apps. and its other names from it
		"PAPERBOAT_STATE_DIRECTORY=" + serverDataDir(dir),
		"PAPERBOAT_RELEASE_BASE_URL=https://" + c.DownloadHost(), // the host Caddy serves the signed origin on
		// The signed origin the release workflow publishes (/tuf metadata, client update floors), mounted read-only.
		"PAPERBOAT_RELEASE_DIRECTORY=" + releasesInContainer + "/current",
		"PAPERBOAT_DATABASE_DSN_FILE=" + secret(SecretDatabaseURL),
		"PAPERBOAT_WORKOS_CLIENT_ID_FILE=" + secret(SecretWorkOSClientID),
		"PAPERBOAT_WORKOS_API_KEY_FILE=" + secret(SecretWorkOSAPIKey),
		"PAPERBOAT_CERTIFICATES_ACCOUNT_EMAIL=" + c.Email,
		"PAPERBOAT_OPERATOR_EMAIL=" + c.Email,
		"PAPERBOAT_DIAGNOSTICS_OBJECT_REGION=" + c.DiagnosticsRegion,
		"PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET=" + c.DiagnosticsBucket,
		"PAPERBOAT_DIAGNOSTICS_ACCESS_KEY_FILE=" + secret(SecretDiagAccessKey),
		"PAPERBOAT_DIAGNOSTICS_SECRET_KEY_FILE=" + secret(SecretDiagSecretKey),
	}
	// Path-style addressing works with AWS S3 and with self-hosted stores (MinIO, R2), which have no bucket host names.
	env = append(env, "PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT="+c.DiagnosticsEndpoint, "PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE=true")
	env = append(env, "PAPERBOAT_CERTIFICATES_DNS_ZONE_ID="+c.DNSZoneID, "PAPERBOAT_CERTIFICATES_DNS_TOKEN_FILE="+secret(SecretDNSToken))
	if c.PublicDNSZoneID != "" {
		env = append(env, "PAPERBOAT_CERTIFICATES_PUBLIC_DNS_ZONE_ID="+c.PublicDNSZoneID)
	}
	if fileExists(filepath.Join(in.Secrets, SecretStripeAPIKey)) {
		env = append(env, "PAPERBOAT_STRIPE_API_KEY_FILE="+secret(SecretStripeAPIKey), "PAPERBOAT_STRIPE_WEBHOOK_SECRET_FILE="+secret(SecretStripeWebhook))
	}
	if fileExists(filepath.Join(in.Secrets, SecretResendAPIKey)) {
		env = append(env, "PAPERBOAT_RESEND_API_KEY_FILE="+secret(SecretResendAPIKey), "PAPERBOAT_MAIL_FROM="+c.MailFrom)
	}
	// The proxy is pbh's own Caddy on loopback: the server takes the client address it forwards. An operator's file
	// that names proxies in front of it (and loopback with them) wins.
	if !envFileSets(in.EnvFile, "PAPERBOAT_TRUSTED_PROXY_CIDRS") {
		env = append(env, "PAPERBOAT_TRUSTED_PROXY_CIDRS=127.0.0.1/32,::1/128")
	}
	// The image embeds Paperboat's own error-reporting DSN: a self-hosted server reports nothing unless its owner
	// puts a DSN of their own beside the installation (the same file the relay and edge read).
	if in.DSNFile != "" {
		env = append(env, "PAPERBOAT_SENTRY_ENABLED=true", "PAPERBOAT_SENTRY_DSN_FILE="+filepath.Join(dir, SentryDSNFile))
	} else {
		env = append(env, "PAPERBOAT_SENTRY_ENABLED=false")
	}
	return env
}

// envFileSets reports whether the env file (pbh's normalized copy, KEY=value lines) sets name.
func envFileSets(path, name string) bool {
	data, err := os.ReadFile(path)
	return err == nil && slices.ContainsFunc(strings.Split(string(data), "\n"), func(line string) bool {
		return strings.HasPrefix(line, name+"=")
	})
}

func fileExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// serverRoute is where the proxy sends API and download requests: the serving server alone, or during an upgrade
// both. A request with NextServerHeader asks for the new version: it goes to the new server while it is healthy
// (lb_policy first over active /readyz checks), else to the serving one; a probe device sends it to reach the new
// server before any user. Everyone else is placed by weight and kept there by a cookie, so a browser stays on one
// version (lb_policy cookie with a weighted fallback, which also places a client again when its server fails the
// checks): the canary route of the Compose rollout this replaces.
// https://caddyserver.com/docs/caddyfile/directives/reverse_proxy#load-balancing
type serverRoute struct {
	Serving   string // loopback address of the serving server
	Candidate string // the new server's, "" without an upgrade
	Share     int    // percent of new clients placed on the candidate, 1 to 99
	// Key signs the sticky cookie, new for each upgrade: with two fixed slots, a cookie from an earlier upgrade names
	// the port this upgrade's new server runs on, and would send its holder there unweighted.
	Key string
}

// NextServerHeader is the header that, with the value "next", sends a request to the new server of an upgrade
// when there is one.
const NextServerHeader = "Paperboat-Route"

// serverCookie names the proxy's sticky upstream cookie.
const serverCookie = "pb_server"

// proxyAdmin is Caddy's admin endpoint: a socket on the container's own tmpfs, so only `docker exec` (root) reaches it
// to reload the configuration; on the host network a TCP admin would let any local process reconfigure the proxy.
const proxyAdmin = "unix//config/caddy-admin.sock"

func reverseProxy(upstreams []string, policy string) string {
	block := "reverse_proxy " + strings.Join(upstreams, " ") + " {\n"
	if policy != "" {
		block += "\t" + strings.ReplaceAll(policy, "\n", "\n\t") + "\n\thealth_uri /readyz\n\thealth_interval 2s\n\thealth_timeout 2s\n"
	}
	return block + "\tstream_close_delay 10m\n\ttransport http {\n\t\tkeepalive 50s\n\t}\n}"
}

// upstream is the routing of one site, indented for its block.
func (r serverRoute) upstream() string {
	if r.Candidate == "" {
		return reverseProxy([]string{r.Serving}, "")
	}
	users := reverseProxy([]string{r.Serving, r.Candidate}, fmt.Sprintf("lb_policy cookie %s %s {\n\tfallback weighted_round_robin %d %d\n}", serverCookie, r.Key, 100-r.Share, r.Share))
	next := reverseProxy([]string{r.Candidate, r.Serving}, "lb_policy first")
	indent := func(s string) string { return "\t" + strings.ReplaceAll(s, "\n", "\n\t") }
	return "@next header " + NextServerHeader + " next\nhandle @next {\n" + indent(next) + "\n}\nhandle {\n" + indent(users) + "\n}"
}

// apiRules come first in the API site. Compress only read-only lists and the public trust set: no response here
// carries a credential, so compressing it next to request-influenced fields cannot leak one (BREACH); credential-minting
// responses, the peer-network config (relay grants) and long polls stay uncompressed. Edge control requests are logged
// at the proxy, so a refusal that never reached the server (the usage-report 400s of 2026-11-16) still shows who
// answered: only /v1/edge/*, JSON, headers and TLS fields dropped (credentials), 20 MiB per file, 100 files, 7 days
// (with 5 files it kept ~9 h, too short to split the 2026-12-08 16:12Z redeem into edge->proxy and proxy->server time).
const apiRules = "@compressible expression `(method('GET') && path('/v1/machines', '/v1/machines/*/terminal-sessions', " +
	"'/v1/terminal-sessions', '/v1/previews', '/v1/tunnels', '/v1/machine-services')) || " +
	"(method('POST') && path('/v1/machine-peer-identity/status'))`" + `
encode @compressible zstd gzip
@not_edge not path /v1/edge/*
log_skip @not_edge
log edge_control {
	output file /data/access/edge-control.log {
		roll_size 20MiB
		roll_keep 100
		roll_keep_for 168h
	}
	format filter {
		request>headers delete
		request>tls delete
		resp_headers delete
		wrap json
	}
}
`

// caddyfile is the proxy's whole configuration: automatic HTTPS (HTTP-01/TLS-ALPN, so both names must resolve to this
// host) for the API, forwarded to the server on loopback, and for the download host, whose signed release targets
// come straight from the published origin. Long edge streams outlive a reload, and Caddy drops an idle upstream
// connection before the server's 60 s idle timeout does (deploy/test_proxy_keepalive.py).
func caddyfile(c ServerConfig, route serverRoute) string {
	upstream := strings.ReplaceAll(route.upstream(), "\n", "\n\t")
	api := strings.ReplaceAll(apiRules, "\n", "\n\t") + upstream
	global := "email " + c.Email + "\n\tadmin " + proxyAdmin
	if c.TLS == TLSInternal {
		// Caddy's own CA signs every site; the container has no trust store to install it into.
		global += "\n\tlocal_certs\n\tskip_install_trust"
	}
	return fmt.Sprintf(`{
	%s
}
%s {
	%s
}
%s {
	@targets path /tuf/targets/*
	handle @targets {
		root * %s/current
		header Cache-Control "no-cache"
		file_server
	}
	handle {
		%s
	}
}
`, global, c.APIHost(), api, c.DownloadHost(), releasesInContainer, strings.ReplaceAll(upstream, "\n", "\n\t"))
}
