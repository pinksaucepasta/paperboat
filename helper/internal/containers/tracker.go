package containers

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// The error tracker run by pbh is GlitchTip (https://glitchtip.com/documentation/install), web and worker in one process, without
// Valkey, on loopback and reached from outside only through the proxy. Its database is its own one in Paperboat's PostgreSQL
// (database.Tracker). Paperboat never waits for it: it may be slow, full or away.
const (
	trackerImage   = "glitchtip/glitchtip:7.0.3@sha256:c25e1eb4cfdab78e58a9a32e6a91e2ba883151c3424ae82673b275318436150a"
	TrackerAddress = "127.0.0.1:3910"
	trackerMemory  = "512m"
	trackerUser    = 5000 // the image's own
	// trackerDays is how long events are kept.
	trackerDays = 30
	// trackerConnections of its server, opened when needed; a script pbh runs in the container takes five more at most
	// (database.trackerLimit). Most of its requests hold one connection while they wait for a second: with five here, five
	// requests at once blocked each other for half a minute. 20 is GlitchTip's own default.
	trackerConnections = 20
	// TrackerProjectEvents is how many events a project may send in a day (UTC).
	TrackerProjectEvents = 5000
	// trackerProjectLines is the same for log lines, of which our programs send at most 86,400 (reporting.MaxLinesPerMinute).
	trackerProjectLines = 100000
	// trackerLogDays is how long log lines are kept.
	trackerLogDays = 7
	// trackerBytes is how large its database may grow; past it nothing new is taken until old events ran out.
	trackerBytes = 5 << 30
	// trackerFreeBytes must stay free on the disk, or the tracker is stopped.
	trackerFreeBytes = 2 << 30
	// trackerStartup: the first start makes all its tables.
	trackerStartup = 5 * time.Minute
)

// TrackerProjects are the projects pbh makes, one for each program that reports. A project's number is its place here, from 1, so
// that its address is known before the tracker ever ran: only append.
var TrackerProjects = []string{"server", "console", "admin", "edge", "relay", "pb", "app"}

//go:embed tracker_setup.py
var trackerSetup string

// TrackerKeys are made once by PrepareTracker; the tracker takes them over at every start, also into a restored database.
type TrackerKeys struct {
	Secret   string            `json:"secret"`   // signs its sessions
	Token    string            `json:"token"`    // with which the server reads errors for the admin panel
	Database string            `json:"database"` // of its user on a database server of the owner
	Projects map[string]string `json:"projects"` // project -> the public key in its address
}

// DSN is where project's program sends its errors; host is the tracker's public name.
func (k TrackerKeys) DSN(host, project string) string {
	return fmt.Sprintf("https://%s@%s/%d", k.Projects[project], host, slices.Index(TrackerProjects, project)+1)
}

// TrackerSettings are the settings with which the server of the same machine reports to the tracker and reads it for the admin panel.
func TrackerSettings(host string, keys TrackerKeys) map[string]string {
	var others []string
	for _, project := range []string{"pb", "app", "relay", "edge"} { // the server passes their reports on
		others = append(others, project+"="+keys.DSN(host, project))
	}
	return map[string]string{"PAPERBOAT_SENTRY_DSN": keys.DSN(host, "server"), "PAPERBOAT_SENTRY_PROJECT_DSNS": strings.Join(others, ","),
		installation.TrackerHost: host, "PAPERBOAT_SENTRY_INTERNAL_ADDRESS": TrackerAddress, "PAPERBOAT_SENTRY_API_BASE_URL": "https://" + host,
		"PAPERBOAT_SENTRY_ORGANIZATION": "paperboat", "PAPERBOAT_SENTRY_PROJECTS": strings.Join(TrackerProjects, ","), "PAPERBOAT_SENTRY_API_TOKEN": keys.Token}
}

func trackerFolder(dir string) string   { return filepath.Join(dir, "tracker") }
func trackerKeysFile(dir string) string { return filepath.Join(trackerFolder(dir), "keys.json") }
func trackerEnvFile(dir string) string  { return filepath.Join(trackerFolder(dir), "env") }
func trackerCAFile(dir string) string   { return filepath.Join(trackerFolder(dir), "database-ca.crt") }
func trackerDSNFile(dir string) string  { return filepath.Join(trackerFolder(dir), "database-url") }
func trackerKeyFile(dir string) string  { return filepath.Join(trackerFolder(dir), "secret-key") }
func trackerUploads(dir string) string  { return filepath.Join(trackerFolder(dir), "uploads") }

// TrackerContainer is the Docker container of the installation's error tracker.
func TrackerContainer(dir string) string { return serverContainer(installationOwner(dir), "tracker") }

func trackerMachineFile(dir string) string { return filepath.Join(dir, "tracker-machine.json") }

// LoadTrackerMachine is the other machine that runs the error tracker, as the server's machine keeps it; nil without one.
func LoadTrackerMachine(dir string) (*installation.TrackerMachine, error) {
	data, err := readPrivateFile(trackerMachineFile(dir), 4<<10)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m installation.TrackerMachine
	return &m, json.Unmarshal(data, &m)
}

// SaveTrackerMachine keeps m, or nothing.
func SaveTrackerMachine(dir string, m *installation.TrackerMachine) error {
	if m == nil {
		return removeFile(trackerMachineFile(dir))
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return WritePrivateFile(trackerMachineFile(dir), data)
}

// WriteTrackerSetup leaves setup for the server to hand to its machine, or takes it away. What that machine had to read errors with
// does not work any more at the next tracker.
func WriteTrackerSetup(dir string, setup *installation.TrackerSetup) error {
	path := filepath.Join(serverDataDir(dir), installation.TrackerSetupFile)
	if setup == nil {
		if !fileExists(path) {
			return nil
		}
		keys, err := LoadTrackerKeys(dir, false)
		if err != nil {
			return err
		}
		keys.Token, keys.Secret = "", ""
		data, err := json.Marshal(keys)
		if err != nil {
			return err
		}
		return errors.Join(WritePrivateFile(trackerKeysFile(dir), data), removeFile(path))
	}
	if err := os.MkdirAll(serverDataDir(dir), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(setup)
	if err != nil {
		return err
	}
	return WritePrivateFile(path, data)
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// TakeTrackerSetup keeps the authority of setup's database and returns the connection string for programs on this machine.
func TakeTrackerSetup(dir string, setup installation.TrackerSetup) (string, error) {
	if len(setup.CA) == 0 {
		return setup.Connection, nil
	}
	u, err := url.Parse(setup.Connection)
	if err != nil {
		return "", errors.New("the error tracker's database has no usable connection string") // the error would repeat the password
	}
	path := filepath.Join(trackerFolder(dir), "from-database-ca")
	if err := WritePrivateFile(path, setup.CA); err != nil {
		return "", err
	}
	query := u.Query()
	query.Set("sslrootcert", path)
	u.RawQuery = query.Encode()
	return u.String(), nil
}

// PrepareTrackerFrom is PrepareTracker with the keys the server's machine made.
func PrepareTrackerFrom(dir string, setup installation.TrackerSetup, connection string) error {
	var keys TrackerKeys
	if err := json.Unmarshal(setup.Keys, &keys); err != nil {
		return err
	}
	if err := WritePrivateFile(trackerKeysFile(dir), setup.Keys); err != nil {
		return err
	}
	return PrepareTracker(dir, setup.Host, connection, keys)
}

// PrepareTracker writes the settings the container starts with. host is its public name and connection its own database's
// connection string.
func PrepareTracker(dir, host, connection string, keys TrackerKeys) error {
	if !filepath.IsAbs(dir) || !ValidDomain(host) {
		return errors.New("the error tracker's folder or name is invalid")
	}
	if strings.ContainsAny(connection, "\r\n\x00") || connection == "" {
		return errors.New("the error tracker's database has no usable connection string")
	}
	if err := os.MkdirAll(trackerUploads(dir), 0o700); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(trackerUploads(dir), trackerUser, trackerUser); err != nil {
			return err
		}
	}
	connection, err := trackerCA(dir, connection)
	if err != nil {
		return err
	}
	if err := errors.Join(writeTrackerFile(trackerDSNFile(dir), []byte(connection)), writeTrackerFile(trackerKeyFile(dir), []byte(keys.Secret)),
		WritePrivateFile(trackerEnvFile(dir), []byte(trackerEnvironment(host)))); err != nil {
		return fmt.Errorf("write the error tracker's settings: %w", err)
	}
	return nil
}

// Where the container finds the files with secrets: what is in its environment, docker inspect shows.
const (
	trackerCAInContainer  = "/database-ca.crt"
	trackerDSNInContainer = "/run/secrets/database-url"
	trackerKeyInContainer = "/run/secrets/secret-key"
)

// writeTrackerFile writes a file that only the container's user (and root) reads.
func writeTrackerFile(path string, data []byte) error {
	if err := WritePrivateFile(path, data); err != nil || os.Geteuid() != 0 {
		return err
	}
	return os.Chown(path, trackerUser, trackerUser)
}

// trackerCA gives the container its own copy of the certificate authority connection names, which only root may read where it is.
func trackerCA(dir, connection string) (string, error) {
	u, err := url.Parse(connection)
	if err != nil {
		return "", errors.New("the error tracker's database has no usable connection string") // the error would repeat the password
	}
	query := u.Query()
	if query.Get("sslcert")+query.Get("sslkey") != "" {
		return "", errors.New("the error tracker cannot sign in to its database with a certificate; give its user a password")
	}
	from := query.Get("sslrootcert")
	if !filepath.IsAbs(from) {
		return connection, nil
	}
	ca, err := os.ReadFile(from)
	if err != nil {
		return "", fmt.Errorf("read the certificate authority of the error tracker's database: %w", err)
	}
	if err := writeTrackerFile(trackerCAFile(dir), ca); err != nil {
		return "", err
	}
	query.Set("sslrootcert", trackerCAInContainer)
	u.RawQuery = query.Encode()
	return u.String(), nil
}

// LoadTrackerKeys reads the keys. With write the missing ones are made and kept; without, they are only made up, for a check.
func LoadTrackerKeys(dir string, write bool) (TrackerKeys, error) {
	var keys TrackerKeys
	data, err := readPrivateFile(trackerKeysFile(dir), 16<<10)
	if err == nil {
		err = json.Unmarshal(data, &keys)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return keys, err
	}
	random := func(size int) string {
		b := make([]byte, size)
		_, _ = rand.Read(b) // never fails
		return hex.EncodeToString(b)
	}
	changed := false
	fill := func(value *string, size int) {
		if *value == "" {
			*value, changed = random(size), true
		}
	}
	fill(&keys.Secret, 32)
	fill(&keys.Token, 32)
	fill(&keys.Database, 24)
	if keys.Projects == nil {
		keys.Projects = map[string]string{}
	}
	for _, project := range TrackerProjects {
		key := keys.Projects[project]
		fill(&key, 16)
		keys.Projects[project] = key
	}
	if !changed || !write {
		return keys, nil
	}
	if data, err = json.Marshal(keys); err != nil {
		return keys, err
	}
	return keys, WritePrivateFile(trackerKeysFile(dir), data)
}

func trackerEnvironment(host string) string {
	address, port, _ := strings.Cut(TrackerAddress, ":")
	return strings.Join([]string{
		"DATABASE_URL_FILE=" + trackerDSNInContainer,
		"SECRET_KEY_FILE=" + trackerKeyInContainer,
		"GLITCHTIP_URL=https://" + host,
		"ALLOWED_HOSTS=" + host + "," + address,
		"TRUSTED_PROXIES=loopback",
		"VALKEY_URL=",
		"GRANIAN_HOST=" + address,
		"GRANIAN_PORT=" + port,
		"GRANIAN_WORKERS=1",
		"VTASKS_INGEST_CONCURRENCY=2",
		"DATABASE_POOL_MIN_SIZE=1",
		"DATABASE_POOL_MAX_SIZE=" + strconv.Itoa(trackerConnections),
		"GLITCHTIP_RETENTION_DAYS=" + strconv.Itoa(trackerDays),
		"GLITCHTIP_LOG_RETENTION_DAYS=" + strconv.Itoa(trackerLogDays),
		"ENABLE_USER_REGISTRATION=false",
		"ENABLE_ORGANIZATION_CREATION=false",
		"GLITCHTIP_ENABLE_UPTIME=false", // the server's own Problems page does that
		"LOG_LEVEL=WARNING",
	}, "\n") + "\n"
}

// trackerArgs gives it the last place on the machine: little processor time when others need it, and the first to go when memory
// runs out.
func trackerArgs(dir, owner, connection string, journald bool) []string {
	args := []string{"run", "-d", "--name", serverContainer(owner, "tracker"), "--label", ownerLabel + "=" + owner,
		"--network", "host", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only",
		"--tmpfs", "/tmp:rw,nosuid,nodev,size=128m", "--memory", trackerMemory, "--memory-swap", trackerMemory, "--cpus", "1",
		"--cpu-shares", "128", "--oom-score-adj", "800", "--pids-limit", "256",
		"--stop-timeout", strconv.Itoa(serverStopSeconds), "--env-file", trackerEnvFile(dir),
		"--mount", mountBind(trackerDSNFile(dir), trackerDSNInContainer, true), "--mount", mountBind(trackerKeyFile(dir), trackerKeyInContainer, true),
		"--mount", mountBind(trackerUploads(dir), "/code/uploads", false)}
	if strings.Contains(connection, url.QueryEscape(trackerCAInContainer)) {
		args = append(args, "--mount", mountBind(trackerCAFile(dir), trackerCAInContainer, true))
	}
	if userID() != 0 { // the files are not the image's own user's
		args = append(args, "--user", fmt.Sprintf("%d:%d", userID(), groupID()))
	}
	args = append(args, ContainerLogging(journald, "tracker").dockerArgs()...)
	return append(args, trackerImage)
}

// trackerConnection is the connection string PrepareTracker wrote.
func trackerConnection(dir string) (string, error) {
	data, err := readPrivateFile(trackerDSNFile(dir), 16<<10)
	return string(data), err
}

// StartTracker runs GlitchTip with what PrepareTracker wrote and makes its projects and first account, for email. A container that
// already runs with the same settings stays.
func StartTracker(ctx context.Context, dir, email string) error {
	connection, err := trackerConnection(dir)
	if err != nil {
		return fmt.Errorf("read the error tracker's settings: %w", err)
	}
	env, err := readPrivateFile(trackerEnvFile(dir), 16<<10)
	if err != nil {
		return fmt.Errorf("read the error tracker's settings: %w", err)
	}
	keys, err := LoadTrackerKeys(dir, true)
	if err != nil {
		return fmt.Errorf("read the error tracker's keys: %w", err)
	}
	if err := EnsureImage(ctx, trackerImage, nil); err != nil {
		return err
	}
	owner, name := installationOwner(dir), TrackerContainer(dir)
	args := trackerArgs(dir, owner, connection, journaldAvailable(ctx))
	spec := argsSpec(append(slices.Clone(args), string(env), connection, keys.Secret))
	info, exists, err := inspectContainer(ctx, name)
	if err != nil {
		return err
	}
	if !exists || !info.Running || info.Owner != owner || info.Spec != spec {
		if err := stopOwned(ctx, name, owner, serverStopSeconds); err != nil {
			return err
		}
		if _, err := docker(ctx, withLabel(args, specLabel+"="+spec)...); err != nil {
			return errors.New("start the error tracker's container failed")
		}
	}
	if err := waitTracker(ctx, name, owner); err != nil {
		return err
	}
	return setUpTracker(ctx, name, email, keys)
}

func waitTracker(ctx context.Context, name, owner string) error {
	ready, cancel := context.WithTimeout(ctx, trackerStartup)
	defer cancel()
	for {
		if serverAnswers(ready, TrackerAddress, "/_health/") == nil {
			return nil
		}
		if running, err := containerRunning(ready, name, owner); err == nil && !running {
			return &ChildExit{Err: errors.New("the error tracker stopped while starting"), LastLine: lastOutputLine(name)}
		}
		select {
		case <-ready.Done():
			return &ChildExit{Err: errors.New("the error tracker did not become ready"), LastLine: lastOutputLine(name)}
		case <-time.After(time.Second):
		}
	}
}

// setUpTracker runs tracker_setup.py inside the container. The keys travel on its input: nothing of them is on a command line.
func setUpTracker(ctx context.Context, name, email string, keys TrackerKeys) error {
	wanted, err := json.Marshal(map[string]any{"email": email, "token": keys.Token, "order": TrackerProjects, "keys": keys.Projects})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	said, err := trackerShell(ctx, name, trackerSetup, func(to io.Writer) error {
		_, err := to.Write(wanted)
		return err
	})
	if err != nil || !strings.Contains(said, "tracker is set up") {
		return errors.New("making the error tracker's projects failed") // what it said may quote a key
	}
	return nil
}

const trackerLinkScript = `from allauth.account.utils import user_pk_to_url_str
from django.conf import settings
from django.contrib.auth.tokens import default_token_generator
from apps.users.models import User
user = User.objects.filter(is_superuser=True, is_active=True).order_by("pk").first()
key = user_pk_to_url_str(user) + "-" + default_token_generator.make_token(user)
print("account " + user.email)
print("link " + settings.HEADLESS_FRONTEND_URLS["account_reset_password_from_key"].format(key=key))
`

// TrackerLink is a link with which the error tracker's owner chooses a password, and the address they sign in with. The link ends with
// the password, or after three days.
func TrackerLink(ctx context.Context, dir string) (link, email string, err error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	said, err := trackerShell(ctx, TrackerContainer(dir), trackerLinkScript, func(io.Writer) error { return nil })
	_, said, _ = strings.Cut(said, "account ")
	email, said, _ = strings.Cut(said, "\n")
	_, link, found := strings.Cut(said, "link https://")
	link, _, _ = strings.Cut(link, "\n")
	if err != nil || !found {
		return "", "", errors.New("the error tracker does not run yet; try again in a minute, or see pbh logs tracker")
	}
	return "https://" + strings.TrimSpace(link), strings.TrimSpace(email), nil
}

// trackerShell runs a script inside the tracker's container, which reads what input writes, and returns what it said.
func trackerShell(ctx context.Context, name, script string, input func(io.Writer) error) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", "exec", "-i", name, "python", "manage.py", "shell", "-c", script)
	var said cappedOutput
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &said, &said, 2*time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	err = input(stdin)
	_ = stdin.Close()
	if waited := cmd.Wait(); err == nil {
		err = waited
	}
	return string(said.Bytes()), err
}

// TrackerLimits is the statement that holds the tracker to its share: a project over its number for the day, or everything while
// the database is too large, is answered with "too many" until that is over. A throttle the owner set by hand stays.
func TrackerLimits() string {
	return fmt.Sprintf(`with today as (select project_id, sum(events) as events, sum(lines) as lines from (
  select project_id, date, count as events, 0 as lines from projects_issueeventprojecthourlystatistic union all
  select project_id, date, count, 0 from projects_transactioneventprojecthourlystatistic union all
  select project_id, date, 0, count from projects_logprojecthourlystatistic) s
 where date >= date_trunc('day', now(), 'UTC') group by project_id),
over as (select p.id, coalesce(t.events, 0) >= %d or coalesce(t.lines, 0) >= %d as full from projects_project p left join today t on t.project_id = p.id),
changed as (update projects_project p set event_throttle_rate = case when o.full then 100 else 0 end from over o
 where o.id = p.id and (o.full and p.event_throttle_rate < 100 or not o.full and p.event_throttle_rate = 100))
update organizations_ext_organization set is_accepting_events = pg_database_size(current_database()) < %d
 where is_accepting_events <> (pg_database_size(current_database()) < %d);`, TrackerProjectEvents, trackerProjectLines, int64(trackerBytes), int64(trackerBytes))
}

// TrackerWaiting is the statement that names the oldest event the tracker took at least two minutes ago and has not begun to store.
const TrackerWaiting = `select id from db_queuedtask where queue = 'ingest' and status = 'QUEUED' and coalesce(run_after, created_at) < now() - interval '2 minutes'
 order by created_at limit 1;`

// TrackerSQL runs a statement in the tracker's database and returns what it selects (main sets it: this package does not know
// PostgreSQL).
var TrackerSQL func(ctx context.Context, connection, sql string) (string, error)

// RestartTracker starts the tracker again if it runs here.
func RestartTracker(ctx context.Context, dir string) error {
	name := TrackerContainer(dir)
	if running, err := containerRunning(ctx, name, installationOwner(dir)); err != nil || !running {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if _, err := dockerWithDeadline(ctx, "restart", "--time", "10", name); err != nil {
		return errors.New("starting the error tracker again failed")
	}
	return nil
}

// trackerQueue is what the last calls of hold saw: the event that waited longest, and the one the tracker was started again for.
type trackerQueue struct{ waiting, restarted string }

// hold keeps the tracker within its limits and starts it again when the event that waited longest still is the one of the last call:
// after PostgreSQL went away its worker can stay stuck for good, while its web part goes on taking events. Once for each event: one
// that cannot be stored at all stays.
func (q *trackerQueue) hold(ctx context.Context, dir, connection string) error {
	last := q.waiting
	q.waiting = ""
	if _, err := TrackerSQL(ctx, connection, TrackerLimits()); err != nil {
		return err
	}
	oldest, err := TrackerSQL(ctx, connection, TrackerWaiting)
	if err != nil {
		return err
	}
	q.waiting = strings.TrimSpace(oldest)
	switch {
	case q.waiting == "" || q.waiting != last:
		return nil
	case q.waiting == q.restarted:
		return errors.New("it takes errors and does not store them, also after it was started again")
	}
	if err := RestartTracker(ctx, dir); err != nil {
		return err
	}
	q.restarted = q.waiting
	return errors.New("it took errors and did not store them, so it was started again")
}

// keepTracker has the error tracker run and keeps it within its limits as long as the service does. A failure is said once, tried
// again ever more rarely, and touches nothing else.
func (s *serverRuntime) keepTracker(ctx context.Context) {
	defer safego.Report()
	const shortest, longest = 10 * time.Second, 10 * time.Minute
	name, said, queue, wait := serverContainer(s.owner, "tracker"), "", trackerQueue{}, shortest
	for started, maps := false, false; ctx.Err() == nil; {
		_, free, err := diskSpace(trackerFolder(s.dir))
		if err == nil && free < trackerFreeBytes {
			started, err = false, errors.Join(errors.New("the disk is almost full, so it is stopped until there is room"), stopOwned(ctx, name, s.owner, serverStopSeconds))
		} else if err == nil {
			var running bool
			if running, err = containerRunning(ctx, name, s.owner); err == nil && (!running || !started) {
				err = StartTracker(ctx, s.dir, s.c.Email)
				started = err == nil
			}
		}
		if err == nil && TrackerSQL != nil {
			var connection string
			if connection, err = trackerConnection(s.dir); err == nil {
				// psql runs on this machine, where the authority is in the folder
				connection = strings.Replace(connection, url.QueryEscape(trackerCAInContainer), url.QueryEscape(trackerCAFile(s.dir)), 1)
				err = queue.hold(ctx, s.dir, connection)
			}
		}
		problem := ""
		if err != nil && ctx.Err() == nil {
			problem = err.Error()
			if exit := (*ChildExit)(nil); errors.As(err, &exit) && exit.LastLine != "" {
				problem += ": " + exit.LastLine
			}
			wait = min(2*wait, longest)
		} else {
			wait = time.Minute
		}
		if problem != "" && problem != said {
			fmt.Fprintf(s.out, "The error tracker has a problem, Paperboat goes on without it: %s (pbh logs tracker)\n", problem)
		}
		said = problem
		if started && !maps && len(s.c.TrackerPages) > 0 {
			maps = true
			go s.keepTrackerMaps(ctx, name)
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}
