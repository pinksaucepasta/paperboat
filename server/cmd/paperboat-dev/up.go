package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const postgresImage = "postgres:17"

// stack is what runs, in the order it was started.
type stack struct {
	*settings
	dsn   string
	parts []*part
	node  *part // nil until it is started

	services *part
	use      services
}

func (s *stack) start(ctx context.Context, name string, ending syscall.Signal, command func() *exec.Cmd) *part {
	p := start(context.WithoutCancel(ctx), name, ending, command) // stop ends the parts in order, not all at once
	s.parts = append(s.parts, p)
	return p
}

func (s *stack) stop() {
	for _, p := range slices.Backward(s.parts) {
		p.stop()
		if p == s.services { // before the database, which the error tracker still uses
			removeServices(context.Background(), s.dir)
		}
	}
	removeContainers(context.Background(), s.dir)
	if err := closeWay(context.Background(), s.dir); err != nil {
		say("dev", "%v", err)
	}
}

// up runs everything until ctx ends.
func up(ctx context.Context, root, dir string, built bool) error {
	began := time.Now()
	name := "dev"
	if built {
		name = "start"
	}
	lock, err := hold(ctx, dir, name)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := openLog(dir); err != nil {
		return err
	}
	found, err := load(ctx, root, dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(found.certificates(), 0o700); err != nil {
		return err
	}
	found.built = built
	s := &stack{settings: found}
	defer s.stop()
	groups := s.groups()
	if err := s.prepare(ctx, groups); err != nil {
		return stopped(ctx, err)
	}
	if err := s.openWay(ctx); err != nil {
		return stopped(ctx, err)
	}
	say("dev", "starting the database, the server and the services")
	server, err := s.startServer(ctx)
	if err != nil {
		return stopped(ctx, err)
	}
	groups[0].changed = server.restart
	groups[1].changed = func() { s.node.restart() }
	groups[2].changed = func() { say("pb", "install the new %s where you test it", s.bin("pb")) }
	groups[3].changed = s.services.restart
	if err := s.proxy(ctx); err != nil {
		return err
	}
	say("dev", "starting the console, the admin panel and the node")
	if err := s.startPages(ctx); err != nil {
		return err
	}
	a, err := s.people(ctx)
	if err == nil {
		err = s.startNode(ctx, a)
	}
	if err == nil {
		err = s.awaitPages(ctx)
	}
	if err == nil {
		err = s.joinInstallation(ctx)
	}
	if err == nil {
		err = s.awaitServices(ctx)
	}
	if err != nil {
		return stopped(ctx, err)
	}
	if err := s.welcome(a, time.Since(began)); err != nil {
		return err
	}
	if s.built {
		<-ctx.Done()
	} else {
		s.watch(ctx, groups)
	}
	say("dev", "stopping")
	return nil
}

// stopped is err, or nothing when Ctrl+C caused it.
func stopped(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// prepare builds the programs and installs the web packages, all at once, and for make start builds the pages.
func (s *stack) prepare(ctx context.Context, groups []*group) error {
	say("dev", "building (the first time takes some minutes)")
	failed := make([]error, len(groups)+1)
	var all sync.WaitGroup
	for i, g := range groups {
		all.Go(func() {
			defer safego.Report()
			if g.built, failed[i] = s.source(g); failed[i] == nil {
				g.waiting = g.built
				_, failed[i] = s.build(ctx, g)
			}
		})
	}
	all.Go(func() {
		defer safego.Report()
		install := exec.CommandContext(ctx, "bun", "install", "--frozen-lockfile")
		install.Dir = s.root
		if out, err := install.CombinedOutput(); err != nil {
			failed[len(groups)] = fmt.Errorf("bun install: %w\n%s", err, out)
			return
		}
		if s.built { // one after the other: each build takes a lot of memory
			if failed[len(groups)] = s.buildPage(ctx, "console", "cli", "shared"); failed[len(groups)] == nil {
				failed[len(groups)] = s.buildPage(ctx, "admin")
			}
		}
	})
	all.Wait()
	return errors.Join(failed...)
}

// environment is this process's without the settings of another Paperboat, and with values.
func environment(values ...string) []string {
	own := slices.DeleteFunc(os.Environ(), func(v string) bool {
		for _, prefix := range []string{"PAPERBOAT_", "ADMIN_", "WORKOS_", "STRIPE_", "PORT=", "NODE_ENV="} {
			if strings.HasPrefix(v, prefix) {
				return true
			}
		}
		return false
	})
	return append(own, values...)
}

// startServer starts the database, when none was given, the services and the server, and waits until the server answers.
func (s *stack) startServer(ctx context.Context) (*part, error) {
	s.dsn = s.database
	if s.dsn == "" {
		if err := s.startDatabase(ctx); err != nil {
			return nil, err
		}
	}
	if err := s.checkDatabase(ctx); err != nil {
		return nil, err
	}
	if err := s.startServices(ctx); err != nil {
		return nil, err
	}
	visitorKey, err := s.visitorKey()
	if err != nil {
		return nil, err
	}
	values := []string{"PAPERBOAT_ENV=development", "PAPERBOAT_DOMAIN=" + s.domain, "PAPERBOAT_HTTP_ADDRESS=" + serverAddress,
		"PAPERBOAT_DATABASE_DSN=" + s.dsn, "PAPERBOAT_STATE_DIRECTORY=" + filepath.Join(s.dir, "server"),
		"PAPERBOAT_RELEASE_BASE_URL=" + s.api(), "PAPERBOAT_BROWSER_LOGIN_ORIGIN=" + s.console(), "PAPERBOAT_ADMIN_ORIGIN=" + s.admin(),
		"PAPERBOAT_OPERATOR_EMAIL=" + adminEmail, "PAPERBOAT_TRUSTED_PROXY_CIDRS=127.0.0.1/32",
		fmt.Sprintf("PAPERBOAT_SELFHOST_ALLOW_PRIVATE_INGRESS=%t", !s.public()), visitorKey, "PAPERBOAT_CERTIFICATES_ENABLED=true",
		certificatesEnv + "=" + s.certificates(), "PAPERBOAT_LOG_LEVEL=" + logLevel()}
	values = append(values, s.serverSettings()...)
	if s.publicCertificates() {
		values = append(values, dnsKeyEnv+"="+os.Getenv(dnsKeyEnv), dnsCompanyEnv+"="+os.Getenv(dnsCompanyEnv))
	} else { // the development authority issues; dns-01 would need a DNS company
		values = append(values, "PAPERBOAT_CERTIFICATES_CHALLENGE=http-01", "PAPERBOAT_CERTIFICATES_ISSUER=development")
	}
	server := s.start(ctx, "server", syscall.SIGTERM, func() *exec.Cmd {
		cmd := exec.Command(s.bin("paperboat-dev-server"), "server")
		cmd.Env = environment(values...)
		return cmd
	})
	return server, await(ctx, 5*time.Minute, "the server does not start", func() error { return answers(ctx, "http://"+serverAddress+"/healthz") })
}

// visitorKey is the setting with which the console and the admin panel tell the server who their visitor is, so that the
// limits on sign-ins count per visitor, as in production.
func (s *settings) visitorKey() (string, error) {
	key, err := kept(filepath.Join(s.dir, "visitor-key"))
	return "PAPERBOAT_CONSOLE_CLIENT_IP_KEY=" + key, err
}

func logLevel() string {
	if level := os.Getenv("PAPERBOAT_LOG_LEVEL"); level != "" {
		return level
	}
	return "warn"
}

func (s *stack) startDatabase(ctx context.Context) error {
	password, err := kept(filepath.Join(s.dir, "database-password"))
	if err != nil {
		return err
	}
	data := filepath.Join(s.dir, "database")
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	if exec.CommandContext(ctx, "docker", "image", "inspect", postgresImage).Run() != nil {
		say("dev", "downloading PostgreSQL")
		if out, err := exec.CommandContext(ctx, "docker", "pull", "-q", postgresImage).CombinedOutput(); err != nil {
			return fmt.Errorf("docker pull %s: %w: %s", postgresImage, err, out)
		}
	}
	// SIGINT is PostgreSQL's fast shutdown: SIGTERM waits for every connection to leave.
	s.start(ctx, "database", syscall.SIGINT, func() *exec.Cmd {
		cmd := exec.Command("docker", "run", "--rm", "--name", container(s.dir, "database"), "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
			"-p", databaseAddress+":5432", "-v", data+":/var/lib/postgresql/data", "-e", "POSTGRES_PASSWORD", "-e", "POSTGRES_DB=paperboat",
			postgresImage, "-c", "log_min_messages=fatal", "-c", "log_checkpoints=off")
		cmd.Env = append(os.Environ(), "POSTGRES_PASSWORD="+password)
		return cmd
	})
	s.dsn = "postgres://postgres:" + url.QueryEscape(password) + "@" + databaseAddress + "/paperboat?sslmode=disable"
	return nil
}

// checkDatabase waits for the database, refuses one that is somebody else's, and checks the ports of its TCP and UDP tunnels: of the
// whole range (edgeports.PublicTCPMin to PublicTCPMax) the node opens only those.
func (s *stack) checkDatabase(ctx context.Context) error {
	store, err := db.Open(databaseConfig(s.dsn))
	if err != nil {
		return err
	}
	defer store.Close()
	if err := await(ctx, 2*time.Minute, "the database does not answer", func() error { return store.SQL().PingContext(ctx) }); err != nil {
		return err
	}
	var used bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT to_regnamespace('paperboat') IS NOT NULL`).Scan(&used); err != nil {
		return err
	}
	a, _ := readAccounts(s.dir) // none: this checkout never got this far
	if !used {
		return accounts{Domain: s.domain, Database: s.database}.save(s.dir) // from here on the database is this checkout's
	}
	if a.Domain == "" {
		return errors.New("the database already holds a Paperboat that this checkout did not make: give PAPERBOAT_DEV_DATABASE an empty one")
	}
	if a.TOTPSecret == "" {
		return errors.New("the first start did not finish: run make dev-reset, then start again")
	}
	rows, err := store.SQL().QueryContext(ctx, `SELECT port FROM paperboat.tunnel_public_ports WHERE released_at IS NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ports []port
	for rows.Next() {
		var number int
		if err := rows.Scan(&number); err != nil {
			return err
		}
		for _, network := range []string{"tcp", "udp"} {
			ports = append(ports, port{network, s.nodeListen(), number, "node, for a tunnel,"})
		}
	}
	return errors.Join(rows.Err(), refuseTaken(ports))
}

// startPages starts the console and the admin panel: for make dev they reload by themselves (next dev), for make start they are the
// built ones, run as their images do.
func (s *stack) startPages(ctx context.Context) error {
	visitorKey, err := s.visitorKey()
	if err != nil {
		return err
	}
	page := func(name, address string, values ...string) {
		host, number, _ := strings.Cut(address, ":")
		values = append(values, visitorKey, "NEXT_TELEMETRY_DISABLED=1")
		s.start(ctx, name, syscall.SIGTERM, func() *exec.Cmd {
			// With --bun as in the build: an installed Node.js can be older than Next.js allows.
			cmd := exec.Command("bun", "--bun", "run", "dev", "--hostname", host, "--port", number)
			if s.built {
				cmd = exec.Command("bun", "node_modules/next/dist/bin/next", "start", "--hostname", host, "--port", number)
			}
			cmd.Dir, cmd.Env = filepath.Join(s.root, name), environment(values...)
			return cmd
		})
	}
	page("console", consoleAddress, append(s.pageSettings(s.use.Console), "PAPERBOAT_SERVER_URL=http://"+serverAddress, "WORKOS_REDIRECT_URI="+s.console()+"/auth/callback")...)
	page("admin", adminAddress, append(s.pageSettings(s.use.Admin), "ADMIN_PAPERBOAT_SERVER_URL=http://"+serverAddress, "ADMIN_ORIGIN="+s.admin())...)
	return nil
}

func (s *stack) awaitPages(ctx context.Context) error {
	for name, address := range map[string]string{"console": consoleAddress, "admin panel": adminAddress} {
		if err := await(ctx, 5*time.Minute, "the "+name+" does not start", func() error { return answers(ctx, "http://"+address+"/runtime-config.js") }); err != nil {
			return err
		}
	}
	return nil
}

var client = &http.Client{Timeout: 2 * time.Minute} // the first request of a page compiles it

func answers(ctx context.Context, address string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", address, response.Status)
	}
	return nil
}

// nodeCommand runs the node as this user. Where that user may not open 80 and 443 it runs in a container of the PostgreSQL image,
// which has setpriv, on this computer's own network, and with the one right to open those ports.
func (s *stack) nodeCommand(settings string) *exec.Cmd {
	values := append(s.reporting(), edgeports.LocalHTTPSEnv+"="+strings.Join(append([]string{proxyAddress()}, s.names()...), " "))
	arguments := []string{s.bin("paperboat-dev-node"), "-state", s.nodeState(), "-binaries", s.bin(""), "-settings", settings}
	if s.nodeListen() != "" {
		arguments = append(arguments, "-loopback", "127.0.0.1")
	}
	if s.lowPorts {
		cmd := exec.Command(arguments[0], arguments[1:]...)
		cmd.Env = environment(values...)
		return cmd
	}
	const right = "+net_bind_service"
	run := []string{"run", "--rm", "--name", container(s.dir, "node"), "--network", "host", "--add-host", s.name("api") + ":" + s.address.String(), "-v", s.dir + ":" + s.dir}
	if s.publicCertificates() { // the image has no certificate authorities
		run = append(run, "-v", "/etc/ssl/certs:/etc/ssl/certs:ro")
	}
	for _, value := range values {
		run = append(run, "-e", value)
	}
	return exec.Command("docker", slices.Concat(run, []string{"--entrypoint", "setpriv", postgresImage,
		"--reuid", fmt.Sprint(os.Getuid()), "--regid", fmt.Sprint(os.Getgid()), "--clear-groups", "--inh-caps", right, "--ambient-caps", right}, arguments)...)
}

func (s *stack) nodeState() string { return filepath.Join(s.dir, "node") }

// kept is the secret in file, made the first time.
func kept(file string) (string, error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		raw = []byte(rand.Text())
		err = os.WriteFile(file, raw, 0o600)
	}
	return string(raw), err
}

func infoPath(dir string) string { return filepath.Join(dir, "info.txt") }

// welcome prints what is needed to sign in, and keeps the rest for make dev-info.
func (s *stack) welcome(a accounts, took time.Duration) error {
	info, err := s.info(a)
	if err != nil {
		return err
	}
	if err := os.WriteFile(infoPath(s.dir), []byte(info), 0o600); err != nil {
		return err
	}
	code, err := a.code()
	if err != nil {
		return err
	}
	text := []string{"", fmt.Sprintf("Paperboat runs (%s)", took.Round(time.Second)), "",
		"  Console       " + s.console(),
		"  Admin panel   " + s.admin(),
		"  Email         " + a.AdminEmail,
		"  Password      " + a.AdminPassword,
		"  Code          " + code, ""}
	if !s.docker {
		text = append(text, "  "+noDocker, "")
	}
	text = append(text,
		"  make dev-code   the next code",
		"  make dev-info   other addresses and accounts, join a computer or phone",
		"  make dev-logs   what the parts write", "",
		"Ctrl+C stops it; the data stays.", "")
	terminal.Lock()
	defer terminal.Unlock()
	fmt.Println(strings.Join(text, "\n"))
	return nil
}

const noDocker = "Docker does not answer: this Paperboat has no file storage and no error tracker."

// info is everything there is to know about this Paperboat, by what one looks for.
func (s *stack) info(a accounts) (string, error) {
	pb := s.bin("pb")
	inContainer := pb
	if runtime.GOOS != "linux" {
		inContainer = s.bin("pb-linux")
	}
	authority := filepath.Join(s.certificates(), "ca.pem")
	trust := fmt.Sprintf("-v %s:/opt/ca.pem:ro -e SSL_CERT_FILE=/opt/ca.pem", authority)
	if s.publicCertificates() {
		trust = "-v /etc/ssl/certs:/etc/ssl/certs:ro"
	}
	var text []string
	section := func(title string, lines ...string) {
		text = append(text, title)
		for _, line := range lines {
			text = append(text, "  "+line)
		}
		text = append(text, "")
	}
	row := func(name, value string) string { return fmt.Sprintf("%-15s%s", name, value) }
	account := func(name, email, password string) string { return row(name, fmt.Sprintf("%-22s%s", email, password)) }

	addresses := []string{row("Console", s.console()), row("Admin panel", s.admin()), row("API", s.api())}
	people := []string{account("Admin", a.AdminEmail, a.AdminPassword), account("Team member", a.MemberEmail, a.MemberPassword)}
	if s.docker {
		password, err := kept(filepath.Join(s.dir, "tracker-password"))
		if err != nil {
			return "", err
		}
		addresses = append(addresses, row("Error tracker", "https://"+s.name("errors")), row("File storage", "https://"+s.name("s3")),
			row("", "keys in "+filepath.Join(s.servicesDir(), "storage", "keys.env")))
		people = append(people, account("Error tracker", adminEmail, password))
	} else {
		addresses = append(addresses, noDocker)
	}
	section("Addresses", addresses...)
	section("Accounts (email, password)", append(people, "The admin also needs a code: make dev-code")...)
	if !s.local() {
		section("Join a computer ("+runtime.GOOS+", "+runtime.GOARCH+")", "Run the command of Add machine in the console, or copy "+pb+" to it, then:", "./pb install && pb login")
		section("Join a phone", "On the app's sign-in page choose the server "+s.api())
	}
	section("Join a container of this computer",
		fmt.Sprintf("docker run -it --hostname box --add-host %[1]s:%[2]s --add-host %[3]s:%[2]s -v %[4]s:/opt/pb:ro %[5]s ubuntu:24.04 bash -c '/opt/pb install && pb login; exec bash'", s.name("api"), s.address, s.name("s3"), inContainer, trust))
	var notes []string
	if s.local() {
		notes = append(notes, "No other computer and no phone can reach .localhost names: set PAPERBOAT_DEV_DOMAIN for that (README.md).",
			"Tunnel links and browser terminals are https: your browser warns until it trusts "+authority+".",
			fmt.Sprintf("On Linux, TCP and UDP tunnels answer at %s, not at their .localhost name.", s.address))
	} else if !s.publicCertificates() {
		notes = append(notes, "Every browser, computer and phone must first trust "+authority+".", "With the key of your DNS company nothing has to (README.md).")
	}
	if s.behind.IsValid() {
		notes = append(notes, fmt.Sprintf("%s is not an address of this computer: Paperboat takes it as the public one in front of %s.", s.address, s.behind),
			"If other computers do not get through, that is not so, or the cloud's firewall is closed (README.md names the ports).")
	}
	if len(notes) > 0 {
		section("Good to know", notes...)
	}
	return strings.Join(text, "\n"), nil
}

// accounts is who can sign in, and the node, as .dev/accounts.json keeps them.
type accounts struct {
	Domain, Database            string // what the data belongs to
	AdminEmail, AdminPassword   string
	MemberEmail, MemberPassword string
	TOTPSecret                  string
	NodeNumber                  int    // of the last node
	Node                        string // where it was set up for
	Machine                     string // this computer in the installation: its address and parts
}

func readAccounts(dir string) (accounts, error) {
	var a accounts
	raw, err := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if errors.Is(err, os.ErrNotExist) {
		return a, errors.New("there are no accounts yet: run make dev or make start first")
	}
	if err != nil {
		return a, err
	}
	return a, json.Unmarshal(raw, &a)
}

func (a accounts) save(dir string) error {
	raw, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "accounts.json")
	if err := os.WriteFile(file+".new", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}
