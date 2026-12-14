package containers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Server-mode timeouts. A migration may rewrite a large table, so it is bounded generously but not forever.
const (
	serverStopSeconds  = 30 // the server answers held waits, then drains (deploy/compose.yaml stop_grace_period)
	migrateTimeout     = 30 * time.Minute
	serverReadyTimeout = 2 * time.Minute
)

// serverRoles are the containers of a server installation in start order; they stop in reverse order.
var serverRoles = []string{"server", "proxy"}

// ErrMigrate means the database migration failed, so the server was not started on a schema it does not expect.
var ErrMigrate = errors.New("the database migration failed; the server was not started")

func serverContainer(owner, role string) string { return "paperboat-pbh-" + owner + "-" + role }

// ServerContainer is the Docker container that runs one role (server, proxy) of the installation in dir.
func ServerContainer(dir, role string) string { return serverContainer(installationOwner(dir), role) }

func proxyVolume(owner string) string { return "paperboat-pbh-" + owner + "-proxy" }

// lockOwner takes the installation's exclusive runtime ownership, as Serve does for a relay or edge.
func lockOwner(dir string) (func(), error) {
	lock, err := os.OpenFile(filepath.Join(dir, "container-owner.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("this installation already has a runtime owner")
	}
	return func() { syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); lock.Close() }, nil
}

// ServeServer runs a server installation until ctx ends or a container stops: the migration, and only when it
// succeeds the server and the proxy. Everything it started is stopped on the way out; the proxy's certificates stay.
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
	if err := prepareServerFiles(dir, c); err != nil {
		return err
	}
	owner := installationOwner(dir)
	journald := journaldAvailable(ctx)
	writeServerStatus(dir, ServerStatus{State: "starting", ServerImage: c.Images.Server})
	defer func() {
		if result != nil && ctx.Err() == nil {
			detail, exit := result.Error(), (*ChildExit)(nil)
			if errors.As(result, &exit) && exit.LastLine != "" {
				detail += ": " + exit.LastLine
			}
			writeServerStatus(dir, ServerStatus{State: "failed", ServerImage: c.Images.Server, Detail: detail})
		}
		if ctx.Err() != nil {
			result = nil // a stop requested by systemd (restart, upgrade, uninstall) is not a failure
		}
		cleanup, cancel := context.WithTimeout(context.Background(), (2*serverStopSeconds+30)*time.Second)
		defer cancel()
		result = errors.Join(result, stopServerContainers(cleanup, owner))
	}()
	// A crash of pbh can leave containers behind.
	if err := stopServerContainers(ctx, owner); err != nil {
		return err
	}
	if err := runMigrate(ctx, dir, c, owner, out, true); err != nil {
		return err
	}
	fmt.Fprintln(out, "Database migrations applied.")
	if _, err := docker(ctx, serverArgs(dir, c, owner, journald, false)...); err != nil {
		return errors.New("start the server container failed")
	}
	if err := waitServerHealthy(ctx, serverContainer(owner, "server"), owner); err != nil {
		return err
	}
	fmt.Fprintln(out, "Paperboat server ready.")
	// Post-deployment migrations (dropping what the previous release still read) run once the new server serves, so
	// a failed upgrade can put the previous image back on a schema it still reads (deploy/rollout-server.py's order).
	if err := runMigrate(ctx, dir, c, owner, out, false); err != nil {
		return err
	}
	if _, err := docker(ctx, proxyArgs(dir, c, owner, journald)...); err != nil {
		return errors.New("start the HTTPS proxy container failed")
	}
	fmt.Fprintln(out, "HTTPS proxy started for https://"+c.APIHost())
	writeServerStatus(dir, ServerStatus{State: "ready", ServerImage: c.Images.Server})
	return superviseServer(ctx, owner, c)
}

// prepareServerFiles writes what the containers read and pbh derives: the Caddyfile and the server's directory. The
// release origin is created by install (the service may not write outside the state directory).
func prepareServerFiles(dir string, c ServerConfig) error {
	if err := os.MkdirAll(serverDataDir(dir), 0o700); err != nil {
		return err
	}
	if info, err := os.Stat(filepath.Join(ReleasesRoot, "current")); err != nil || !info.IsDir() {
		return errors.New("the release origin " + ReleasesRoot + "/current is missing; rerun pbh install")
	}
	return os.WriteFile(caddyfilePath(dir), []byte(caddyfile(c)), 0o644)
}

func superviseServer(ctx context.Context, owner string, c ServerConfig) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		for _, role := range serverRoles {
			name := serverContainer(owner, role)
			running, err := containerRunning(ctx, name, owner)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				return err
			}
			if !running {
				return &ChildExit{Err: fmt.Errorf("the %s container stopped; the service restarts it", role), LastLine: lastOutputLine(name)}
			}
		}
	}
}

// runMigrate runs the server image's migrate command to completion (preDeploy: only the migrations the previous
// release can run beside). Its output goes to the service journal.
func runMigrate(ctx context.Context, dir string, c ServerConfig, owner string, out io.Writer, preDeploy bool) error {
	bounded, cancel := context.WithTimeout(ctx, migrateTimeout)
	defer cancel()
	args := serverArgs(dir, c, owner, false, true)
	if preDeploy {
		args = append(args, "--pre-deploy")
	}
	cmd := exec.CommandContext(bounded, "docker", args...)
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

// healthURL is the server's own health endpoint on loopback; a variable so tests can point it at a fake.
var healthURL = "http://" + serverHTTPAddress + "/healthz"

func waitServerHealthy(ctx context.Context, name, owner string) error {
	ready, cancel := context.WithTimeout(ctx, serverReadyTimeout)
	defer cancel()
	client := &http.Client{Timeout: 3 * time.Second}
	for {
		request, err := http.NewRequestWithContext(ready, http.MethodGet, healthURL, nil)
		if err != nil {
			return err
		}
		if response, err := client.Do(request); err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
		}
		if running, err := containerRunning(ready, name, owner); err == nil && !running {
			return &ChildExit{Err: errors.New("the server stopped while starting"), LastLine: lastOutputLine(name)}
		}
		select {
		case <-ready.Done():
			return &ChildExit{Err: errors.New("the server did not become healthy"), LastLine: lastOutputLine(name)}
		case <-time.After(time.Second):
		}
	}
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
	State       string    `json:"state"` // starting, ready, failed
	ServerImage string    `json:"server_image"`
	Detail      string    `json:"detail,omitempty"`
	At          time.Time `json:"at"`
}

func serverStatusPath(dir string) string { return filepath.Join(dir, "server", "status.json") }

func writeServerStatus(dir string, s ServerStatus) {
	s.At = time.Now().UTC()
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

func stopServerContainers(ctx context.Context, owner string) error {
	var errs []error
	for _, role := range []string{"proxy", "server", "migrate"} {
		errs = append(errs, stopOwned(ctx, serverContainer(owner, role), owner, serverStopSeconds))
	}
	return errors.Join(errs...)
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
	if err := stopServerContainers(ctx, owner); err != nil {
		return err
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

// serverArgs runs the server (or, with migrate, its one-shot migration) on the host network, listening on loopback
// only, read-only, with no capabilities. It mounts only its secrets and error-reporting DSN (read-only) and its own data.
func serverArgs(dir string, c ServerConfig, owner string, journald, migrate bool) []string {
	role, mode := "server", []string{"-d"}
	if migrate {
		role, mode = "migrate", []string{"--rm"}
	}
	args := append([]string{"run"}, mode...)
	args = append(args, "--name", serverContainer(owner, role), "--label", ownerLabel+"="+owner,
		"--network", "host", "--user", "0:0", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,size=64m", "--stop-timeout", strconv.Itoa(serverStopSeconds),
		"--mount", bindMount(ServerSecretsDir(dir), true), "--mount", bindMount(serverDataDir(dir), false))
	if dsn := filepath.Join(dir, SentryDSNFile); fileExists(dsn) {
		args = append(args, "--mount", bindMount(dsn, true))
	}
	args = append(args, "--mount", mountBind(ReleasesRoot, releasesInContainer, true))
	// The operator's file first, then pbh's own settings: a later --env wins, so a flag beats the file.
	if fileExists(ServerEnvFile(dir)) {
		args = append(args, "--env-file", ServerEnvFile(dir))
	}
	for _, e := range serverEnvironment(dir, c) {
		args = append(args, "--env", e)
	}
	if !migrate {
		args = append(args, ContainerLogging(journald, "server").dockerArgs()...)
	}
	command := "serve"
	if migrate {
		command = "migrate"
	}
	return append(args, c.Images.Server, "/usr/local/bin/paperboat-server", command)
}

// proxyArgs runs Caddy on the host network (ports 80 and 443) with only the capability to bind them. Its ACME account
// and certificates live in a named volume, so a restart does not ask Let's Encrypt again.
func proxyArgs(dir string, c ServerConfig, owner string, journald bool) []string {
	args := []string{"run", "-d", "--name", serverContainer(owner, "proxy"), "--label", ownerLabel + "=" + owner,
		"--network", "host", "--cap-drop", "ALL", "--cap-add", "NET_BIND_SERVICE", "--security-opt", "no-new-privileges",
		"--read-only", "--tmpfs", "/config:rw,nosuid,nodev,size=16m", "--tmpfs", "/tmp:rw,nosuid,nodev,size=16m",
		"--mount", "type=volume,src=" + proxyVolume(owner) + ",dst=/data",
		"--mount", mountBind(caddyfilePath(dir), "/etc/caddy/Caddyfile", true),
		"--mount", mountBind(ReleasesRoot, releasesInContainer, true)}
	args = append(args, ContainerLogging(journald, "proxy").dockerArgs()...)
	return append(args, c.Images.Proxy)
}
