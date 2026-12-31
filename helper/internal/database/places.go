package database

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// Backups is where and when the database is backed up, as ParseBackups read it from the settings.
type Backups struct {
	installation.BackupPlan         // what the admin panel says (planned); no schedule means backups are off
	Places                  []Place // one or two
}

// Place is one destination; Fields are its settings by name without the prefix (BUCKET, HOST_KEY, ...).
type Place struct {
	Type   string            `json:"type"`
	Fields map[string]string `json:"fields"`
}

// PlaceField is one setting of a place, for the parser and for the questions setup asks. Its name in the settings file is
// installation.BackupToPrefix or BackupAlsoPrefix followed by Name.
type PlaceField struct {
	Type      string // "" for every type
	Name      string
	Needed    bool
	Secret    bool
	Multiline bool   // given with NAME_FILE; goes into a file of its own, never into a config line
	Help      string // its name in a question
	Hint      string // the line below it
}

// NoPlace is the TYPE of somebody who wants no backups.
const NoPlace = "none"

// PlaceTypes are the other values of TYPE.
var PlaceTypes = []string{"s3", "azure", "gcs", "sftp", "disk"}

// PlaceFields are all settings of a place.
var PlaceFields = []PlaceField{
	{Name: "TYPE", Needed: true, Help: "Kind of place: s3, azure, gcs, sftp or disk."},
	{Name: "PATH", Help: "Which subfolder should the backups go into?", Hint: "Optional. Without one it is /paperboat."},
	{Type: "s3", Name: "ENDPOINT", Needed: true, Help: "What is the S3 address?", Hint: "For example s3.eu-central-1.example.com."},
	{Type: "s3", Name: "REGION", Needed: true, Help: "Which region is the bucket in?"},
	{Type: "s3", Name: "BUCKET", Needed: true, Help: "What is the bucket called?"},
	{Type: "s3", Name: "ACCESS_KEY", Needed: true, Secret: true, Help: "What is the access key ID?"},
	{Type: "s3", Name: "SECRET_KEY", Needed: true, Secret: true, Help: "What is the secret access key?"},
	{Type: "s3", Name: "PATH_STYLE", Help: "Bucket name in the path"},
	{Type: "azure", Name: "ACCOUNT", Needed: true, Help: "What is the storage account called?"},
	{Type: "azure", Name: "CONTAINER", Needed: true, Help: "What is the container called?"},
	{Type: "azure", Name: "KEY", Needed: true, Secret: true, Help: "What is the access key?"},
	{Type: "azure", Name: "ENDPOINT", Help: "What is the blob endpoint?", Hint: "Optional. Only for another Azure cloud."},
	{Type: "gcs", Name: "BUCKET", Needed: true, Help: "What is the bucket called?"},
	{Type: "gcs", Name: "KEY", Needed: true, Secret: true, Multiline: true, Help: "Where is the service account's JSON key?"},
	{Type: "sftp", Name: "HOST", Needed: true, Help: "What is the SFTP server's address?"},
	{Type: "sftp", Name: "PORT", Help: "Which port does it use?", Hint: "Optional. Without one it is 22."},
	{Type: "sftp", Name: "USER", Needed: true, Help: "What is the username?"},
	{Type: "sftp", Name: "PRIVATE_KEY", Needed: true, Secret: true, Multiline: true, Help: "Where is the private SSH key?", Hint: "It must have no passphrase."},
	{Type: "sftp", Name: "HOST_KEY", Needed: true, Help: "The server's public host key, as type and key."},
	{Type: "disk", Name: "DIR", Needed: true, Help: "Which folder should the backups go into?"},
}

var placePrefixes = []string{installation.BackupToPrefix, installation.BackupAlsoPrefix}

// KnownBackupSetting reports whether name (with its prefix) is a setting ParseBackups reads, so that a typo is refused.
func KnownBackupSetting(name string) bool {
	for _, prefix := range placePrefixes {
		if field, ok := strings.CutPrefix(name, prefix); ok && slices.ContainsFunc(PlaceFields, func(f PlaceField) bool { return f.Name == field }) {
			return true
		}
	}
	return false
}

// ParseBackups reads where the backups go. With a place they are on, by the plan everybody starts with. get answers a setting's
// value, "" when it is not set, with NAME_FILE resolved.
func ParseBackups(get func(name string) (string, error)) (Backups, error) {
	var b Backups
	for _, prefix := range placePrefixes {
		place, ok, err := parsePlace(get, prefix)
		if err != nil {
			return b, err
		}
		if ok {
			b.Places = append(b.Places, place)
		}
	}
	if len(b.Places) == 2 && b.Places[0].identity() == b.Places[1].identity() {
		return b, errors.New("the second backup place is the same as the first")
	}
	// The second place alone would silently become the first.
	if len(b.Places) == 1 {
		if kind, err := get(installation.BackupToPrefix + "TYPE"); err != nil || kind == "" || kind == NoPlace {
			return b, fmt.Errorf("%sTYPE is set but %sTYPE is not", installation.BackupAlsoPrefix, installation.BackupToPrefix)
		}
	}
	if len(b.Places) > 0 {
		b.BackupPlan = installation.DefaultBackupPlan
	}
	return b, nil
}

// readValues reads the fields of one type under prefix and refuses the ones that belong to another type.
func readValues(get func(string) (string, error), prefix, kind string, fields []PlaceField) (map[string]string, error) {
	values := map[string]string{}
	for _, f := range fields {
		if f.Type != "" && f.Type != kind {
			continue
		}
		v, err := get(prefix + f.Name)
		if err != nil {
			return nil, err
		}
		if f.Multiline {
			v = strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n"))
		}
		if v == "" {
			if f.Needed {
				return nil, fmt.Errorf("%s%s is missing", prefix, f.Name)
			}
			continue
		}
		// This is the injection border: a value goes into a config file, one line each.
		if strings.ContainsFunc(v, func(r rune) bool { return unicode.IsControl(r) && !(f.Multiline && (r == '\n' || r == '\t')) }) {
			return nil, fmt.Errorf("%s%s has a line break or control character", prefix, f.Name)
		}
		if len(v) > 16<<10 || v != strings.TrimSpace(v) {
			return nil, fmt.Errorf("%s%s is too long or starts or ends with a space", prefix, f.Name)
		}
		values[f.Name] = v
	}
	for _, f := range fields {
		if f.Type == "" || f.Type == kind || slices.ContainsFunc(fields, func(o PlaceField) bool { return o.Name == f.Name && (o.Type == kind || o.Type == "") }) {
			continue
		}
		if v, err := get(prefix + f.Name); err != nil {
			return nil, err
		} else if v != "" {
			return nil, fmt.Errorf("%s%s does not belong to %s=%s", prefix, f.Name, prefix+"TYPE", kind)
		}
	}
	return values, nil
}

var (
	hostName     = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252})$`)
	bucketName   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,62}$`)
	regionName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	accountName  = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	userName     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._@-]{0,63}$`)
	safeFolder   = regexp.MustCompile(`^(/[A-Za-z0-9._@-]+)+$`)
	hostKeyTypes = []string{"ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521", "ssh-ed25519", "ssh-rsa"}
)

func parsePlace(get func(string) (string, error), prefix string) (Place, bool, error) {
	kind, err := get(prefix + "TYPE")
	if err != nil {
		return Place{}, false, err
	}
	if kind == "" || kind == NoPlace {
		for _, f := range PlaceFields {
			if f.Name == "TYPE" {
				continue
			}
			if v, err := get(prefix + f.Name); err != nil {
				return Place{}, false, err
			} else if v != "" {
				return Place{}, false, fmt.Errorf("%s%s is set but %sTYPE names no place", prefix, f.Name, prefix)
			}
		}
		return Place{}, false, nil
	}
	if !slices.Contains(PlaceTypes, kind) {
		return Place{}, false, fmt.Errorf("%sTYPE must be %s or one of %s", prefix, NoPlace, strings.Join(PlaceTypes, ", "))
	}
	values, err := readValues(get, prefix, kind, PlaceFields)
	if err != nil {
		return Place{}, false, err
	}
	bad := func(field, need string) (Place, bool, error) {
		return Place{}, false, fmt.Errorf("%s%s %s", prefix, field, need)
	}
	if p, ok := values["PATH"]; ok && !validFolder(p) {
		return bad("PATH", "must be a folder such as /paperboat, without . or .. parts")
	}
	switch kind {
	case "s3":
		host, ok := endpointHost(values["ENDPOINT"])
		if !ok {
			return bad("ENDPOINT", "must be host or host:port, with https:// or nothing before it")
		}
		values["ENDPOINT"] = host
		if !bucketName.MatchString(values["BUCKET"]) {
			return bad("BUCKET", "is not a bucket name")
		}
		if !regionName.MatchString(values["REGION"]) {
			return bad("REGION", "is not a region name")
		}
		if s := values["PATH_STYLE"]; s != "" && s != "true" && s != "false" {
			return bad("PATH_STYLE", "must be true or false")
		}
	case "azure":
		if !accountName.MatchString(values["ACCOUNT"]) {
			return bad("ACCOUNT", "is not a storage account name")
		}
		if !bucketName.MatchString(values["CONTAINER"]) {
			return bad("CONTAINER", "is not a container name")
		}
		if _, err := base64.StdEncoding.DecodeString(values["KEY"]); err != nil {
			return bad("KEY", "is not an account access key")
		}
		if e := values["ENDPOINT"]; e != "" {
			host, ok := endpointHost(e)
			if !ok {
				return bad("ENDPOINT", "must be host or host:port")
			}
			values["ENDPOINT"] = host
		}
	case "gcs":
		if !bucketName.MatchString(values["BUCKET"]) {
			return bad("BUCKET", "is not a bucket name")
		}
		var account struct {
			Type, PrivateKey, ClientEmail string
		}
		var raw map[string]any
		if json.Unmarshal([]byte(values["KEY"]), &raw) == nil {
			account.Type, _ = raw["type"].(string)
			account.PrivateKey, _ = raw["private_key"].(string)
			account.ClientEmail, _ = raw["client_email"].(string)
		}
		if account.Type != "service_account" || account.PrivateKey == "" || account.ClientEmail == "" {
			return bad("KEY", "must be a service account's JSON key (give it with "+prefix+"KEY_FILE)")
		}
	case "sftp":
		if _, err := netip.ParseAddr(values["HOST"]); err != nil && !hostName.MatchString(values["HOST"]) {
			return bad("HOST", "is not a host name or address")
		}
		if p := values["PORT"]; p != "" {
			if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
				return bad("PORT", "is not a port number")
			}
		}
		if !userName.MatchString(values["USER"]) {
			return bad("USER", "is not a user name")
		}
		if k := values["PRIVATE_KEY"]; !strings.HasPrefix(k, "-----BEGIN ") || !strings.HasSuffix(k, "PRIVATE KEY-----") {
			return bad("PRIVATE_KEY", "must be a private key file (give it with "+prefix+"PRIVATE_KEY_FILE)")
		}
		if !validHostKey(values["HOST_KEY"]) {
			return bad("HOST_KEY", "must be the server's public host key: its type, a space, the key")
		}
	case "disk":
		if d := values["DIR"]; !validFolder(d) {
			return bad("DIR", "must be an absolute folder of letters, digits, . _ @ and -, such as /mnt/nas")
		}
	}
	return Place{Type: kind, Fields: values}, true, nil
}

func validFolder(p string) bool {
	return len(p) <= 512 && safeFolder.MatchString(p) && path.Clean(p) == p
}

// endpointHost takes "host", "host:port" or "https://host[:port]" and returns host[:port].
func endpointHost(v string) (string, bool) {
	v = strings.TrimSuffix(strings.TrimPrefix(v, "https://"), "/")
	u, err := url.Parse("https://" + v)
	if err != nil || u.Host != v || u.User != nil || u.Path != "" {
		return "", false
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return "", false
		}
	}
	name := u.Hostname()
	_, ipErr := netip.ParseAddr(name)
	return v, ipErr == nil || hostName.MatchString(name)
}

func validHostKey(line string) bool {
	kind, encoded, ok := strings.Cut(line, " ")
	if !ok || !slices.Contains(hostKeyTypes, kind) {
		return false
	}
	blob, err := base64.StdEncoding.DecodeString(encoded)
	// An SSH public key blob starts with its own type, length first.
	return err == nil && len(blob) > 4+len(kind) && binary.BigEndian.Uint32(blob) == uint32(len(kind)) && string(blob[4:4+len(kind)]) == kind
}

// identity is where a place is, without the credentials: a new key for the same folder is not a new place.
func (p Place) identity() string {
	parts := []string{p.Type, p.folder()}
	for _, name := range []string{"ENDPOINT", "BUCKET", "ACCOUNT", "CONTAINER", "HOST", "PORT", "USER", "DIR"} {
		parts = append(parts, p.Fields[name])
	}
	return strings.Join(parts, "\x00")
}

func (p Place) folder() string {
	if f := p.Fields["PATH"]; f != "" {
		return f
	}
	return "/paperboat"
}

// Describe names the place for the person, without its secrets.
func (p Place) Describe() string {
	f := p.Fields
	switch p.Type {
	case "s3":
		return "S3 bucket " + f["BUCKET"] + " at " + f["ENDPOINT"]
	case "azure":
		return "Azure container " + f["CONTAINER"] + " of " + f["ACCOUNT"]
	case "gcs":
		return "Google Cloud bucket " + f["BUCKET"]
	case "sftp":
		return "SFTP server " + f["HOST"]
	}
	return "folder " + f["DIR"] + p.folder()
}

const pgbackrestDir = "/etc/pgbackrest"

// postgresFile writes data for the postgres user alone and returns its path. The name holds a digest of the content, so
// an old and a new place never share a file while both are configured.
func postgresFile(kind, content string) (string, error) {
	sum := sha256.Sum256([]byte(content))
	name := filepath.Join(pgbackrestDir, kind+"-"+hex.EncodeToString(sum[:8]))
	uid, gid, err := postgresIDs()
	if err != nil {
		return "", err
	}
	if err := ensureDir(pgbackrestDir, 0o750, 0, gid); err != nil {
		return "", err
	}
	if _, err := writeFile(name, []byte(content), 0o600, uid, gid); err != nil {
		return "", fmt.Errorf("write %s: %w", name, err)
	}
	return name, nil
}

func postgresIDs() (int, int, error) {
	u, err := user.Lookup("postgres")
	if err != nil {
		return 0, 0, errors.New("there is no postgres user: install PostgreSQL or pgBackRest first")
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, 0, err
	}
	gid, err := strconv.Atoi(u.Gid)
	return uid, gid, err
}

// options are pgBackRest's lines for this place as repository n. It writes the key files they name.
func (p Place) options(n int) (string, error) {
	f := p.Fields
	var out strings.Builder
	set := func(name, value string) { fmt.Fprintf(&out, "repo%d-%s=%s\n", n, name, value) }
	switch p.Type {
	case "s3":
		set("type", "s3")
		set("s3-endpoint", f["ENDPOINT"])
		set("s3-region", f["REGION"])
		set("s3-bucket", f["BUCKET"])
		set("s3-key", f["ACCESS_KEY"])
		set("s3-key-secret", f["SECRET_KEY"])
		style := "host"
		if f["PATH_STYLE"] == "true" {
			style = "path"
		}
		set("s3-uri-style", style)
	case "azure":
		set("type", "azure")
		set("azure-account", f["ACCOUNT"])
		set("azure-container", f["CONTAINER"])
		set("azure-key", f["KEY"])
		if f["ENDPOINT"] != "" {
			set("azure-endpoint", f["ENDPOINT"])
		}
	case "gcs":
		file, err := postgresFile("gcs", f["KEY"]+"\n")
		if err != nil {
			return "", err
		}
		set("type", "gcs")
		set("gcs-bucket", f["BUCKET"])
		set("gcs-key", file)
	case "sftp":
		key, err := postgresFile("sftp-key", f["PRIVATE_KEY"]+"\n")
		if err != nil {
			return "", err
		}
		port := f["PORT"]
		if port == "" {
			port = "22"
		}
		known, err := postgresFile("sftp-known-hosts", knownHostName(f["HOST"], port)+" "+f["HOST_KEY"]+"\n")
		if err != nil {
			return "", err
		}
		set("type", "sftp")
		set("sftp-host", f["HOST"])
		set("sftp-host-port", port)
		set("sftp-host-user", f["USER"])
		set("sftp-private-key-file", key)
		set("sftp-host-key-check-type", "strict")
		set("sftp-known-host", known)
		set("sftp-host-key-hash-type", "sha256")
	case "disk":
		set("type", "posix")
		set("path", f["DIR"]+p.folder())
		return out.String(), nil
	default:
		return "", errors.New("unknown kind of backup place")
	}
	set("path", p.folder())
	return out.String(), nil
}

func knownHostName(host, port string) string {
	if port == "22" {
		return host
	}
	return "[" + host + "]:" + port
}

// queueMax bounds the changes that wait on the disk while a place is away: a tenth of the database's disk, 1 to 32 GiB.
// Of the disk's size, not its free space, so that the config does not change from one apply to the next.
func queueMax() (string, error) {
	total, _, err := diskSize("/var/lib/postgresql")
	if err != nil {
		return "", fmt.Errorf("measure the database's disk: %w", err)
	}
	return strconv.FormatUint(min(max(total/10>>30, 1), 32), 10) + "GiB", nil
}

// HostKey reads the SFTP server's public host key, the one pgBackRest will be shown, and its SHA256 fingerprint for the
// person to compare before it is stored as HOST_KEY.
func HostKey(ctx context.Context, host string, port int) (key, fingerprint string, err error) {
	if _, ipErr := netip.ParseAddr(host); (ipErr != nil && !hostName.MatchString(host)) || port < 1 || port > 65535 {
		return "", "", errors.New("this is not a host name and port")
	}
	if _, err := exec.LookPath("ssh-keyscan"); err != nil {
		if err := ensurePackages(ctx, nil, "openssh-client"); err != nil {
			return "", "", err
		}
	}
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(bounded, "ssh-keyscan", "-T", "15", "-p", strconv.Itoa(port), "-t", "ecdsa,ed25519,rsa", host).Output()
	key = preferredHostKey(string(out))
	if key == "" {
		return "", "", fmt.Errorf("no SSH host key from %s: check the name and port", net.JoinHostPort(host, strconv.Itoa(port)))
	}
	_, encoded, _ := strings.Cut(key, " ")
	blob, _ := base64.StdEncoding.DecodeString(encoded)
	sum := sha256.Sum256(blob)
	return key, "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), nil
}

// preferredHostKey picks from ssh-keyscan's output in the order libssh2 (pgBackRest's SFTP) negotiates: it compares the
// negotiated key with the known one, so another type of the same server would not match.
func preferredHostKey(scan string) string {
	found := map[string]string{}
	for _, line := range strings.Split(scan, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && !strings.HasPrefix(fields[0], "#") && validHostKey(fields[1]+" "+fields[2]) {
			found[fields[1]] = fields[1] + " " + fields[2]
		}
	}
	for _, kind := range hostKeyTypes {
		if found[kind] != "" {
			return found[kind]
		}
	}
	return ""
}

// ErrForeignBackups means the place holds another installation's backups; nothing there is changed.
var ErrForeignBackups = errors.New("this place already holds backups of another Paperboat. Choose another folder, or restore from it")

// TestPlace proves with the tool and credentials backups use that every place can be written, read and deleted from, and
// that it does not hold another Paperboat's backups.
func TestPlace(ctx context.Context, b Backups, keys MachineKeys) error {
	if len(b.Places) == 0 {
		return errors.New("there is no backup place to test")
	}
	for _, p := range b.Places {
		if err := p.test(ctx, keys); err != nil {
			return err
		}
	}
	return nil
}

// test works before Install too, while setup asks its questions: it needs the programs and an empty data folder, no
// running database.
func (p Place) test(ctx context.Context, keys MachineKeys) error {
	if err := ensurePackages(ctx, nil, "postgresql-"+pgVersion, "pgbackrest"); err != nil {
		return err
	}
	uid, gid, err := postgresIDs()
	if err != nil {
		return err
	}
	if p.Type == "disk" {
		if info, err := os.Stat(p.Fields["DIR"]); err != nil || !info.IsDir() {
			return fmt.Errorf("the folder %s does not exist: mount the disk or make the folder first", p.Fields["DIR"])
		}
		if err := makeOwned(p.Fields["DIR"]+p.folder(), uid, gid); err != nil {
			return fmt.Errorf("make the folder %s%s: %w", p.Fields["DIR"], p.folder(), err)
		}
	}
	lines, err := p.options(1)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "paperboat-place-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := errors.Join(os.Chown(dir, 0, gid), os.Chmod(dir, 0o750)); err != nil {
		return err
	}
	config := filepath.Join(dir, "pgbackrest.conf")
	text := "[global]\n" + lines + "repo1-cipher-type=aes-256-cbc\nrepo1-cipher-pass=" + keys.BackupPassphrase + "\nlog-level-file=off\nlog-level-console=off\nlog-level-stderr=error\n"
	if _, err := writeFile(config, []byte(text), 0o640, 0, gid); err != nil {
		return err
	}
	repo := func(ctx context.Context, args ...string) (string, error) {
		bounded, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		return run(bounded, command{user: "postgres"}, "pgbackrest", append([]string{"--config=" + config}, args...)...)
	}
	// What is there already first: nothing is written beside another installation's backups.
	if err := p.refuseForeign(func(args ...string) (string, error) { return repo(ctx, args...) }); err != nil {
		return err
	}
	return p.probe(ctx, dir, uid, gid, repo)
}

const probeStanza = "paperboat-test-"

// probe makes a stanza of its own at the place (the command that writes without a database), reads it back and deletes
// it.
func (p Place) probe(ctx context.Context, dir string, uid, gid int, repo func(context.Context, ...string) (string, error)) (err error) {
	data := filepath.Join(dir, "data")
	if err := ensureDir(data, 0o700, uid, gid); err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := run(bounded, command{user: "postgres"}, pgBin+"/initdb", "--no-sync", "-D", data); err != nil {
		return fmt.Errorf("make the folder for the test: %w", err)
	}
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	stanza := probeStanza + hex.EncodeToString(suffix)
	// Also after a failed step: stanza-create may have written some of it.
	defer func() {
		for _, top := range []string{"archive/", "backup/"} {
			if _, removeErr := repo(context.WithoutCancel(ctx), "--recurse", "repo-rm", top+stanza); removeErr != nil && err == nil {
				err = fmt.Errorf("deleting from the %s failed: %w", p.Describe(), removeErr)
			}
		}
	}()
	if _, err := repo(ctx, "--stanza="+stanza, "--pg1-path="+data, "--no-online", "stanza-create"); err != nil {
		return fmt.Errorf("writing to the %s failed: %w", p.Describe(), err)
	}
	got, err := repo(ctx, "repo-get", "archive/"+stanza+"/archive.info")
	if err != nil {
		return fmt.Errorf("reading back from the %s failed: %w", p.Describe(), err)
	}
	if !strings.Contains(got, "[backrest]") {
		return fmt.Errorf("the %s returned other content than was written", p.Describe())
	}
	return nil
}

// refuseForeign reads what is there with our passphrase: what it does not open is another installation's.
func (p Place) refuseForeign(repo func(...string) (string, error)) error {
	for _, top := range []string{"backup", "archive"} {
		listed, err := repo("repo-ls", top)
		if err != nil {
			return fmt.Errorf("listing the %s failed: %w", p.Describe(), err)
		}
		for _, name := range strings.Fields(listed) {
			// A test that was cut off leaves its own stanza behind.
			if strings.HasPrefix(name, probeStanza) {
				continue
			}
			if name != "paperboat" {
				return ErrForeignBackups
			}
			if _, err := repo("repo-get", top+"/paperboat/"+top+".info"); err != nil {
				return ErrForeignBackups
			}
		}
	}
	return nil
}

// makeOwned creates the missing folders down to path for the postgres user and leaves existing ones as they are.
func makeOwned(path string, uid, gid int) error {
	if info, err := os.Stat(path); err == nil {
		if !info.IsDir() {
			return errors.New(path + " is not a folder")
		}
		return nil
	}
	if err := makeOwned(filepath.Dir(path), uid, gid); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0o750); err != nil {
		return err
	}
	return os.Chown(path, uid, gid)
}
