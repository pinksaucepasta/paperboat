package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/installation"
	parts "github.com/pinksaucepasta/paperboat/shared/installation"
)

// The services are what pbh runs beside the server: Garage as the file storage and GlitchTip as the error tracker, in pbh's own
// containers, and its watcher. helper/cmd/paperboat-dev-services runs them, since only the helper module may use pbh's code.

const (
	storageAddress = "127.0.0.1:3900"
	trackerAddress = "127.0.0.1:3910"
	devVersion     = "dev-local"
)

// services is what the others need to use the storage and the tracker; empty without Docker.
type services struct {
	Server         map[string]string // settings of the server
	Console, Admin string            // where the pages send their errors
}

func (s *settings) servicesDir() string { return servicesDir(s.dir) }

func servicesDir(dir string) string { return filepath.Join(dir, "services") }

// servicesCommand is the program with what it always needs.
func (s *settings) servicesCommand(ctx context.Context, command string, secrets ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, s.bin("paperboat-dev-services"), command, "-dir", s.servicesDir(), "-node", filepath.Join(s.dir, "node"), "-domain", s.domain, "-email", adminEmail,
		"-server", serverAddress, "-address", s.address.String(), "-version", devVersion, fmt.Sprintf("-containers=%t", s.docker))
	cmd.Env = environment(secrets...)
	return cmd
}

// startServices starts them and returns how to use them. They get ready while the rest starts (awaitServices).
func (s *stack) startServices(ctx context.Context) error {
	if err := os.MkdirAll(s.servicesDir(), 0o700); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(s.servicesDir(), "state")); err != nil {
		return err
	}
	password, err := kept(filepath.Join(s.dir, "tracker-password"))
	if err != nil {
		return err
	}
	if s.docker {
		connection, err := s.trackerDatabase(ctx)
		if err != nil {
			return fmt.Errorf("the error tracker's database: %w", err)
		}
		cmd := s.servicesCommand(ctx, "settings", "PAPERBOAT_DEV_TRACKER_DATABASE="+connection)
		said := &output{name: "services"}
		cmd.Stderr = said
		out, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("prepare the file storage and the error tracker: %w%s", err, said.end())
		}
		if err := json.Unmarshal(out, &s.use); err != nil {
			return err
		}
	}
	s.services = s.start(ctx, "services", syscall.SIGTERM, func() *exec.Cmd {
		return s.servicesCommand(context.Background(), "run", "PAPERBOAT_DEV_TRACKER_PASSWORD="+password)
	})
	return nil
}

// awaitServices waits until the storage and the tracker can be used.
func (s *stack) awaitServices(ctx context.Context) error {
	if !s.docker {
		return nil
	}
	var state []byte
	if err := await(ctx, 10*time.Minute, "the file storage and the error tracker do not start", func() (err error) {
		state, err = os.ReadFile(filepath.Join(s.servicesDir(), "state"))
		return err
	}); err != nil {
		return err
	}
	if string(state) != "ready" {
		return errors.New(string(state))
	}
	return nil
}

// removeServices takes the containers away; there are some only where the program was built.
func removeServices(ctx context.Context, dir string) {
	program := filepath.Join(dir, "bin", "paperboat-dev-services")
	if fileExists(program) {
		// Its only failure that matters, a container that stays, shows up as a taken port.
		_ = exec.CommandContext(ctx, program, "remove", "-dir", servicesDir(dir)).Run()
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// trackerName is the database of the error tracker and its user, beside Paperboat's own.
func trackerName(ctx context.Context, store *db.DB) (name string, err error) {
	err = store.SQL().QueryRowContext(ctx, `SELECT current_database()||'_glitchtip'`).Scan(&name)
	return name, err
}

// trackerDatabase makes it, as pbh does with psql, and returns its connection string.
func (s *stack) trackerDatabase(ctx context.Context) (string, error) {
	connection, err := url.Parse(s.dsn)
	if err != nil || connection.Host == "" {
		return "", errors.New("write PAPERBOAT_DEV_DATABASE as postgres://user:password@host:port/database")
	}
	password, err := kept(filepath.Join(s.dir, "tracker-database-password"))
	if err != nil {
		return "", err
	}
	store, err := db.Open(databaseConfig(s.dsn))
	if err != nil {
		return "", err
	}
	defer store.Close()
	name, err := trackerName(ctx, store)
	if err != nil {
		return "", err
	}
	var user, database bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1),EXISTS(SELECT FROM pg_database WHERE datname=$1)`, name).Scan(&user, &database); err != nil {
		return "", err
	}
	quoted := pgx.Identifier{name}.Sanitize()
	var statements []string
	if !user {
		statements = append(statements, "CREATE ROLE "+quoted)
	}
	statements = append(statements, "ALTER ROLE "+quoted+" LOGIN PASSWORD '"+password+"' CONNECTION LIMIT 25")
	if !database {
		statements = append(statements, "GRANT "+quoted+" TO CURRENT_USER", "CREATE DATABASE "+quoted+" OWNER "+quoted, "REVOKE ALL ON DATABASE "+quoted+" FROM PUBLIC")
	}
	for _, statement := range statements {
		if _, err := store.SQL().ExecContext(ctx, statement); err != nil {
			return "", fmt.Errorf("the user of the database must be allowed to make users and databases: %w", err)
		}
	}
	connection.User, connection.Path = url.UserPassword(name, password), "/"+name
	return connection.String(), nil
}

// dropTrackerDatabase is for a database that make dev did not start itself.
func dropTrackerDatabase(ctx context.Context, store *db.DB) error {
	name, err := trackerName(ctx, store)
	if err != nil {
		return err
	}
	var made bool // never without Docker, and then the user may have no right to delete one either
	if err := store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)`, name).Scan(&made); err != nil || !made {
		return err
	}
	quoted := pgx.Identifier{name}.Sanitize()
	for _, statement := range []string{"DROP DATABASE IF EXISTS " + quoted + " WITH (FORCE)", "DROP ROLE IF EXISTS " + quoted} {
		if _, err := store.SQL().ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// partsHere are the parts of a self-hosted server that run on this computer. The node is not among them: it joins by itself.
func (s *settings) partsHere() []string {
	here := []parts.Part{parts.Server, parts.Console, parts.Admin, parts.Watcher}
	if s.database == "" {
		here = append(here, parts.Database)
	}
	if s.docker {
		here = append(here, parts.Storage, parts.Tracker)
	}
	names := make([]string, len(here))
	for i, part := range here {
		names[i] = string(part)
	}
	return names
}

// joinInstallation makes this computer a machine of the installation, as pbh does with its own: the admin panel shows it under
// Servers, and the watcher runs.
func (s *stack) joinInstallation(ctx context.Context) error {
	a, err := readAccounts(s.dir)
	if err != nil {
		return err
	}
	here := s.partsHere()
	machine := s.address.String() + " " + strings.Join(here, ",")
	if a.Machine == machine {
		return nil
	}
	store, err := db.Open(databaseConfig(s.dsn))
	if err != nil {
		return err
	}
	defer store.Close()
	code, _, err := (&installation.Machines{Store: store, Now: time.Now}).CreateCode(ctx, "", here)
	if err != nil {
		return err
	}
	if out, err := s.servicesCommand(ctx, "join", "PAPERBOAT_DEV_JOIN="+code).CombinedOutput(); err != nil {
		return fmt.Errorf("add this computer to the installation: %w: %s", err, out)
	}
	a.Machine = machine
	return a.save(s.dir)
}

// reachOwnNames lets the server reach the .localhost names whatever resolver this computer has, and trust their certificates.
func reachOwnNames(domain, authority string) error {
	raw, err := os.ReadFile(authority)
	if err != nil {
		return err
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		return err
	}
	roots.AppendCertsFromPEM(raw)
	//paperboat:allow-source-policy default-http owner=paperboat-dev reason=trust_the_development_authority
	transport := http.DefaultTransport.(*http.Transport)
	dial := transport.DialContext
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if host, number, err := net.SplitHostPort(address); err == nil && domain == localDomain && strings.HasSuffix(host, "."+domain) {
			address = net.JoinHostPort("127.0.0.1", number)
		}
		return dial(ctx, network, address)
	}
	return nil
}

// names are those of the server's own parts, whose connections the edge passes on to the proxy.
func (s *settings) names() []string {
	names := []string{s.name("api"), s.name("s3"), s.name("errors")}
	if !s.local() { // the .localhost console and admin panel are plain http
		names = append(names, s.name("app"), s.name("admin"))
	}
	return names
}

// reporting are the settings with which a program of ours reports errors to the tracker, or through the server.
func (s *stack) reporting() []string {
	if !s.docker {
		return nil
	}
	return []string{"PAPERBOAT_SENTRY_ENABLED=true", "PAPERBOAT_SENTRY_RELEASE=" + devVersion}
}

// pageSettings are those pbh gives the console and the admin panel.
func (s *stack) pageSettings(dsn string) []string {
	values := []string{"PAPERBOAT_SELF_HOSTED=true"}
	if dsn != "" {
		values = append(values, "PAPERBOAT_SENTRY_DSN="+dsn)
	}
	if !s.publicCertificates() {
		values = append(values, "NODE_EXTRA_CA_CERTS="+filepath.Join(s.certificates(), "ca.pem"))
	}
	return values
}

// serverSettings are those of the storage and the tracker, in a fixed order.
func (s *stack) serverSettings() []string {
	values := s.reporting()
	for name, value := range s.use.Server {
		values = append(values, name+"="+value)
	}
	slices.Sort(values)
	return values
}
