package database

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
)

// Our own cluster, beside whatever PostgreSQL the machine already has, which is never touched.
const (
	pgVersion = "17"
	pgCluster = "paperboat"
	dbName    = "paperboat" // the database and its role
	// trackerDB is the error tracker's database and its role, which cannot open Paperboat's.
	trackerDB = "glitchtip"
	etcDir    = "/etc/postgresql/" + pgVersion + "/" + pgCluster
	pgBin     = "/usr/lib/postgresql/" + pgVersion + "/bin"
	// LogFile is where the cluster writes its log (Debian's pg_ctlcluster).
	LogFile = "/var/log/postgresql/postgresql-" + pgVersion + "-" + pgCluster + ".log"
)

// Restarted is called after every restart of the database, for what does not survive losing its connections (main sets it: this
// package does not know the containers).
var Restarted = func(context.Context) {}

// Restart restarts the database pbh runs.
func Restart(ctx context.Context) error {
	_, err := run(ctx, command{}, "pg_ctlcluster", pgVersion, pgCluster, "restart")
	if err == nil {
		Restarted(ctx)
	}
	return err
}

// Install puts PostgreSQL on this machine for a server on the same machine and returns its connection string. Running it
// again returns the same one and changes nothing that is in place.
func Install(ctx context.Context, out io.Writer) (string, error) {
	password, port, err := install(ctx, out, access{})
	if err != nil {
		return "", err
	}
	return dsn(password, "127.0.0.1", port, "disable"), nil
}

// Tracker makes the error tracker's own database beside Paperboat's and returns its connection string. connection is what
// Install or InstallFor answered: the same server, reached the same way.
func Tracker(ctx context.Context, connection string) (string, error) {
	u, err := url.Parse(connection)
	if err != nil {
		return "", errors.New("the database's address is not a connection string") // the error would repeat the password
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return "", errors.New("the database's address has no port")
	}
	password, err := ensureRole(ctx, port, trackerDB)
	if err != nil {
		return "", fmt.Errorf("make the error tracker's database and its user: %w", err)
	}
	if _, err := psql(ctx, port, "postgres", "ALTER ROLE "+trackerDB+trackerLimit+";"); err != nil {
		return "", fmt.Errorf("limit the error tracker's connections: %w", err)
	}
	return trackerDSN(*u, password), nil
}

// TrackerAgain is Tracker after the database of this machine went back to a moment that may lie before the tracker was added.
func TrackerAgain(ctx context.Context) error {
	list, err := run(ctx, command{}, "pg_lsclusters", "-h")
	if err != nil {
		return fmt.Errorf("list the database clusters: %w", err)
	}
	port, _ := findCluster(list)
	_, err = Tracker(ctx, dsn("", "127.0.0.1", port, "disable"))
	return err
}

// trackerLimit leaves the rest of the connections to Paperboat: 20 for the tracker, five for a script pbh runs in it.
const trackerLimit = " CONNECTION LIMIT 25"

func trackerDSN(u url.URL, password string) string {
	u.User, u.Path = url.UserPassword(trackerDB, password), "/"+trackerDB
	return u.String()
}

// InstallFor is Install for "the database alone on this machine": it also listens on listen, with TLS only, for the
// server machines in from and nobody else. The returned connection string checks the certificate (sslmode=verify-full)
// against ca; the server machine stores ca and adds sslrootcert=<that file>. name, when given, is a DNS name of this
// machine that the certificate also holds and the string uses.
func InstallFor(ctx context.Context, out io.Writer, listen netip.Addr, name string, from []netip.Addr) (connection string, ca []byte, err error) {
	if !listen.IsValid() || listen.IsUnspecified() || listen.IsMulticast() || listen.Zone() != "" {
		return "", nil, errors.New("the database needs one address of this machine to listen on")
	}
	if name != "" && !hostName.MatchString(name) {
		return "", nil, errors.New("the database's name is not a host name")
	}
	for _, a := range from {
		if !a.IsValid() || a.IsUnspecified() || a.Zone() != "" {
			return "", nil, errors.New("a server machine's address is not valid")
		}
	}
	password, port, err := install(ctx, out, access{listen: listen, reach: listen, name: name, from: from, alone: true})
	if err != nil {
		return "", nil, err
	}
	ca, err = os.ReadFile(filepath.Join(etcDir, "paperboat-tls", "ca.crt"))
	if err != nil {
		return "", nil, err
	}
	host := name
	if host == "" {
		host = listen.String()
	}
	return dsn(password, host, port, "verify-full"), ca, nil
}

func dsn(password, host string, port int, sslmode string) string {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(dbName, password), Host: net.JoinHostPort(host, strconv.Itoa(port)),
		Path: "/" + dbName, RawQuery: "sslmode=" + sslmode}
	return u.String()
}

// access is who reaches the database beside this machine, none without listen.
type access struct {
	listen netip.Addr // this machine's address PostgreSQL also listens on
	reach  netip.Addr // where the others find it, in the certificate: listen, or the public address in front of it
	name   string     // a DNS name in the certificate too
	from   []netip.Addr
	alone  bool // the server is among them: this machine has only the database. Otherwise they get into the error tracker's alone
}

// Guest is the machine of an error tracker that does not run beside the server; see access.
type Guest struct{ Listen, Reach, From netip.Addr }

// InstallWithGuest is Install, and lets the error tracker on the machine g.From into its own database, with TLS only. It also returns the
// connection string for there, which checks the certificate against ca.
func InstallWithGuest(ctx context.Context, out io.Writer, g Guest) (connection, tracker string, ca []byte, err error) {
	for _, a := range []netip.Addr{g.Listen, g.Reach, g.From} {
		if !a.IsValid() || a.IsUnspecified() || a.IsMulticast() || a.IsLoopback() || a.Zone() != "" {
			return "", "", nil, errors.New("the database cannot be opened for the error tracker's machine: an address is not valid")
		}
	}
	password, port, err := install(ctx, out, access{listen: g.Listen, reach: g.Reach, from: []netip.Addr{g.From}})
	if err != nil {
		return "", "", nil, err
	}
	if ca, err = os.ReadFile(filepath.Join(etcDir, "paperboat-tls", "ca.crt")); err != nil {
		return "", "", nil, err
	}
	tracker, err = Tracker(ctx, dsn("", g.Reach.String(), port, "verify-full"))
	return dsn(password, "127.0.0.1", port, "disable"), tracker, ca, err
}

// CheckReach installs psql and signs in to connection.
func CheckReach(ctx context.Context, connection string) error {
	if err := ensurePackages(ctx, nil, "postgresql-client-"+pgVersion); err != nil {
		return err
	}
	_, err := Query(ctx, connection, "select 1;")
	return err
}

func install(ctx context.Context, out io.Writer, a access) (string, int, error) {
	if os.Geteuid() != 0 {
		return "", 0, errors.New("installing the database needs root")
	}
	if err := ensurePackages(ctx, out, "postgresql-"+pgVersion, "pgbackrest"); err != nil {
		return "", 0, err
	}
	port, err := ensureCluster(ctx, out)
	if err != nil {
		return "", 0, err
	}
	before, err := readFiles(clusterFiles...)
	if err != nil {
		return "", 0, err
	}
	changed, err := configureCluster(a)
	if err != nil {
		return "", 0, fmt.Errorf("configure the database: %w", err)
	}
	if err := setPriority(ctx); err != nil {
		return "", 0, fmt.Errorf("give the database its share of the machine: %w", err)
	}
	action := "start"
	if changed {
		action = "restart"
	}
	if _, err := run(ctx, command{}, "pg_ctlcluster", pgVersion, pgCluster, action); err != nil && (changed || !Running(ctx)) {
		if before[clusterFiles[0]] != nil && before[clusterFiles[1]] != nil { // it ran with what was there before
			back := restoreFiles(before)
			if !Running(ctx) {
				back = errors.Join(back, Restart(ctx))
			}
			if back != nil {
				err = errors.Join(err, fmt.Errorf("go back to the settings from before: %w", back))
			}
		}
		return "", 0, fmt.Errorf("start the database (see %s): %w", LogFile, err)
	}
	if changed {
		Restarted(ctx)
	}
	password, err := ensureRole(ctx, port, dbName)
	if err != nil {
		return "", 0, fmt.Errorf("make the database and its user: %w", err)
	}
	return password, port, nil
}

// clusterFiles are what configureCluster writes; the certificate is there only when others reach the database.
var clusterFiles = []string{filepath.Join(etcDir, "conf.d", "paperboat.conf"), filepath.Join(etcDir, "pg_hba.conf"),
	filepath.Join(etcDir, "paperboat-tls", "server.crt"), filepath.Join(etcDir, "paperboat-tls", "server.key")}

func readFiles(paths ...string) (map[string][]byte, error) {
	files := map[string][]byte{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files[path] = data
	}
	return files, nil
}

// restoreFiles writes them back in place, so owner and mode stay.
func restoreFiles(files map[string][]byte) error {
	var errs []error
	for path, data := range files {
		errs = append(errs, os.WriteFile(path, data, 0o600))
	}
	return errors.Join(errs...)
}

// priorityDrop gives the database processor and disk before the tunnels and pages on the same machine (100 is everybody's share).
const priorityDrop = "/etc/systemd/system/postgresql@" + pgVersion + "-" + pgCluster + ".service.d/paperboat.conf"

func setPriority(ctx context.Context) error {
	const content = "# Written by pbh.\n[Service]\nCPUWeight=400\nIOWeight=400\n"
	if now, err := os.ReadFile(priorityDrop); err == nil && string(now) == content {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(priorityDrop), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(priorityDrop, []byte(content), 0o644); err != nil {
		return err
	}
	_, err := run(ctx, command{}, "systemctl", "daemon-reload")
	return err
}

// clusterPort is the port of our cluster, 0 when there is none.
func clusterPort() (int, error) {
	out, err := run(context.Background(), command{}, "pg_lsclusters", "-h")
	if err != nil {
		return 0, fmt.Errorf("list the database clusters: %w", err)
	}
	port, _ := findCluster(out)
	return port, nil
}

// findCluster reads pg_lsclusters -h: our cluster's port (0: none) and the ports every cluster holds, running or not.
func findCluster(list string) (ours int, taken []int) {
	for _, line := range strings.Split(list, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		port, err := strconv.Atoi(f[2])
		if err != nil {
			continue
		}
		taken = append(taken, port)
		if f[0] == pgVersion && f[1] == pgCluster {
			ours = port
		}
	}
	return ours, taken
}

func ensureCluster(ctx context.Context, out io.Writer) (int, error) {
	list, err := run(ctx, command{}, "pg_lsclusters", "-h")
	if err != nil {
		return 0, fmt.Errorf("list the database clusters: %w", err)
	}
	ours, taken := findCluster(list)
	if ours != 0 {
		return ours, nil
	}
	port := 5432
	for ; port < 5500; port++ {
		if slices.Contains(taken, port) {
			continue
		}
		if l, err := net.Listen("tcp", ":"+strconv.Itoa(port)); err == nil {
			l.Close()
			break
		}
	}
	steps.Say(out, "Creating the database")
	// The BUILT-IN locale provider: text order and case must not depend on the C library of this operating system. A
	// restore may land on another distribution, where libc collations sort differently and silently break indexes.
	_, err = run(ctx, command{}, "pg_createcluster", "--port", strconv.Itoa(port), "--locale", "C.UTF-8", "--encoding", "UTF8",
		pgVersion, pgCluster, "--", "--data-checksums", "--locale-provider=builtin", "--builtin-locale=C.UTF-8")
	if err != nil {
		return 0, fmt.Errorf("create the database: %w", err)
	}
	return port, nil
}

// memorySettings sizes the few values that matter for a machine that runs more than the database; alone gets twice as
// much. The server's pools fit PostgreSQL's default of 100 connections (server/internal/db).
func memorySettings(total uint64, alone bool) string {
	mb := total >> 20
	shared := min(max(mb/8, 128), 2048)
	if alone {
		shared = min(max(mb/4, 128), 8192)
	}
	return fmt.Sprintf("shared_buffers = %dMB\neffective_cache_size = %dMB\nmaintenance_work_mem = %dMB\n",
		shared, max(mb/2, 256), min(max(mb/32, 64), 512))
}

func machineMemory() (uint64, error) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "MemTotal:" {
			kb, err := strconv.ParseUint(f[1], 10, 64)
			return kb << 10, err
		}
	}
	return 0, errors.New("/proc/meminfo does not say how much memory there is")
}

// pgHBA is who may connect: this machine, and over TLS the server machines in from.
func pgHBA(from []netip.Addr, databases ...string) string {
	var out strings.Builder
	out.WriteString("# Written by pbh.\nlocal all all peer\nhost all all 127.0.0.1/32 scram-sha-256\nhost all all ::1/128 scram-sha-256\n")
	for _, a := range from {
		a = a.Unmap()
		for _, name := range databases {
			fmt.Fprintf(&out, "hostssl %s %s %s scram-sha-256\n", name, name, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return out.String()
}

// trackerLocks is what the error tracker's partitioned tables need (glitchtip.com/documentation/install#postgresql-tuning). Always set,
// also without a tracker: it takes a restart, and adding the tracker later must not cost one.
const trackerLocks = "max_locks_per_transaction = 512\n"

// databaseConnections: four servers during an update take up to 116 (server/internal/db RolloutInstances), the tracker 25, and the
// backups, pbh and PostgreSQL's own reserve a few.
const databaseConnections = "max_connections = 155\n"

// configureCluster writes what belongs to this machine into /etc, never with ALTER SYSTEM: that would be in the data
// folder, travel with a backup and stop PostgreSQL on a smaller machine.
func configureCluster(a access) (bool, error) {
	listen := a.listen
	_, gid, err := postgresIDs()
	if err != nil {
		return false, err
	}
	memory, err := machineMemory()
	if err != nil {
		return false, err
	}
	addresses, tlsLines, tlsChanged := "127.0.0.1", "", false
	if listen.IsValid() {
		if !listen.IsLoopback() {
			addresses += "," + listen.String()
		}
		dir := filepath.Join(etcDir, "paperboat-tls")
		if tlsChanged, err = ensureCertificates(dir, a.reach, a.name); err != nil {
			return false, fmt.Errorf("make the certificate: %w", err)
		}
		tlsLines = fmt.Sprintf("ssl = on\nssl_cert_file = '%s/server.crt'\nssl_key_file = '%s/server.key'\n", dir, dir)
	}
	conf := "# Written by pbh.\nlisten_addresses = '" + addresses + "'\npassword_encryption = 'scram-sha-256'\n" +
		"wal_compression = zstd\ncheckpoint_timeout = '15min'\n" + databaseConnections + trackerLocks + memorySettings(memory, a.alone) + tlsLines
	confChanged, err := writeFile(filepath.Join(etcDir, "conf.d", "paperboat.conf"), []byte(conf), 0o644, 0, 0)
	if err != nil {
		return false, err
	}
	databases := []string{trackerDB}
	if a.alone {
		databases = []string{dbName, trackerDB}
	}
	hbaChanged, err := writeFile(filepath.Join(etcDir, "pg_hba.conf"), []byte(pgHBA(a.from, databases...)), 0o640, 0, gid)
	return confChanged || hbaChanged || tlsChanged, err
}

// ensureCertificates keeps a certificate authority of this machine and a server certificate for listen, the address others use, and name under
// dir. The authority stays when the address changes, so the server machines keep trusting what they have.
func ensureCertificates(dir string, listen netip.Addr, name string) (bool, error) {
	uid, gid, err := postgresIDs()
	if err != nil {
		return false, err
	}
	if err := ensureDir(dir, 0o750, 0, gid); err != nil {
		return false, err
	}
	caCert, caKey, err := readPair(filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key"))
	newCA := err != nil
	if newCA && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if newCA {
		template := &x509.Certificate{Subject: pkix.Name{CommonName: "Paperboat database"}, IsCA: true, BasicConstraintsValid: true,
			KeyUsage: x509.KeyUsageCertSign, MaxPathLenZero: true}
		if caCert, caKey, err = makeCertificate(dir, "ca", template, nil, nil, 20, 0, 0); err != nil {
			return false, err
		}
	}
	names, addresses := []string(nil), []net.IP{net.IP(listen.AsSlice())}
	if name != "" {
		names = []string{name}
	}
	leaf, _, err := readPair(filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key"))
	if err == nil && !newCA && leaf.CheckSignatureFrom(caCert) == nil && time.Until(leaf.NotAfter) > 365*24*time.Hour &&
		slices.Equal(leaf.DNSNames, names) && slices.EqualFunc(leaf.IPAddresses, addresses, net.IP.Equal) {
		return false, nil
	}
	template := &x509.Certificate{Subject: pkix.Name{CommonName: "Paperboat database server"}, DNSNames: names, IPAddresses: addresses,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	_, _, err = makeCertificate(dir, "server", template, caCert, caKey, 10, uid, gid)
	return true, err
}

func makeCertificate(dir, name string, template, parent *x509.Certificate, signer *ecdsa.PrivateKey, years, uid, gid int) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	template.SerialNumber, template.NotBefore, template.NotAfter = serial, time.Now().Add(-time.Hour), time.Now().AddDate(years, 0, 0)
	if parent == nil {
		parent, signer = template, key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, signer)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	if _, err := writeFile(filepath.Join(dir, name+".key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600, uid, gid); err != nil {
		return nil, nil, err
	}
	if _, err := writeFile(filepath.Join(dir, name+".crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644, uid, gid); err != nil {
		return nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	return cert, key, err
}

func readPair(certPath, keyPath string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, nil, err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, nil, err
	}
	certBlock, _ := pem.Decode(certPEM)
	keyBlock, _ := pem.Decode(keyPEM)
	if certBlock == nil || keyBlock == nil {
		return nil, nil, errors.New(certPath + " or its key is damaged")
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, errors.New(keyPath + " is not the key pbh made")
	}
	return cert, key, nil
}

// psql runs sql, given on stdin, as the database's superuser on our cluster.
func psql(ctx context.Context, port int, database, sql string) (string, error) {
	return psqlAt(ctx, "/var/run/postgresql", port, database, sql)
}

// psqlAt is psql for the server with its socket in the folder socket.
func psqlAt(ctx context.Context, socket string, port int, database, sql string) (string, error) {
	bounded, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	out, err := run(bounded, command{user: "postgres", stdin: sql}, pgBin+"/psql", "-X", "-Atq", "-v", "ON_ERROR_STOP=1",
		"-h", socket, "-p", strconv.Itoa(port), "-d", database)
	return strings.TrimSpace(out), err
}

// Running is whether the database pbh runs here is up.
func Running(ctx context.Context) bool {
	_, err := run(ctx, command{}, "pg_ctlcluster", pgVersion, pgCluster, "status")
	return err == nil
}

func passwordFile(name string) string { return etcDir + "/" + name + "-password" }

// ensureRole makes the role name and its database of the same name once, closed to every other role. The password is kept
// owner-only beside the cluster's config and set again only when it does not log in (after a restore the role has the one of the machine that made the backup).
func ensureRole(ctx context.Context, port int, name string) (string, error) {
	path := passwordFile(name)
	data, err := os.ReadFile(path)
	password := strings.TrimSpace(string(data))
	if errors.Is(err, os.ErrNotExist) {
		random := make([]byte, 24)
		if _, err := rand.Read(random); err != nil {
			return "", err
		}
		password = hex.EncodeToString(random)
		_, err = writeFile(path, []byte(password+"\n"), 0o600, 0, 0)
	}
	if err != nil {
		return "", err
	}
	if _, err := hex.DecodeString(password); err != nil || len(password) != 48 {
		return "", errors.New(path + " is damaged; delete it and run this again")
	}
	role, err := psql(ctx, port, "postgres", "select count(*) from pg_roles where rolname = '"+name+"';")
	if err != nil {
		return "", err
	}
	verb := ""
	if role == "0" {
		verb = "CREATE"
	} else if !logsIn(ctx, port, name, password) {
		verb = "ALTER"
	}
	if verb != "" {
		// The statement holds the password: it must not reach the server's log when it fails.
		if _, err := psql(ctx, port, "postgres", "SET log_min_error_statement = panic; SET log_statement = none;\n"+
			verb+" ROLE "+name+" LOGIN PASSWORD '"+password+"';"); err != nil {
			return "", errors.New("could not set the database user's password")
		}
	}
	database, err := psql(ctx, port, "postgres", "select count(*) from pg_database where datname = '"+name+"';")
	if err != nil {
		return "", err
	}
	if database == "0" {
		if _, err := psql(ctx, port, "postgres", "CREATE DATABASE "+name+" OWNER "+name+";"); err != nil {
			return "", err
		}
	}
	// PostgreSQL lets every role into a new database.
	if _, err := psql(ctx, port, "postgres", "REVOKE ALL ON DATABASE "+name+" FROM PUBLIC;"); err != nil {
		return "", err
	}
	return password, nil
}

func logsIn(ctx context.Context, port int, name, password string) bool {
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := run(bounded, command{env: []string{"PGPASSWORD=" + password}}, pgBin+"/psql", "-X", "-Atq", "-w",
		"-h", "127.0.0.1", "-p", strconv.Itoa(port), "-U", name, "-d", "postgres", "-c", "select 1")
	return err == nil
}

// existingDatabase is a connection string the owner gave as psql's environment and passfile line, so that no part of it is on a
// command line.
type existingDatabase struct {
	env  []string
	pass string
}

// parseExisting accepts only what a connection needs, each setting once: psql and the server's driver could disagree about which of two
// they use. How the connection is protected is the owner's choice: sslmode goes to psql as given, and without one psql and the driver both
// encrypt only when the database offers it ("prefer").
func parseExisting(connection string) (existingDatabase, error) {
	const form = "give the database as postgres://user:password@host:port/database"
	u, parseErr := url.Parse(connection)
	if parseErr != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.User == nil || u.Opaque != "" {
		// The parse error would repeat the string, password and all.
		return existingDatabase{}, errors.New(form)
	}
	password, _ := u.User.Password()
	values := map[string]string{"PGHOST": u.Hostname(), "PGPORT": u.Port(), "PGUSER": u.User.Username(), "PGDATABASE": strings.TrimPrefix(u.Path, "/")}
	params := map[string]string{"host": "PGHOST", "port": "PGPORT", "user": "PGUSER", "dbname": "PGDATABASE", "sslmode": "PGSSLMODE",
		"sslrootcert": "PGSSLROOTCERT", "sslcert": "PGSSLCERT", "sslkey": "PGSSLKEY", "channel_binding": "PGCHANNELBINDING",
		"connect_timeout": "PGCONNECT_TIMEOUT", "target_session_attrs": "PGTARGETSESSIONATTRS", "application_name": "PGAPPNAME"}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return existingDatabase{}, errors.New(form)
	}
	for name, all := range query {
		if name != "password" && params[name] == "" {
			return existingDatabase{}, fmt.Errorf("the connection string has a setting that is not supported: %s", name)
		}
		if len(all) != 1 || name == "password" && password != "" || values[params[name]] != "" {
			return existingDatabase{}, fmt.Errorf("the connection string gives %s twice", name)
		}
		if name == "password" {
			password = all[0]
		} else {
			values[params[name]] = all[0]
		}
	}
	for _, v := range append([]string{password}, mapValues(values)...) {
		if strings.ContainsAny(v, "\r\n\x00") {
			return existingDatabase{}, errors.New("the connection string has a line break in it")
		}
	}
	if values["PGHOST"] == "" || values["PGUSER"] == "" || values["PGDATABASE"] == "" {
		return existingDatabase{}, errors.New(form)
	}
	address, ipErr := netip.ParseAddr(values["PGHOST"])
	if ipErr != nil && !hostName.MatchString(values["PGHOST"]) || address.Zone() != "" {
		return existingDatabase{}, errors.New("the database's host must be one name or address")
	}
	// psql has to trust whom the server's driver trusts, and would otherwise look for a file in root's home.
	const nobody = "/nonexistent"
	switch root := values["PGSSLROOTCERT"]; values["PGSSLMODE"] {
	case "verify-full":
		values["PGSSLROOTCERT"] = cmp.Or(root, "system")
	case "verify-ca": // psql refuses "system" with it
		values["PGSSLROOTCERT"] = cmp.Or(root, "/etc/ssl/certs/ca-certificates.crt")
	case "require":
		values["PGSSLROOTCERT"] = cmp.Or(root, nobody)
	default: // psql would check the certificate against a file, the driver does not; "system" means verify-full to both
		if root != "system" {
			values["PGSSLROOTCERT"] = nobody
		}
	}
	if values["PGCONNECT_TIMEOUT"] == "" {
		values["PGCONNECT_TIMEOUT"] = "15"
	}
	var env []string
	for name, v := range values {
		if v != "" {
			env = append(env, name+"="+v)
		}
	}
	slices.Sort(env)
	escape := strings.NewReplacer(`\`, `\\`, `:`, `\:`)
	return existingDatabase{env: env, pass: "*:*:*:*:" + escape.Replace(password) + "\n"}, nil
}

func mapValues(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// Tables of extensions do not count: some providers put their own views into a new database.
const existingQuery = `select current_setting('server_version_num')::int,
 case when to_regnamespace('paperboat') is null then has_database_privilege(current_database(), 'CREATE')
      else has_schema_privilege('paperboat', 'CREATE') end,
 to_regclass('paperboat.goose_db_version') is not null,
 (select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
   where n.nspname !~ '^pg_' and n.nspname <> 'information_schema'
   and not exists (select 1 from pg_depend d where d.objid = c.oid and d.deptype = 'e'));`

// CheckExisting checks a database the owner brings: reachable, PostgreSQL 17 or newer, tables may be made in it, and it
// is empty or already a Paperboat.
func CheckExisting(ctx context.Context, connection string) error {
	given, err := parseExisting(connection)
	if err != nil {
		return err
	}
	if err := ensurePackages(ctx, nil, "postgresql-client-"+pgVersion); err != nil {
		return err
	}
	out, err := existing(ctx, given, existingQuery)
	if err != nil {
		return err
	}
	return judgeExisting(out)
}

// Query runs sql, one statement or several, in the database connection names, as its user.
func Query(ctx context.Context, connection, sql string) (string, error) {
	given, err := parseExisting(connection)
	if err != nil {
		return "", err
	}
	return existing(ctx, given, sql)
}

func existing(ctx context.Context, given existingDatabase, sql string) (string, error) {
	dir, err := os.MkdirTemp("", "paperboat-psql-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	passfile := filepath.Join(dir, "pass")
	if err := os.WriteFile(passfile, []byte(given.pass), 0o600); err != nil {
		return "", err
	}
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return run(bounded, command{stdin: sql, env: append(given.env, "PGPASSFILE="+passfile)},
		pgBin+"/psql", "-X", "-Atq", "-w", "-v", "ON_ERROR_STOP=1", "-F", " ")
}

// TrackerElsewhere makes the error tracker's database on the server of the database the owner brought, as the user of connection, and
// returns its connection string. When that user may not, the error says what the owner has to make.
func TrackerElsewhere(ctx context.Context, connection, password string) (string, error) {
	u, err := url.Parse(connection)
	if err != nil {
		return "", errors.New("the database's address is not a connection string")
	}
	own := trackerDSN(*u, password)
	if _, err := Query(ctx, own, "select 1;"); err == nil {
		return own, nil
	}
	may, err := Query(ctx, connection, "select rolsuper or (rolcreaterole and rolcreatedb) from pg_roles where rolname = current_user;")
	if err != nil {
		return "", err
	}
	manual := fmt.Errorf("the user %s may not make it. Run there: CREATE ROLE %s LOGIN PASSWORD '<a password>'; CREATE DATABASE %s OWNER %s; and put its connection string into PAPERBOAT_ERROR_TRACKER_DATABASE_DSN",
		u.User.Username(), trackerDB, trackerDB, trackerDB)
	if strings.TrimSpace(may) != "t" {
		return "", manual
	}
	revoke := "revoke " + trackerDB + " from current_user;" // it is only needed to make the database: the server's user reads nothing of the tracker
	// Each on its own: CREATE DATABASE runs in no transaction. What failed may quote the password, so it is not repeated.
	for _, sql := range []string{
		"do $$ begin if not exists (select from pg_roles where rolname = '" + trackerDB + "') then create role " + trackerDB + "; end if; end $$;",
		"alter role " + trackerDB + " login password '" + password + "'" + trackerLimit + ";",
		"grant " + trackerDB + " to current_user;",
		"select 'create database " + trackerDB + " owner " + trackerDB + "' where not exists (select from pg_database where datname = '" + trackerDB + "')\\gexec\n",
		"revoke all on database " + trackerDB + " from public;",
		revoke,
	} {
		if _, err := Query(ctx, connection, sql); err != nil {
			_, _ = Query(context.WithoutCancel(ctx), connection, revoke) // no error when it never had it; the owner is told what to make
			return "", manual
		}
	}
	if _, err := Query(ctx, own, "select 1;"); err != nil {
		return "", errors.New("the database " + trackerDB + " was made, but its user cannot sign in from this machine; let it in on your database server (pg_hba.conf)")
	}
	return own, nil
}

func judgeExisting(out string) error {
	f := strings.Fields(out)
	if len(f) != 4 {
		return errors.New("the database gave an unexpected answer")
	}
	version, err := strconv.Atoi(f[0])
	if err != nil {
		return errors.New("the database gave an unexpected answer")
	}
	switch {
	case version < 170000:
		return fmt.Errorf("the database is PostgreSQL %d; Paperboat needs 17 or newer", version/10000)
	case f[1] != "t":
		return errors.New("this user may not make tables in the database: give it CREATE on the database")
	case f[2] != "t" && f[3] != "0":
		return errors.New("the database is not empty and is not a Paperboat: give an empty one")
	}
	return nil
}

// Installed reports whether pbh made a database on this machine.
func Installed() bool { return exists(etcDir) }

// Uninstall removes what pbh made for the database. keepData stops the database and its schedule and keeps the data and
// the backup configuration; otherwise the cluster goes too. Backups at their places and installed packages stay.
func Uninstall(ctx context.Context, keepData bool) error {
	// Until a restore is accepted or undone, what it moved aside can be the only copy of the live data.
	if err := refuseUnfinishedRestore(dataDir); err != nil {
		return err
	}
	if err := removeFiles(cronFile); err != nil {
		return err
	}
	list, err := run(ctx, command{}, "pg_lsclusters", "-h")
	if err != nil {
		// Without the tool there is no cluster of ours.
		if !exists(etcDir) {
			return nil
		}
		return fmt.Errorf("list the database clusters: %w", err)
	}
	port, _ := findCluster(list)
	if keepData {
		if port != 0 && Running(ctx) {
			if _, err := run(ctx, command{}, "pg_ctlcluster", pgVersion, pgCluster, "stop"); err != nil {
				return fmt.Errorf("stop the database: %w", err)
			}
		}
		return nil
	}
	if port == 0 {
		return nil // nothing of ours, so the rest is not ours either
	}
	if _, err := run(ctx, command{}, "pg_dropcluster", "--stop", pgVersion, pgCluster); err != nil {
		return fmt.Errorf("delete the database: %w", err)
	}
	if err := removeReplaced(dataDir); err != nil {
		return err
	}
	for _, dir := range []string{etcDir, stateDir, "/var/spool/pgbackrest"} {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	ours := []string{clusterDrop}
	// pgBackRest's configuration is ours only while it serves no other database.
	if refuseForeignConfig(pgbrConf) == nil {
		keys, err := filepath.Glob(pgbackrestDir + "/sftp-*")
		if err != nil {
			return err
		}
		google, err := filepath.Glob(pgbackrestDir + "/gcs-*")
		if err != nil {
			return err
		}
		ours = append(append(append(ours, pgbrConf), keys...), google...)
	}
	if err := removeFiles(append(ours, priorityDrop)...); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(priorityDrop)) // stays when the owner has a file of their own in it
	_, err = run(ctx, command{}, "systemctl", "daemon-reload")
	return err
}

// dataDir is where Debian puts our cluster's data.
const dataDir = "/var/lib/postgresql/" + pgVersion + "/" + pgCluster

func refuseUnfinishedRestore(data string) error {
	if _, err := os.Lstat(data + ".before-restore"); err == nil {
		return ErrRestoreUnfinished
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("look for an unfinished restore: %w", err)
	}
	return nil
}

// removeReplaced deletes what restores left beside the data.
func removeReplaced(data string) error {
	replaced, err := filepath.Glob(data + ".replaced-*")
	if err != nil {
		return err
	}
	for _, dir := range append(replaced, data+".given-up", data+".accepting") {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}

func removeFiles(paths ...string) error {
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
