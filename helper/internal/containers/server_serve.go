package containers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Server-mode timeouts. A migration may rewrite a large table, so it is bounded generously but not forever.
const (
	serverStopSeconds  = 30 // the server answers held waits, then drains
	MigrateTimeout     = 30 * time.Minute
	serverReadyTimeout = 2 * time.Minute
)

// ErrMigrate means the database migration failed, so the server was not started on a schema it does not expect.
var ErrMigrate = errors.New("the database migration failed; the server was not started")

// specLabel holds a digest of everything a container was started with (its arguments, the settings file, the secrets
// and the DSN it reads). A restarted service adopts a running container whose digest matches instead of replacing it,
// and starts an upgrade beside it when it does not.
const specLabel = "io.paperboat.pbh-spec"

func serverContainer(owner, role string) string { return "paperboat-pbh-" + owner + "-" + role }

func slotContainer(owner, slot string) string { return serverContainer(owner, "server-"+slot) }

// ServerContainer is the Docker container that runs one role (server, proxy) of the installation in dir; the server
// is the one in the serving slot.
func ServerContainer(dir, role string) string {
	if role == "server" {
		return slotContainer(installationOwner(dir), ServingSlot(dir))
	}
	if slices.Contains(webRoles, role) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return webServing(ctx, installationOwner(dir), role)
	}
	return serverContainer(installationOwner(dir), role)
}

func proxyVolume(owner string) string { return "paperboat-pbh-" + owner + "-proxy" }

func slotPath(dir string) string { return filepath.Join(dir, "server", "slot") }

// ServingSlot is the slot whose server the proxy sends traffic to; only an upgrade's promote changes it.
func ServingSlot(dir string) string {
	data, err := readPrivateFile(slotPath(dir), 16)
	if slot := strings.TrimSpace(string(data)); err == nil && serverSlots[slot] != "" {
		return slot
	}
	return "a"
}

// lockOwner takes exclusive ownership of the server's containers. The node on the same machine has its own (Serve).
func lockOwner(dir string) (func(), error) {
	lock, err := os.OpenFile(filepath.Join(dir, "server-owner.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("this server already has a runtime owner")
	}
	return func() { syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); lock.Close() }, nil
}

// serverRuntime is one run of the service over a server installation.
type serverRuntime struct {
	dir      string
	c        ServerConfig
	owner    string
	journald bool
	slot     string            // the serving slot
	web      map[string]string // where the console and the admin panel answer, by role
	sites    []Site            // the owner's other websites
	out      io.Writer
	retiring sync.WaitGroup // the previous server, which ends its open connections beside the new one
	// restorePoint is when this run's first migration started: the database as it was before it is the point to
	// restore to (the database host keeps its own point-in-time backups; pbh takes none).
	restorePoint time.Time
}

func (s *serverRuntime) address(slot string) string { return serverSlots[slot] }

func (s *serverRuntime) status(state, image, detail string) {
	writeServerStatus(s.dir, ServerStatus{State: state, ServerImage: image, Detail: detail, RestorePoint: s.restorePoint})
}

// markRestorePoint records and says the time before the first migration of this run.
func (s *serverRuntime) markRestorePoint() {
	s.restorePoint = time.Now().UTC().Truncate(time.Second)
	fmt.Fprintln(s.out, "Restore point (UTC, before the first migration):", s.restorePoint.Format(time.RFC3339))
}

// ServeServer runs a server installation until ctx ends or a container stops. A server already serving with this
// configuration is adopted, so a restart of the service (an update of pbh itself) drops no request; one serving an
// older configuration is upgraded beside it (upgradeServer); with none, the migration runs and only when it succeeds
// the server and the proxy start. A stop systemd asked for leaves the serving server and the proxy running for the
// next service to adopt (pbh uninstall removes them); a failure stops everything it started.
func ServeServer(ctx context.Context, dir string, out io.Writer) (result error) {
	if !filepath.IsAbs(dir) {
		return errors.New("installation directory must be absolute")
	}
	unlock, err := lockOwner(dir)
	if err != nil {
		return err
	}
	defer unlock()
	c, err := LoadServerConfig(dir)
	if err != nil {
		return err
	}
	if err := prepareServerFiles(dir); err != nil {
		return err
	}
	s := &serverRuntime{dir: dir, c: c, owner: installationOwner(dir), journald: journaldAvailable(ctx), slot: ServingSlot(dir), out: out}
	s.status("starting", c.Images.Server, "")
	s.sites = usableSites(ctx, dir, c, out)
	defer func() {
		if ctx.Err() != nil {
			result = nil // a stop requested by systemd (restart, upgrade, uninstall) is not a failure
			return
		}
		if result != nil {
			detail, exit := result.Error(), (*ChildExit)(nil)
			if errors.As(result, &exit) && exit.LastLine != "" {
				detail += ": " + exit.LastLine
			}
			s.status("failed", c.Images.Server, detail)
		}
		if fileExists(stoppedPath(dir)) {
			return // the server to come back to is stopped, not gone: the next start takes it
		}
		cleanup, cancel := context.WithTimeout(context.Background(), (3*serverStopSeconds+30)*time.Second)
		defer cancel()
		result = errors.Join(result, stopServerContainers(cleanup, s.owner, true))
	}()
	work, stop := context.WithCancel(ctx)
	defer func() { stop(); s.retiring.Wait() }()
	if c.Storage {
		go s.keepStorage(ctx)
	} else if err := stopOwned(ctx, serverContainer(s.owner, "storage"), s.owner, serverStopSeconds); err != nil { // it was taken away; its files stay
		fmt.Fprintln(out, "The file storage was not stopped:", err)
	}
	if c.Tracker != "" {
		go s.keepTracker(ctx)
	} else if err := stopOwned(ctx, serverContainer(s.owner, "tracker"), s.owner, serverStopSeconds); err != nil { // likewise
		fmt.Fprintln(out, "The error tracker was not stopped:", err)
	}
	if kept, err := s.takeBack(ctx); err != nil {
		return err
	} else if kept {
		return s.supervise(ctx)
	}
	adopted, err := s.adopt(ctx)
	if err != nil {
		return err
	}
	if !adopted {
		if err := s.coldStart(ctx); err != nil {
			return err
		}
	} else if s.servingSpec(ctx) != s.spec(LiveServerInputs(dir)) {
		if err := s.upgrade(work); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// The previous server serves on; install puts the previous files back and restarts the service.
			fmt.Fprintln(out, "Upgrade failed, the previous server serves on:", err)
			s.status("failed", c.Images.Server, err.Error())
			return s.supervise(ctx)
		}
	}
	return s.supervise(ctx)
}

// adopt keeps a server that already serves in the serving slot (a restart of the service): the proxy routes every
// request to it, a server left in the other slot by an interrupted upgrade is stopped, and the full migration runs
// (an upgrade interrupted after its promote did not run the post-deployment migrations yet).
func (s *serverRuntime) adopt(ctx context.Context) (bool, error) {
	name := slotContainer(s.owner, s.slot)
	info, exists, err := inspectContainer(ctx, name)
	// Running is enough: readiness also needs the database, and a database hiccup must not restart a serving server.
	if err != nil || !exists || !info.Running || info.Owner != s.owner {
		return false, err
	}
	fmt.Fprintln(s.out, "Adopted the serving Paperboat server.")
	if err := s.serveWeb(ctx, serverRoute{Serving: s.address(s.slot)}); err != nil {
		return true, err
	}
	if err := stopOwned(ctx, slotContainer(s.owner, otherSlot(s.slot)), s.owner, serverStopSeconds); err != nil {
		return true, err
	}
	if s.servingSpec(ctx) == s.spec(LiveServerInputs(s.dir)) {
		if err := s.migrate(ctx, false); err != nil {
			s.status("migrate_failed", s.c.Images.Server, err.Error())
			return true, nil
		}
		s.status("ready", s.c.Images.Server, "")
	}
	return true, nil
}

// coldStart runs the migration and only when it succeeds the server, the post-deployment migrations and the proxy.
func (s *serverRuntime) coldStart(ctx context.Context) error {
	// A crash of pbh, or a host restart, can leave containers behind.
	if err := stopServerContainers(ctx, s.owner, false); err != nil {
		return err
	}
	s.markRestorePoint()
	if err := s.migrate(ctx, true); err != nil {
		return err
	}
	fmt.Fprintln(s.out, "Database migrations applied.")
	if err := s.startServer(ctx, s.slot); err != nil {
		return err
	}
	fmt.Fprintln(s.out, "Paperboat server ready.")
	// Post-deployment migrations (dropping what the previous release still read) run once the new server serves and
	// no older one does.
	if err := s.migrate(ctx, false); err != nil {
		return err
	}
	if err := s.serveWeb(ctx, serverRoute{Serving: s.address(s.slot)}); err != nil {
		return err
	}
	fmt.Fprintln(s.out, "HTTPS proxy serves https://"+s.c.APIHost())
	s.status("ready", s.c.Images.Server, "")
	return nil
}

// startServer starts the server in slot with the installation's files and waits until it is ready.
func (s *serverRuntime) startServer(ctx context.Context, slot string) error {
	args := serverArgs(s.dir, s.c, s.owner, s.journald, serverRun{slot: slot, in: LiveServerInputs(s.dir)})
	args = withLabel(args, specLabel+"="+s.spec(LiveServerInputs(s.dir)))
	if _, err := docker(ctx, args...); err != nil {
		return errors.New("start the server container failed")
	}
	return waitServerReady(ctx, s.address(slot), slotContainer(s.owner, slot), s.owner, serverReadyTimeout)
}

func (s *serverRuntime) migrate(ctx context.Context, preDeploy bool) error {
	return runMigrate(ctx, s.dir, s.c, s.owner, s.out, preDeploy)
}

func (s *serverRuntime) supervise(ctx context.Context) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		if !s.c.PagesOnly {
			if err := s.running(ctx, slotContainer(s.owner, s.slot), "server"); err != nil {
				return err
			}
		}
		if err := s.running(ctx, serverContainer(s.owner, "proxy"), "proxy"); err != nil {
			return err
		}
	}
}

// running fails with the container's last output line when it stopped.
func (s *serverRuntime) running(ctx context.Context, name, role string) error {
	running, err := containerRunning(ctx, name, s.owner)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if !running {
		return &ChildExit{Err: fmt.Errorf("the %s container stopped; the service restarts it", role), LastLine: lastOutputLine(name)}
	}
	return nil
}

// route writes the proxy's configuration for r and has Caddy load it in place: a reload keeps every connection, the
// open streams of an upstream it drops included (stream_close_delay). The proxy is (re)started only when it does not
// run with this pbh's arguments, or, with recreate, when the reload fails (then requests wait for it to start).
func (s *serverRuntime) route(ctx context.Context, r serverRoute, recreate bool) error {
	// In place: the proxy bind-mounts the file's inode.
	if err := os.WriteFile(caddyfilePath(s.dir), []byte(proxyConfig(s.c, s.dir, r, s.web, s.sites)), 0o644); err != nil {
		return err
	}
	name := serverContainer(s.owner, "proxy")
	args := proxyArgs(s.dir, s.c, s.owner, s.journald)
	spec := argsSpec(args)
	info, exists, err := inspectContainer(ctx, name)
	if err != nil {
		return err
	}
	if exists && info.Running && info.Owner == s.owner && info.Spec == spec {
		err := reloadProxy(ctx, name)
		if err != nil && len(s.sites) > 0 { // they passed the check, and still nothing of theirs may stop Paperboat
			s.leaveOutSites(ctx, err)
			return s.route(ctx, r, recreate)
		}
		if err == nil || !recreate {
			if err != nil {
				return errors.New("the HTTPS proxy did not load its new routes (pbh logs proxy)")
			}
			return nil
		}
		fmt.Fprintln(s.out, "The HTTPS proxy did not load its routes; restarting it.")
	}
	if err := stopOwned(ctx, name, s.owner, serverStopSeconds); err != nil {
		return err
	}
	if _, err := docker(ctx, withLabel(args, specLabel+"="+spec)...); err != nil {
		return errors.New("start the HTTPS proxy container failed")
	}
	if len(s.sites) == 0 {
		return nil
	}
	select { // a website that only fails when it runs stops the proxy at once
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * time.Second):
	}
	if err := s.running(ctx, name, "proxy"); err != nil && ctx.Err() == nil {
		s.leaveOutSites(ctx, err)
		return s.route(ctx, r, recreate)
	}
	return nil
}

// leaveOutSites keeps the websites that still pass the check after the proxy did not load them, or none when all of them do.
func (s *serverRuntime) leaveOutSites(ctx context.Context, err error) {
	fmt.Fprintf(s.out, "The HTTPS proxy did not load the websites in %s: %s\n", SitesFolder, err)
	before := len(s.sites)
	if s.sites = usableSites(ctx, s.dir, s.c, s.out); len(s.sites) >= before {
		fmt.Fprintln(s.out, "None of them is served until pbh apply or a restart.")
		s.sites = nil
	}
}

func reloadProxy(ctx context.Context, name string, more ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := docker(ctx, append([]string{"exec", name, "caddy", "reload", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile", "--address", proxyAdmin}, more...)...)
	return err
}

// LoadProxyCertificate has the proxy in dir serve the certificate in ProxyCertificateDir.
func LoadProxyCertificate(ctx context.Context, dir string) error {
	file := certificateInContainer + "/" + ProxyCertificateFile
	if err := WritePrivateFile(filepath.Join(ProxyCertificateDir(dir), "tls.caddy"), []byte("tls "+file+" "+file+"\n")); err != nil {
		return err
	}
	// --force: a renewed certificate leaves the configuration as it was.
	proxy := serverContainer(installationOwner(dir), "proxy")
	err := reloadProxy(ctx, proxy, "--force")
	if sites, _ := AcceptedSites(dir); err != nil && len(sites) > 0 { // a website whose own files broke since may not hold it up
		config, readErr := os.ReadFile(caddyfilePath(dir))
		if readErr != nil {
			return readErr
		}
		if readErr = os.WriteFile(caddyfilePath(dir), []byte(withoutSites(string(config), sites)), 0o644); readErr != nil {
			return readErr
		}
		err = reloadProxy(ctx, proxy, "--force")
	}
	if err != nil {
		return errors.New("the HTTPS proxy did not load its new certificate (pbh logs proxy)")
	}
	return nil
}

// spec is the digest of everything the server container reads with these inputs (specLabel), slot aside. Staged
// inputs are mounted where the live ones are, so the digest names the live paths either way.
func (s *serverRuntime) spec(in ServerInputs) string {
	var pairs []string
	for staged, live := range map[string]string{in.Secrets: ServerSecretsDir(s.dir), in.EnvFile: ServerEnvFile(s.dir)} {
		if staged != "" && staged != live {
			pairs = append(pairs, staged, live)
		}
	}
	h := sha256.New()
	args := strings.Join(serverArgs(s.dir, s.c, s.owner, s.journald, serverRun{slot: "a", in: in}), "\x00")
	h.Write([]byte(strings.NewReplacer(pairs...).Replace(args)))
	if in.EnvFile != "" {
		data, _ := os.ReadFile(in.EnvFile)
		h.Write([]byte{0})
		h.Write(data)
	}
	entries, _ := os.ReadDir(in.Secrets)
	for _, entry := range entries { // sorted by name
		data, _ := os.ReadFile(filepath.Join(in.Secrets, entry.Name()))
		h.Write([]byte("\x00" + entry.Name() + "\x00"))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// servingSpec is the spec label of the serving container, "" when there is none.
func (s *serverRuntime) servingSpec(ctx context.Context) string {
	info, exists, err := inspectContainer(ctx, slotContainer(s.owner, s.slot))
	if err != nil || !exists {
		return ""
	}
	return info.Spec
}

func argsSpec(args []string) string {
	sum := sha256.Sum256([]byte(strings.Join(args, "\x00")))
	return hex.EncodeToString(sum[:])
}

// withLabel inserts a label right after `run`'s mode flags; the image and command stay last.
func withLabel(args []string, label string) []string {
	return append([]string{args[0], args[1], "--label", label}, args[2:]...)
}

// MakeReleaseDirs creates what the containers mount and, on Paperboat's own server, what the release workflow publishes
// into; the first release then brings the tuf directory itself.
func MakeReleaseDirs(c ServerConfig) error {
	dirs := []string{filepath.Join(ReleasesRoot, "current")}
	if c.publishesReleases() {
		dirs = append(dirs, filepath.Join(ReleasesRoot, "staging"))
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// prepareServerFiles creates the server's own directory. The release origin is created by install (the service may
// not write outside the state directory).
func prepareServerFiles(dir string) error {
	for _, made := range []string{serverDataDir(dir), ProxyCertificateDir(dir)} {
		if err := os.MkdirAll(made, 0o700); err != nil {
			return err
		}
	}
	if info, err := os.Stat(filepath.Join(ReleasesRoot, "current")); err != nil || !info.IsDir() {
		return errors.New("the release origin " + ReleasesRoot + "/current is missing; run the release installer again, then pbh apply")
	}
	return nil
}

// runMigrate runs the server image's migrate command to completion (preDeploy: only the migrations the previous
// release can run beside). Its output goes to the service journal.
func runMigrate(ctx context.Context, dir string, c ServerConfig, owner string, out io.Writer, preDeploy bool) error {
	bounded, cancel := context.WithTimeout(ctx, MigrateTimeout)
	defer cancel()
	command := []string{"migrate"}
	if preDeploy {
		command = append(command, "--pre-deploy")
	}
	cmd := exec.CommandContext(bounded, "docker", serverArgs(dir, c, owner, false, serverRun{command: command, in: LiveServerInputs(dir)})...)
	tail := &lineTail{}
	cmd.Stdout, cmd.Stderr = io.MultiWriter(out, tail), io.MultiWriter(out, tail)
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		cleanup, stop := context.WithTimeout(context.Background(), commandTimeout)
		defer stop()
		_, _ = docker(cleanup, "rm", "--force", serverContainer(owner, "migrate"))
		return &ChildExit{Err: fmt.Errorf("%w: %w", ErrMigrate, err), LastLine: tail.explainingLine()}
	}
	return nil
}

// serverURL is a path on a slot's server on loopback; a variable so tests can point it at a fake.
var serverURL = func(address, path string) string { return "http://" + address + path }

// waitServerReady waits until the server at address answers /readyz (database reachable, not draining).
func waitServerReady(ctx context.Context, address, name, owner string, timeout time.Duration) error {
	ready, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		if serverAnswers(ready, address, "/readyz") == nil {
			return nil
		}
		if running, err := containerRunning(ready, name, owner); err == nil && !running {
			return &ChildExit{Err: errors.New("the server stopped while starting"), LastLine: lastOutputLine(name)}
		}
		select {
		case <-ready.Done():
			return &ChildExit{Err: errors.New("the server did not become ready"), LastLine: lastOutputLine(name)}
		case <-time.After(time.Second):
		}
	}
}

func serverAnswers(ctx context.Context, address, path string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, serverURL(address, path), nil)
	if err != nil {
		return err
	}
	response, err := (&http.Client{Timeout: 3 * time.Second}).Do(request)
	if err != nil {
		return err
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}
	return nil
}

// ProxyCA returns the root certificate of the proxy's own CA (TLSInternal), as Caddy wrote it into its volume. It
// exists once Caddy has signed its first certificate.
func ProxyCA(ctx context.Context, dir string) ([]byte, error) {
	out, err := docker(ctx, "exec", ServerContainer(dir, "proxy"), "cat", proxyCAInContainer)
	if err != nil || !strings.Contains(string(out), "BEGIN CERTIFICATE") {
		return nil, errors.New("the HTTPS proxy has not created its CA yet")
	}
	return out, nil
}

// stopOwned stops the named container gracefully (seconds before Docker kills it) and removes it.
func stopOwned(ctx context.Context, name, owner string, seconds int) error {
	info, exists, err := inspectContainer(ctx, name)
	if err != nil || !exists {
		return err
	}
	if info.Owner != owner {
		return errors.New("container " + name + " belongs to another installation; nothing removed")
	}
	if info.Running {
		stop, cancel := context.WithTimeout(ctx, time.Duration(seconds+15)*time.Second)
		_, err := dockerWithDeadline(stop, "stop", "--time", strconv.Itoa(seconds), name)
		cancel()
		if err != nil {
			return errors.New("stop container " + name + " failed; state retained")
		}
	}
	if _, err := docker(ctx, "rm", name); err != nil {
		return errors.New("remove container " + name + " failed; state retained")
	}
	return nil
}

// ServerStatus is what the running service last said about itself; install waits on it.
type ServerStatus struct {
	// starting, upgrading (Detail names the step), ready, failed, or migrate_failed: ServerImage serves, but its
	// post-deployment migrations failed (fixed forward, never rolled back).
	State       string `json:"state"`
	ServerImage string `json:"server_image"`
	Detail      string `json:"detail,omitempty"`
	// RestorePoint is when the first migration of the run that wrote this started (zero: none ran yet).
	RestorePoint time.Time `json:"restore_point,omitzero"`
	At           time.Time `json:"at"`
	// Started is when the process that wrote this started: an apply tells the service it started from the one it stops.
	Started time.Time `json:"started"`
}

var processStarted = time.Now().UTC()

func serverStatusPath(dir string) string { return filepath.Join(dir, "server", "status.json") }

func writeServerStatus(dir string, s ServerStatus) {
	s.At, s.Started = time.Now().UTC(), processStarted
	if len(s.Detail) > 2048 {
		s.Detail = s.Detail[:2048]
	}
	if data, err := json.Marshal(s); err == nil {
		_ = WritePrivateFile(serverStatusPath(dir), data)
	}
}

// ReadServerStatus returns the last status the service wrote.
func ReadServerStatus(dir string) (ServerStatus, error) {
	var s ServerStatus
	data, err := readPrivateFile(serverStatusPath(dir), 16<<10)
	if err == nil {
		err = json.Unmarshal(data, &s)
	}
	return s, err
}

// stopServerContainers stops both slots' servers and the one-shot containers, and the proxy too when withProxy.
func stopServerContainers(ctx context.Context, owner string, withProxy bool) error {
	roles := []string{"server-a", "server-b", "migrate", "schema"}
	if withProxy {
		roles = append([]string{"proxy"}, roles...)
	}
	var errs []error
	for _, role := range roles {
		errs = append(errs, stopOwned(ctx, serverContainer(owner, role), owner, serverStopSeconds))
	}
	return errors.Join(errs...)
}

// StopServer stops everything that uses the database, while the service is stopped; the pages and the proxy stay.
func StopServer(ctx context.Context, dir string) error {
	unlock, err := lockOwner(dir)
	if err != nil {
		return errors.New("the self-host service still runs")
	}
	defer unlock()
	owner := installationOwner(dir)
	return errors.Join(stopServerContainers(ctx, owner, false), stopOwned(ctx, serverContainer(owner, "tracker"), owner, serverStopSeconds))
}

// TeardownServer stops and removes the server installation's containers. With removeData it also deletes the
// proxy's certificate volume. Either way the release directories install created go too.
func TeardownServer(ctx context.Context, dir string, removeData bool) error {
	unlock, err := lockOwner(dir)
	if err != nil {
		return errors.New("stop the self-host service before teardown")
	}
	defer unlock()
	owner := installationOwner(dir)
	if err := errors.Join(stopServerContainers(ctx, owner, true), stopWeb(ctx, owner)); err != nil {
		return err
	}
	// The files in StorageFolder stay or go with the state directory.
	for _, role := range []string{"storage", "tracker", "maps"} {
		if err := stopOwned(ctx, serverContainer(owner, role), owner, serverStopSeconds); err != nil {
			return err
		}
	}
	if removeData {
		if err := removeProxyVolume(ctx, proxyVolume(owner)); err != nil {
			return err
		}
	}
	removeEmptyReleaseDirs() // /opt/paperboat is the program, not state: both uninstall modes take it away
	return nil
}

func removeProxyVolume(ctx context.Context, volume string) error {
	list, err := docker(ctx, "volume", "ls", "--quiet", "--filter", "name=^"+volume+"$")
	if err != nil {
		return errors.New("list Docker volumes failed; nothing removed")
	}
	if strings.TrimSpace(string(list)) == "" {
		return nil
	}
	if _, err := docker(ctx, "volume", "rm", volume); err != nil {
		return errors.New("remove Docker volume " + volume + " failed")
	}
	return nil
}

// removeEmptyReleaseDirs takes away what install created for the release origin: releases/current, releases and
// their parent, each only while empty (os.Remove refuses a directory that holds a published release).
func removeEmptyReleaseDirs() {
	_ = os.Remove(filepath.Join(ReleasesRoot, "staging")) // only Paperboat's own server has it
	for _, dir := range []string{filepath.Join(ReleasesRoot, "current"), ReleasesRoot, filepath.Dir(ReleasesRoot)} {
		if os.Remove(dir) != nil {
			return
		}
	}
}

func mountBind(src, dst string, readOnly bool) string {
	m := "type=bind,src=" + src + ",dst=" + dst
	if readOnly {
		m += ",readonly"
	}
	return m
}

// ServerInputs are the files a server container reads besides its image: its secrets directory and the settings
// file. The container always sees them at the installation's own paths; a candidate's inputs (StageServerInputs) are
// mounted there before install writes them.
type ServerInputs struct {
	Secrets string // the directory mounted as ServerSecretsDir
	EnvFile string // the settings, "" for none
}

// LiveServerInputs are the installation's own files.
func LiveServerInputs(dir string) ServerInputs {
	in := ServerInputs{Secrets: ServerSecretsDir(dir)}
	if fileExists(ServerEnvFile(dir)) {
		in.EnvFile = ServerEnvFile(dir)
	}
	return in
}

// serverRun is one container of the server image: the server in a slot, or a one-shot command (migrate, schema).
type serverRun struct {
	slot    string   // the serving or new slot; "" for a one-shot command
	command []string // the one-shot command and its flags
	in      ServerInputs
}

// serverArgs runs the server (or a one-shot command) on the host network, listening on loopback only, read-only,
// with no capabilities. It mounts only its secrets and the release origin (read-only) and its own data.
func serverArgs(dir string, c ServerConfig, owner string, journald bool, r serverRun) []string {
	address, args := serverSlots["a"], []string{"run", "--rm", "--name", ""}
	if r.slot != "" {
		address, args = serverSlots[r.slot], []string{"run", "-d", "--name", slotContainer(owner, r.slot)}
	} else {
		args[3] = serverContainer(owner, r.command[0])
	}
	args = append(args, "--label", ownerLabel+"="+owner,
		"--network", "host", "--user", "0:0", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,size=64m", "--stop-timeout", strconv.Itoa(serverStopSeconds),
		"--mount", mountBind(r.in.Secrets, ServerSecretsDir(dir), true), "--mount", bindMount(serverDataDir(dir), false))
	args = append(append(args, serverPriority...), proxyEnvironmentArgs(dir)...)
	args = append(args, "--mount", mountBind(ReleasesRoot, releasesInContainer, true))
	// The operator's file first, then pbh's own settings: a later --env wins, so a flag beats the file.
	if r.in.EnvFile != "" {
		args = append(args, "--env-file", r.in.EnvFile)
	}
	for _, e := range serverEnvironment(dir, c, address, r.in) {
		args = append(args, "--env", e)
	}
	if r.slot != "" {
		args = append(args, ContainerLogging(journald, "server").dockerArgs()...)
		return append(args, c.Images.Server, "/usr/local/bin/paperboat-server", "serve")
	}
	return append(append(args, c.Images.Server, "/usr/local/bin/paperboat-server"), r.command...)
}

// proxyArgs runs Caddy on the host network (ports 80 and 443) with only the capability to bind them. Its ACME account
// and certificates live in a named volume, so a restart does not ask Let's Encrypt again.
func proxyArgs(dir string, c ServerConfig, owner string, journald bool) []string {
	args := []string{"run", "-d", "--name", serverContainer(owner, "proxy"), "--label", ownerLabel + "=" + owner,
		"--network", "host", "--cap-drop", "ALL", "--cap-add", "NET_BIND_SERVICE", "--security-opt", "no-new-privileges",
		"--read-only", "--tmpfs", "/config:rw,nosuid,nodev,size=16m", "--tmpfs", "/tmp:rw,nosuid,nodev,size=16m",
		"--mount", "type=volume,src=" + proxyVolume(owner) + ",dst=/data",
		"--mount", mountBind(caddyfilePath(dir), "/etc/caddy/Caddyfile", true),
		"--mount", mountBind(ProxyCertificateDir(dir), certificateInContainer, true)}
	if !c.PagesOnly {
		args = append(append(args, "--mount", mountBind(ReleasesRoot, releasesInContainer, true)), sitesMount()...)
	}
	args = append(append(args, besideServer()...), proxyEnvironmentArgs(dir)...)
	args = append(args, ContainerLogging(journald, "proxy").dockerArgs()...)
	return append(args, c.Images.Proxy)
}
