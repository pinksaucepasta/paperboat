package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// serverInstall is one run of `pbh apply`: the configuration it applies and what it replaces.
type serverInstall struct {
	dir      string
	config   containers.ServerConfig
	previous containers.ServerConfig
	existing bool
	envFile  envFileChange // what the settings file gives the server
	// sites are the owner's other websites; with keepSites those of the last apply stay.
	sites     []containers.Site
	keepSites bool
	upgrade   containers.UpgradeRequest
	// schemaSkewOK: a schema-skew check passed for going back to this older server (--schema-skew-ok)
	schemaSkewOK bool
	// restoring: the names still lead to the old machine, so only the server itself is looked at.
	restoring    bool
	certificates bool // only until the names have their first certificates: the node comes after this (installServer)
	databaseHere bool // pbh runs the database, on this machine
	// join makes this machine known to the server that runs now: only then does it get its names and certificate.
	join func(context.Context) error
}

// Install waits this long for the service to report the new server ready (a first migration, image start), and
// then for public HTTPS (a first certificate from Let's Encrypt).
const (
	serverInstallTimeout = 10 * time.Minute
	serverHTTPSTimeout   = 5 * time.Minute
	serverPullTimeout    = 5 * time.Minute // per image
	// A rollback restarts the service, then waits for the previous server to report ready again.
	serverRollbackTimeout = serviceCommandTimeout + serverInstallTimeout
	// installReleaseTimeout bounds the `pbh install` an update runs with the default traffic steps (pbh update adds
	// longer ones); it covers the step timeouts above and everything an upgrade may take (serverWait), which
	// TestInstallReleaseBudgetCoversTheStepsItBounds sums.
	installReleaseTimeout = 130 * time.Minute
)

// setupJournal is replaced by tests (it writes host journald settings).
var (
	setupJournal = containers.SetupJournal
	hostCheck    = checkServerHost // binds the real ports 80 and 443 and resolves the API name
)

// serverProbe asks https://<host><path> at address, this host's proxy, so it checks the proxy's certificate for that
// name without depending on how the name resolves here. roots nil means the system roots. Tests replace it.
var serverProbe = func(ctx context.Context, address, host, path string, roots *x509.CertPool) error {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, address)
		}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 10 * time.Second, Transport: transport}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}
	return nil
}

// installServer is applyServerInstall for a machine that may run a node too. The edge there asks its server over HTTPS before it
// opens port 443, and without a DNS company the certificate for that comes only through port 443. So until the node is set up the
// server's own proxy has the port and gets the certificates; then it moves behind the edge, which hands it the later renewals.
func installServer(ctx context.Context, in serverInstall, noService bool, out io.Writer) error {
	if !in.config.BehindEdge || noService || in.restoring {
		return applyServerInstall(ctx, in, noService, out)
	}
	ready, err := selfhost.RuntimeReady(in.dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if ready {
		return applyServerInstall(ctx, in, noService, out)
	}
	if !in.existing { // the edge takes ports 80 and 443 later: who holds one is said now, not by an edge that does not start
		alone := in.config
		alone.BehindEdge = false
		if err := hostCheck(alone, false); err != nil {
			return err
		}
	}
	if in.config.TLS != containers.TLSACME || in.config.OverDNS {
		return applyServerInstall(ctx, in, noService, out)
	}
	in.config.BehindEdge, in.certificates = false, true
	if err := applyServerInstall(ctx, in, noService, out); err != nil {
		return err
	}
	steps.Say(out, "Setting up tunnels")
	in.previous, in.existing = in.config, true
	in.config.BehindEdge, in.certificates = true, false
	if err := applyServerInstall(ctx, in, noService, out); err != nil {
		return servedError{err} // the server serves since the first step
	}
	return nil
}

func applyServerInstall(ctx context.Context, in serverInstall, noService bool, out io.Writer) (err error) {
	c := &in.config
	if err := c.Validate(); err != nil {
		return usage(err.Error())
	}
	if noService {
		if err := writeServerSecrets(in.dir, in.envFile.secrets); err != nil {
			return err
		}
		if err := in.envFile.apply(in.dir); err != nil {
			return err
		}
		if err := in.envFile.pruneSecrets(in.dir); err != nil {
			return err
		}
		return containers.SaveServerConfig(in.dir, *c)
	}
	// Before the containers start, so they log to the journal it sizes (as install does for a relay or edge).
	if _, err := setupJournal(ctx, pbhSetting, out); err != nil {
		return commandError("the log size setting is invalid: " + err.Error() + "; fix it in the settings file and run pbh apply again")
	}
	if !in.existing {
		if err := hostCheck(*c, c.TLS == containers.TLSACME && !in.restoring && !c.OverDNS); err != nil {
			return err
		}
	}
	// The release workflow publishes into it; until a release does, the server serves no release metadata. Every
	// server container mounts it, the configuration check below too.
	if err := containers.MakeReleaseDirs(*c); err != nil {
		return err
	}
	// Before anything changes: what the new server will read, checked by the new server itself.
	staged, discard, err := containers.StageServerInputs(in.dir, in.envFile.secrets, in.envFile.content)
	if err != nil {
		return err
	}
	defer discard()
	rollout := containers.ServingServerSpec(ctx, in.dir) != containers.ServerSpec(ctx, in.dir, *c, staged)
	if rollout {
		next, err := checkServer(ctx, in.dir, *c, staged)
		if err != nil {
			return serverRefusal(err)
		}
		serving := func() (containers.ServerSchema, error) {
			return checkServer(ctx, in.dir, in.previous, containers.LiveServerInputs(in.dir))
		}
		if err := checkServerUpgrade(in, next, serving); err != nil {
			return err
		}
	}
	snapshot, err := snapshotServerFiles(in.dir, in.envFile.secrets)
	if err != nil {
		return err
	}
	started, slot := time.Now(), containers.ServingSlot(in.dir)
	served := false
	defer func() {
		_ = containers.RemoveUpgradeRequest(in.dir) // taken by the service, or never needed
		if err != nil && in.existing && containers.ServingSlot(in.dir) != slot {
			served = true // the service switched to the new server even though this wait gave up
		}
		if err != nil && served {
			err = servedError{err} // pbh exits servedExitCode: callers must not roll back either
		}
		if err == nil || served {
			return // the new server serves: the previous image may not read its schema (post-deployment migrations)
		}
		// A first install that never served leaves nothing; a failed upgrade puts the previous files back.
		recovery, cancel := context.WithTimeout(context.Background(), serverRollbackTimeout)
		defer cancel()
		err = errors.Join(err, rollbackServerInstall(recovery, in, snapshot, out))
	}()
	if err := writeServerSecrets(in.dir, in.envFile.secrets); err != nil {
		return err
	}
	if err := in.envFile.apply(in.dir); err != nil {
		return err
	}
	if err := in.envFile.pruneSecrets(in.dir); err != nil {
		return err
	}
	if err := containers.SaveServerConfig(in.dir, *c); err != nil {
		return err
	}
	if !in.keepSites {
		if err := containers.SaveSites(in.dir, in.sites); err != nil {
			return withMessage("the websites in "+containers.SitesFolder+" could not be taken over", err)
		}
	}
	if rollout && in.existing {
		if err := containers.WriteUpgradeRequest(in.dir, in.upgrade); err != nil {
			return err
		}
	}
	steps.Say(out, "Starting the server")
	if err := restartService(ctx, in.dir); err != nil {
		return err
	}
	served, err = waitServerReady(ctx, in.dir, c.Images.Server, started, serverWait(in.upgrade), out)
	if err != nil {
		return err
	}
	if in.restoring {
		return nil
	}
	if err := in.join(ctx); err != nil {
		return err
	}
	timeout := serverHTTPSTimeout
	// A page or a name that is new here may need its certificate, and over DNS the first one may still be on its way, as after a restore.
	samePages := c.Images.Console == in.previous.Images.Console && c.Images.Admin == in.previous.Images.Admin && slices.Equal(c.Hosts(), in.previous.Hosts())
	if in.existing && !in.certificates && !c.OverDNS && samePages {
		timeout = time.Minute
	}
	if err := waitPublicHTTPS(ctx, in.dir, *c, c.HTTPSAddress(), timeout); err != nil {
		return err
	}
	if !in.certificates {
		printServerDone(out, in)
	}
	return nil
}

// checkServer is replaced by tests (it runs the server image).
var checkServer = containers.CheckServer

// serverWait is how long install waits for the service: everything an upgrade may take (a start, both migration runs,
// the traffic steps and the previous server's drain), so install never gives up while the service may still switch.
func serverWait(r containers.UpgradeRequest) time.Duration {
	return serverInstallTimeout + 2*containers.MigrateTimeout + r.Duration() + containers.ServerDrainTimeout
}

// ensureServerImages fetches what is not on this machine yet, private images with the settings file's registry login. It
// runs before anything changes.
func ensureServerImages(ctx context.Context, c containers.ServerConfig, file *settings.File, out io.Writer) error {
	known, err := registryLogin(file)
	if err != nil {
		return err
	}
	parts := [][2]string{{"server", c.Images.Server}, {"proxy", c.Images.Proxy}, {"console", c.Images.Console}, {"admin panel", c.Images.Admin}}
	for _, image := range c.TrackerPages { // a page on another machine: the tracker needs its source maps
		if image != c.Images.Console && image != c.Images.Admin {
			parts = append(parts, [2]string{"error tracker", image})
		}
	}
	for _, part := range parts {
		image := part[1]
		if image == "" {
			continue
		}
		steps.Say(out, "Preparing the "+part[0])
		pull, cancel := context.WithTimeout(ctx, serverPullTimeout)
		var login *containers.RegistryLogin
		if c.Images.Server == "" || containers.SameRegistry(image, c.Images.Server) { // without the server all come from the release's registry
			login = known
		}
		err := containers.EnsureImage(pull, image, login)
		cancel()
		if errors.Is(err, containers.ErrRegistryLogin) {
			return withMessage(fmt.Sprintf("the image registry refused %s and %s; correct them in %s and run pbh apply again, nothing was changed", installation.RegistryUser, installation.RegistryToken, settingsPath), err)
		}
		if err != nil {
			return fmt.Errorf("%w: %w", commandError("could not download the image "+image+"; check network access to the registry and run pbh apply again, nothing was changed"), err)
		}
	}
	return nil
}

// registryLogin is the settings file's login for private images, nil without one.
func registryLogin(file *settings.File) (*containers.RegistryLogin, error) {
	user := file.Get(installation.RegistryUser)
	token, err := file.Value(installation.RegistryToken)
	if err != nil {
		return nil, commandError(settingsPath + ": " + err.Error())
	}
	if (user == "") != (token == "") {
		return nil, commandError(fmt.Sprintf("%s: %s and %s go together", settingsPath, installation.RegistryUser, installation.RegistryToken))
	}
	if user == "" {
		return nil, nil
	}
	return &containers.RegistryLogin{User: user, Token: token}, nil
}

// checkServerHost runs before a first install changes anything: the ports Caddy and the server bind are free, and
// the API name resolves (Let's Encrypt reaches this host through it), unless the server makes that record itself.
func checkServerHost(c containers.ServerConfig, public bool) error {
	addresses := []string{":80", ":443", "127.0.0.1:8080", "127.0.0.1:8081"} // 8081: an upgrade's new server
	if c.BehindEdge {                                                        // the edge's own ports are checked with the node
		addresses = append(addresses[2:], c.HTTPSAddress())
	}
	for _, address := range addresses {
		if err := portFree(address); err != nil {
			return err
		}
	}
	if !public {
		return nil // a private install's names resolve where its clients are (LAN DNS, hosts files)
	}
	lookup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, host := range c.Hosts() {
		if addresses, err := net.DefaultResolver.LookupHost(lookup, host); err != nil || len(addresses) == 0 {
			return commandError(fmt.Sprintf("%s does not resolve: add an A record for it to this machine's public address, then run pbh apply", host))
		}
	}
	return nil
}

// portFree refuses a TCP port that something on this machine has already.
func portFree(address string) error {
	listener, err := net.Listen("tcp", address)
	if err == nil {
		return listener.Close()
	}
	port := strings.TrimPrefix(address, ":")
	if errors.Is(err, syscall.EADDRINUSE) && (port == "80" || port == "443") {
		return commandError(fmt.Sprintf("port %s is already used by %s. Stop that program or use another machine, then run pbh apply", port, portHolder(port)))
	}
	return commandError(fmt.Sprintf("port %s is already in use. Stop the program that uses it, then run pbh apply", port))
}

var listeningProgram = regexp.MustCompile(`users:\(\("([^"]+)"`)

// portHolder is the program that listens on the TCP port, as ss names it to root.
func portHolder(port string) string {
	listed, err := execCommander(context.Background(), "ss", "-Hltnp", "sport = :"+port)
	if found := listeningProgram.FindStringSubmatch(listed); err == nil && found != nil {
		return found[1]
	}
	return "another program"
}

// waitServerReady waits for the service to report this server image ready, printing an upgrade's steps, and fails as
// soon as it reports a failure. A machine that only runs pages has no server image, "". served is true once the image serves: from then on nothing is rolled back.
func waitServerReady(ctx context.Context, dir, image string, since time.Time, timeout time.Duration, out io.Writer) (served bool, err error) {
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	said, restore := "", time.Time{}
	what, logs := "server", "pbh logs server"
	if image == "" {
		what, logs = "pages", "pbh logs"
	}
	for {
		status, err := containers.ReadServerStatus(dir)
		if err == nil && !status.Started.Before(since) && status.ServerImage == image {
			if !status.RestorePoint.IsZero() && !status.RestorePoint.Equal(restore) {
				restore = status.RestorePoint
				fmt.Fprintln(out, "Restore point (UTC, before the first migration):", restore.Format(time.RFC3339))
			}
			switch status.State {
			case "ready":
				return true, nil
			case "failed":
				return false, commandError("the " + what + " did not start: " + status.Detail + " (" + logs + " shows more)")
			case "migrate_failed":
				return true, commandError("the new server serves every request, but its database update after the start did not finish: " + status.Detail +
					". Nothing was rolled back; update to a newer release")
			case "upgrading":
				if status.Detail != said {
					said = status.Detail
					fmt.Fprintln(out, "Upgrade:", said)
				}
			}
		}
		select {
		case <-wait.Done():
			return false, commandError("the " + what + " did not report ready within " + timeout.String() + "; check pbh status and " + logs)
		case <-time.After(time.Second):
		}
	}
}

// waitPublicHTTPS waits until the names answer at address, the proxy or the edge before it, with a valid certificate. With TLSInternal it first copies
// the proxy's CA out (clients must trust it) and checks against that CA.
func waitPublicHTTPS(ctx context.Context, dir string, c containers.ServerConfig, address string, timeout time.Duration) error {
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var roots *x509.CertPool
	var last error
	for {
		if c.TLS == containers.TLSInternal && roots == nil {
			if roots, last = proxyRoots(wait, dir); last != nil {
				roots = nil
			}
		}
		if c.TLS != containers.TLSInternal || roots != nil { // the CA is in hand: probe again on every pass
			last = nil
			for _, host := range c.Hosts() {
				if last == nil {
					last = serverProbe(wait, address, host, c.ProbePath(host), roots)
				}
			}
			if last == nil {
				return nil
			}
		}
		select {
		case <-wait.Done():
			hint := fmt.Sprintf("check that %s points at this host and that ports 80 and 443 are open to the internet (Let's Encrypt connects to them)", strings.Join(c.Hosts(), " and "))
			if c.OverDNS {
				hint = "check that the key in " + installation.DNSPrefix + "* works (pbh logs server)"
			}
			if c.TLS == containers.TLSInternal {
				hint = "check pbh logs proxy"
			}
			what := "the server runs, but HTTPS on " + c.APIHost()
			if c.PagesOnly {
				what = "HTTPS on " + strings.Join(c.Hosts(), " and ")
			}
			return fmt.Errorf("%w: %w", commandError(what+" does not answer with a valid certificate: "+hint+", then run pbh apply again"), last)
		case <-time.After(3 * time.Second):
		}
	}
}

// proxyRoots copies the proxy's CA to ProxyCAFile (readable, it is public) and returns it as a pool.
func proxyRoots(ctx context.Context, dir string) (*x509.CertPool, error) {
	ca, err := containers.ProxyCA(ctx, dir)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("the proxy's CA certificate is not PEM")
	}
	return roots, os.WriteFile(containers.ProxyCAFile(dir), ca, 0o644)
}

func printServerDone(out io.Writer, in serverInstall) {
	if in.existing { // a first install ends with firstScreen
		fmt.Fprintf(out, "Settings applied. https://%s works.\n", in.config.APIHost())
	}
}

// serverFiles is the content of every file an install replaces, to put back when it fails.
type serverFiles map[string][]byte // nil value: the file did not exist

func snapshotServerFiles(dir string, secrets map[string]string) (serverFiles, error) {
	paths := []string{filepath.Join(dir, containers.ServerConfigFile), containers.ServerEnvFile(dir), containers.PageSettingsFile(dir, "console"), containers.PageSettingsFile(dir, "admin"), containers.SitesFile(dir)}
	for name := range secrets {
		paths = append(paths, filepath.Join(containers.ServerSecretsDir(dir), name))
	}
	entries, err := os.ReadDir(containers.ServerSecretsDir(dir)) // a new settings file may drop some
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		paths = append(paths, filepath.Join(containers.ServerSecretsDir(dir), entry.Name()))
	}
	files := serverFiles{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			files[path] = nil
			continue
		}
		if err != nil {
			return nil, err
		}
		files[path] = data
	}
	return files, nil
}

// rollbackServerInstall restores the files an install replaced. A first install also stops the service; an upgrade
// restarts the previous release and waits until it serves again.
func rollbackServerInstall(ctx context.Context, in serverInstall, files serverFiles, out io.Writer) error {
	if !in.existing {
		return takeServerAway(ctx, in.dir)
	}
	fmt.Fprintln(out, "Upgrade failed; restoring the previous server release's files (it kept serving).")
	var errs []error
	for path, data := range files {
		if data == nil {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		errs = append(errs, containers.WritePrivateFile(path, data))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	since := time.Now()
	if err := restartService(ctx, in.dir); err != nil {
		return err
	}
	if _, err := waitServerReady(ctx, in.dir, in.previous.Images.Server, since, serverInstallTimeout, out); err != nil {
		return fmt.Errorf("%w: %w", commandError("the previous release did not come back either"), err)
	}
	fmt.Fprintln(out, "The previous server release serves again.")
	return nil
}

// takeServerAway undoes a first install. Its secret files stay owner-only in the state directory; a rerun replaces them. Disabled, so
// a reboot does not start a service that has no configuration.
func takeServerAway(ctx context.Context, dir string) error {
	_, stop := systemctlCommand(ctx, "systemctl", "disable", "--now", "paperboat-selfhost.service")
	if stop == nil { // a stopped service leaves its containers for the next one to adopt: none will
		stop = containers.TeardownServer(ctx, dir, false)
	}
	// The rendered settings go too: none may outlive the install that did not serve.
	var removed []error
	for _, name := range []string{filepath.Join(dir, containers.ServerConfigFile), containers.ServerEnvFile(dir)} {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			removed = append(removed, err)
		}
	}
	return errors.Join(append(removed, stop)...)
}
