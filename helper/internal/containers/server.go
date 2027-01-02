package containers

import (
	"cmp"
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
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// A server installation runs the control plane on this host: a one-shot migration against the owner's
// database, then the server, with Caddy in front for public HTTPS. It shares the state directory and
// systemd unit of a relay or edge installation, with its own configuration file, so update, rollback,
// status, logs and uninstall serve every mode.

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
	Server  string `json:"server"`
	Proxy   string `json:"proxy"`
	Console string `json:"console,omitempty"` // these two only when the page runs on this machine
	Admin   string `json:"admin,omitempty"`
}

// ServerConfig is what pbh itself needs: the names its proxy serves and asks certificates for (PAPERBOAT_DOMAIN and
// PAPERBOAT_OPERATOR_EMAIL of the settings file, kept for good at the first install), how it gets them, and the images.
// Every server setting is in the settings file (ServerEnvFile); its secrets are files in ServerSecretsDir.
type ServerConfig struct {
	Domain string       `json:"domain"`
	Email  string       `json:"email"`
	TLS    string       `json:"tls,omitempty"` // TLSACME (default) or TLSInternal
	Images ServerImages `json:"images"`
	// BehindEdge: a node runs on this machine too, so its edge has ports 80 and 443 and hands the names of this
	// installation to the proxy, which listens on loopback only (edgeports.LocalHTTPS).
	BehindEdge bool `json:"behind_edge,omitempty"`
	// OverDNS: the server makes the certificate of the proxy over DNS (proxycert), so the proxy asks nobody for one and needs no port
	// open to the internet.
	OverDNS bool `json:"certificates_over_dns,omitempty"`
	// API, Console, Admin and Files are the names of the API, the console, the admin panel and the file storage when the settings give
	// them one of their own; APIHost, ConsoleHost, AdminHost and FilesHost know the others.
	API     string `json:"api_host,omitempty"`
	Console string `json:"console_host,omitempty"`
	Admin   string `json:"admin_host,omitempty"`
	Files   string `json:"storage_host,omitempty"`
	// Storage: pbh runs the file storage here, which browsers and computers reach through the proxy.
	Storage bool `json:"storage,omitempty"`
	// Tracker is the public name of the error tracker pbh runs here, "" without one.
	Tracker string `json:"tracker_host,omitempty"`
	// TrackerPages are the console and admin images whose source maps the tracker gets, also when the pages run on another machine.
	TrackerPages []string `json:"tracker_pages,omitempty"`
	// PagesOnly: the server runs on another machine; here are only the console, the admin panel, the file storage, the error tracker or several of them, and their proxy (pages.go).
	PagesOnly bool `json:"pages_only,omitempty"`
}

// localHTTPS is where the proxy listens behind the edge.
var localHTTPS = net.JoinHostPort("127.0.0.1", strconv.Itoa(edgeports.LocalHTTPS))

// HTTPSAddress is where this machine's proxy answers HTTPS.
func (c ServerConfig) HTTPSAddress() string {
	if c.BehindEdge {
		return localHTTPS
	}
	return "127.0.0.1:443"
}

const (
	MaxServerSecretBytes = 64 << 10 // one secret file
	maxServerConfigBytes = 64 << 10
)

// SecretFile is the file in ServerSecretsDir holding the secret the server reads as name (PAPERBOAT_DATABASE_DSN:
// database-dsn).
func SecretFile(name string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(name, "PAPERBOAT_")), "_", "-")
}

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

// ServerEnvFile holds what pbh apply made of the settings file for the server's containers (every secret as NAME_FILE naming a
// file in ServerSecretsDir), owner-only.
func ServerEnvFile(dir string) string { return filepath.Join(dir, "server", "env") }

// ServerSecretsDir holds the owner-only secret files; the server reads them by path (*_FILE), never from env values.
func ServerSecretsDir(dir string) string { return filepath.Join(dir, "server", "secrets") }

// serverDataDir is the server's own writable state (the keys it generates on first start).
func serverDataDir(dir string) string { return filepath.Join(dir, "server", "data") }

// WriteShownSettings leaves the settings where the server reads them for the admin panel.
func WriteShownSettings(dir string, shown []installation.ShownSetting) error {
	data, err := json.Marshal(shown)
	if err != nil {
		return err
	}
	return WritePrivateFile(filepath.Join(serverDataDir(dir), installation.ShownSettingsFile), data)
}

// ProxyCertificateDir holds the certificate proxycert keeps for the proxy, in ProxyCertificateFile; the proxy sees it as
// certificateInContainer.
func ProxyCertificateDir(dir string) string { return filepath.Join(dir, "server", "proxy-certificate") }

const (
	ProxyCertificateFile   = "proxy.pem"
	certificateInContainer = "/srv/proxy-certificate"
	// importCertificate gives a site the certificate the server made over DNS. It is empty until LoadProxyCertificate.
	importCertificate = "import " + certificateInContainer + "/*.caddy"
)

func caddyfilePath(dir string) string { return filepath.Join(dir, "server", "Caddyfile") }

// APIHost is the public name of the server's API (the server derives the same name).
func (c ServerConfig) APIHost() string { return cmp.Or(c.API, "api."+c.Domain) }

// PartsDomain is the domain of the names the settings do not give (the server finds the same one).
func (c ServerConfig) PartsDomain() string { return installation.PartsDomain(c.APIHost(), c.Domain) }

func (c ServerConfig) downloadHost() string { return "get." + c.PartsDomain() }

// PartNames are the names of all parts, wherever they run, by what gives each; the error tracker's only where c has it.
func (c ServerConfig) PartNames() map[string]string {
	names := map[string]string{installation.APIAddress: c.APIHost(), installation.ConsoleOrigin: c.ConsoleHost(), installation.AdminOrigin: c.AdminHost(),
		installation.StorageHost: c.FilesHost(), installation.TrackerHost: c.Tracker}
	if c.publishesReleases() {
		names["the release downloads"] = c.downloadHost()
	}
	return names
}

// Hosts are the names the proxy serves. get.<domain> hands out the installer and the signed releases: only Paperboat's own
// server, where the release workflow publishes them, has it. Every other installation gets releases from there.
func (c ServerConfig) Hosts() []string {
	var hosts []string
	if !c.PagesOnly {
		hosts = append(hosts, c.APIHost())
	}
	if !c.PagesOnly && c.publishesReleases() {
		hosts = append(hosts, c.downloadHost())
	}
	if c.Images.Console != "" {
		hosts = append(hosts, c.ConsoleHost())
	}
	if c.Images.Admin != "" {
		hosts = append(hosts, c.AdminHost())
	}
	if c.Storage {
		hosts = append(hosts, c.FilesHost())
	}
	if c.Tracker != "" {
		hosts = append(hosts, c.Tracker)
	}
	return hosts
}

func (c ServerConfig) publishesReleases() bool {
	return ReleaseHost != "" && c.downloadHost() == ReleaseHost
}

// ReleaseHost is where every pbh of this build gets its updates (main sets it from the build's release address).
var ReleaseHost string

// ReleasesRoot is the host directory the release workflow publishes the signed TUF origin into
// (.github/workflows/release.yml, as releases/current, swapped atomically). The server and the proxy mount the parent,
// so a swap is seen without a restart. A variable so tests use their own directory.
var ReleasesRoot = "/opt/paperboat/releases"

// releasesInContainer is where both containers see ReleasesRoot; the server's production release directory is its
// current/ (server/internal/config/domain.go).
const releasesInContainer = "/srv/paperboat-releases"

var domainLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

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

// Validate checks every field that reaches the Caddyfile or a command line. The server checks its own settings.
func (c ServerConfig) Validate() error {
	if !ValidDomain(c.Domain) {
		return errors.New("PAPERBOAT_DOMAIN must be a lowercase DNS name such as paperboat.example.com")
	}
	if c.PagesOnly && c.Images.Console == "" && c.Images.Admin == "" && !c.Storage && c.Tracker == "" {
		return errors.New("none of the server's parts runs here")
	}
	if !c.PagesOnly && !ValidEmail(c.Email) {
		return errors.New("PAPERBOAT_OPERATOR_EMAIL must be a plain address such as ops@example.com")
	}
	if c.TLS != TLSACME && c.TLS != TLSInternal {
		return errors.New("--tls must be acme or internal")
	}
	if !c.PagesOnly && !imagePattern.MatchString(c.Images.Server) || !imagePattern.MatchString(c.Images.Proxy) {
		return errors.New("the server and proxy images are missing or invalid")
	}
	if err := c.ValidateNames(); err != nil {
		return err
	}
	if !c.PagesOnly { // SavePages checks the others, when it has their names from the server
		if err := c.checkNames(); err != nil {
			return err
		}
	}
	for _, image := range append([]string{c.Images.Console, c.Images.Admin}, c.TrackerPages...) {
		if image != "" && !imagePattern.MatchString(image) {
			return errors.New("the console or admin panel image is invalid")
		}
	}
	return nil
}

// checkNames refuses one name for two parts: two sites for one name stop the proxy.
func (c ServerConfig) checkNames() error {
	return installation.CheckNames(c.Domain, c.PartNames(), nil)
}

// ValidateNames checks the form of the names of all parts, also of those that run on another machine.
func (c ServerConfig) ValidateNames() error {
	for _, origin := range [][2]string{{installation.APIAddress, c.APIHost()}, {installation.ConsoleOrigin, c.ConsoleHost()}, {installation.AdminOrigin, c.AdminHost()}} {
		if !ValidDomain(origin[1]) {
			return errors.New(origin[0] + " must be https:// and a lowercase DNS name, such as https://boat.example.com")
		}
	}
	if !ValidDomain(c.FilesHost()) {
		return errors.New(installation.StorageHost + " must be a lowercase DNS name such as s3.example.com")
	}
	if c.Tracker != "" && !ValidDomain(c.Tracker) {
		return errors.New(installation.TrackerHost + " must be a lowercase DNS name such as errors.example.com")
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
	data, err := readPrivateFile(filepath.Join(ServerSecretsDir(dir), name), MaxServerSecretBytes)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(data)), err
}

// WriteServerSecret stores one secret owner-only (a file's content may span lines, such as a key ring).
func WriteServerSecret(dir, name, value string) error {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsRune(value, 0) || len(value) > MaxServerSecretBytes {
		return fmt.Errorf("the %s must be non-empty text of at most 64 KiB", name)
	}
	return WritePrivateFile(filepath.Join(ServerSecretsDir(dir), name), []byte(value+"\n"))
}

// serverEnvironment is what pbh adds to the operator's settings file (passed before it, so these win): the slot's
// address, the server's own state, the names its proxy serves, and error reporting only with the owner's DSN.
func serverEnvironment(dir string, c ServerConfig, address string, in ServerInputs) []string {
	env := []string{
		"PAPERBOAT_ENV=production",
		"PAPERBOAT_HTTP_ADDRESS=" + address,
		"PAPERBOAT_STATE_DIRECTORY=" + serverDataDir(dir),
	}
	// The signed origin the release workflow publishes (/tuf metadata, client update floors), mounted read-only. Only on
	// Paperboat's own server: a self-hosted one has none, and would report its metadata unreadable.
	if c.publishesReleases() {
		env = append(env, "PAPERBOAT_RELEASE_DIRECTORY="+releasesInContainer+"/current")
	}
	// The proxy is pbh's own Caddy on loopback and it replaces X-Forwarded-For with its direct peer (no trusted_proxies),
	// so the server trusts loopback and nothing else; this --env comes after the operator's file, so it wins.
	env = append(env, "PAPERBOAT_TRUSTED_PROXY_CIDRS=127.0.0.1/32,::1/128")
	// The server's events name the host it runs on (NodeName); inside its container the host name is not its own.
	if name := hostLabel(); name != "" {
		env = append(env, reporting.NodeNameEnv+"="+name)
	}
	// The image embeds Paperboat's own error-reporting DSN: a self-hosted server reports nothing unless its owner's
	// settings file gives a DSN of their own.
	return append(env, "PAPERBOAT_SENTRY_ENABLED="+strconv.FormatBool(envFileSets(in.EnvFile, "PAPERBOAT_SENTRY_DSN_FILE")))
}

// envFileSets reports whether the settings file (pbh's normalized copy, KEY=value lines) sets name.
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

// serverRoute is where the proxy sends API and download requests: the serving server alone, or during an
// upgrade both. A request with NextServerHeader goes to the new server while it is healthy, else to the
// serving one. Everyone else is placed by weight and kept there by a cookie, so a browser stays on one
// version. https://caddyserver.com/docs/caddyfile/directives/reverse_proxy#load-balancing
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

// apiRules come first in the API site. Only read-only lists and the public trust set are compressed: a
// response with a credential next to request-influenced fields would leak it. Edge control
// requests (/v1/edge/*) are logged at the proxy, so a refusal that never reached the server still shows who
// answered; headers and TLS fields are dropped as they carry credentials.
const apiRules = "@compressible expression `(method('GET') && path('/v1/machines', '/v1/machines/*/terminal-sessions', " +
	"'/v1/terminal-sessions', '/v1/tunnels', '/v1/machine-services')) || " +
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

// ownCertificate is the certificate lines for a site whose certificate proxycert keeps. When Caddy also manages other names
// (get.<domain> or the owner's websites), auto_https disable_certs cannot be set, so the internal issuer keeps Caddy from asking
// a public CA for Paperboat's own names before LoadProxyCertificate writes tls.caddy.
func ownCertificate(c ServerConfig, sites []Site) string {
	if c.OverDNS && (len(sites) > 0 || c.publishesReleases()) {
		return importCertificate + "\n\ttls {\n\t\tissuer internal\n\t}"
	}
	return importCertificate
}

// caddyfile is the proxy's whole configuration: automatic HTTPS (HTTP-01/TLS-ALPN, so the names must resolve to this
// host) for the API, forwarded to the server on loopback, and where releases are published (Hosts) for the download host,
// whose signed release targets come straight from the published origin. Long edge streams outlive a reload, and Caddy
// drops an idle upstream connection before the server's 60 s idle timeout does.
func caddyfile(c ServerConfig, route serverRoute, sites ...Site) string {
	upstream := strings.ReplaceAll(route.upstream(), "\n", "\n\t")
	api := ownCertificate(c, sites) + "\n\t" + strings.ReplaceAll(apiRules, "\n", "\n\t") + upstream
	global := "admin " + proxyAdmin
	if c.Email != "" {
		global = "email " + c.Email + "\n\t" + global
	}
	if c.TLS == TLSInternal {
		// Caddy's own CA signs every site; the container has no trust store to install it into.
		global += "\n\tlocal_certs\n\tskip_install_trust"
	}
	automatic := []string{"auto_https"}
	if c.OverDNS && !c.publishesReleases() && len(sites) == 0 { // the download name and the owner's sites are not among the machine's
		automatic = append(automatic, "disable_certs")
	}
	if c.BehindEdge {
		automatic = append(automatic, "disable_redirects")
		// Port 80 is the edge's, so no redirects and no HTTP/3. The edge says who the visitor is in a PROXY protocol
		// header; a caller on this machine may leave it out.
		global += fmt.Sprintf(`
	default_bind 127.0.0.1
	https_port %d
	servers {
		protocols h1 h2
		listener_wrappers {
			proxy_protocol {
				allow 127.0.0.1/32
			}
			tls
		}
	}`, edgeports.LocalHTTPS)
	}
	if len(automatic) > 1 {
		global += "\n\t" + strings.Join(automatic, " ")
	}
	if c.PagesOnly {
		return "{\n\t" + global + "\n}\n"
	}
	file := fmt.Sprintf("{\n\t%s\n}\n%s {\n\t%s\n}\n", global, c.APIHost(), api)
	if !c.publishesReleases() {
		return file
	}
	return file + fmt.Sprintf(`%s {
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
`, c.Hosts()[1], releasesInContainer, strings.ReplaceAll(upstream, "\n", "\n\t"))
}
