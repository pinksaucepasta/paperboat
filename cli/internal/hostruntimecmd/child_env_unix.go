//go:build linux || darwin

package hostruntimecmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// The children's environment on Linux and macOS: what paperboatd passes to every process it starts as the login
// user, and what it refuses in the service's own environment file.

// defaultChildPath is the floor of every child's PATH, so system commands are always found.
func defaultChildPath() string {
	if isDarwin {
		return "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	}
	return "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
}

// loginDefsFile is where login(1) and su read the preset PATH; a variable for tests. macOS has none.
var loginDefsFile = "/etc/login.defs"

// loginDefsPath is the system's preset PATH for uid, as login(1) and su set it: ENV_SUPATH for root, else ENV_PATH,
// from /etc/login.defs; "" without one.
func loginDefsPath(uid uint32) string {
	file, err := os.Open(loginDefsFile)
	if err != nil {
		return ""
	}
	defer file.Close()
	data, _ := io.ReadAll(io.LimitReader(file, 64<<10))
	key := "ENV_PATH"
	if uid == 0 {
		key = "ENV_SUPATH"
	}
	for _, line := range strings.Split(string(data), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == key {
			return strings.TrimPrefix(fields[1], "PATH=")
		}
	}
	return ""
}

// childPath is the children's PATH: the absolute entries of path (the login user's PATH recorded by pb install; a
// container's or user mode's own), then the system's preset PATH for uid, then each defaultChildPath entry still
// missing. pb exec resolves its command with it (execprocess lookPath); terminals start the login shell, whose
// profile extends it.
func childPath(path string, uid uint32) string {
	var entries []string
	seen := map[string]bool{}
	list := strings.Join([]string{path, loginDefsPath(uid), defaultChildPath()}, string(filepath.ListSeparator))
	for _, entry := range filepath.SplitList(list) {
		entry = filepath.Clean(entry)
		if filepath.IsAbs(entry) && !strings.ContainsAny(entry, "\x00\r\n") && !seen[entry] {
			seen[entry] = true
			entries = append(entries, entry)
		}
	}
	return strings.Join(entries, string(filepath.ListSeparator))
}

// adminEnvironment is what an administrator sets on the service itself (a systemd drop-in, launchd's
// EnvironmentVariables, docker run -e) for the children: the proxy policy, the control plane's CA file and issuer,
// the config repository hosts, the list of certificate authorities (behind a proxy that opens https, or for a server
// with an authority of its own, the host child reaches nothing without it). paperboatd passes these on from its own environment, which as root is the service
// manager's, never the login user's. The worker checks each value: an invalid proxy refuses to start it.
var adminEnvironment = []string{
	"PAPERBOAT_HTTP_PROXY", "PAPERBOAT_HTTPS_PROXY", "PAPERBOAT_NO_PROXY",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	"PAPERBOAT_CONTROL_CA_FILE", "PAPERBOAT_CONTROL_ISSUER", "PAPERBOAT_CONFIG_REPOSITORY_HOSTS",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "NODE_EXTRA_CA_CERTS", // usermode.CABundleVariables, and Go's directory
}

// unsafeEnvironment is the one list of variables that change how a program is loaded or resolves names (the dynamic
// loader, glibc's charset, locale and resolver files), how the Go runtime reports a crash, or that belong to the
// service manager's own process (entries ending in _ are prefixes). No child ever gets one (childEnvironment passes
// only what it names), and the service's environment file may set none of them, nor PATH: systemd applies the file
// to root itself.
var unsafeEnvironment = []string{"LD_", "DYLD_", "GLIBC_TUNABLES", "GCONV_PATH", "LOCPATH", "NLSPATH", "HOSTALIASES",
	"RES_OPTIONS", "GOTRACEBACK", "NOTIFY_SOCKET", "LISTEN_", "WATCHDOG_", "INVOCATION_ID", "JOURNAL_STREAM"}

// refusedInEnvironmentFile: PATH and every unsafeEnvironment variable.
func refusedInEnvironmentFile(name string) bool {
	for _, entry := range unsafeEnvironment {
		if name == entry || strings.HasSuffix(entry, "_") && strings.HasPrefix(name, entry) {
			return true
		}
	}
	return name == "PATH"
}

// serviceEnvironmentFile is the unit's EnvironmentFile; a variable for tests.
var serviceEnvironmentFile = service.PaperboatdEnvironmentFile

// checkServiceEnvironmentFile refuses an environment file another account could change, or one that sets PATH or
// an unsafeEnvironment variable for root. A missing file is fine (it is optional).
func checkServiceEnvironmentFile(path string) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading %s failed: %w", path, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("reading %s failed: %w", path, err)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || !info.Mode().IsRegular() || int(stat.Uid) != os.Geteuid() || info.Mode().Perm()&0o022 != 0 {
		return paperboatdRefusal(fmt.Sprintf("%s must be a file only root can change: run sudo chown root:root %s && sudo chmod 600 %s", path, path, path))
	}
	data, err := io.ReadAll(io.LimitReader(file, 64<<10))
	if err != nil {
		return fmt.Errorf("reading %s failed: %w", path, err)
	}
	continued := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		previous := continued
		continued = strings.HasSuffix(line, `\`)
		if previous || line == "" || line[0] == '#' || line[0] == ';' {
			continue // a continued value, a blank line or a comment
		}
		if name, _, _ := strings.Cut(line, "="); refusedInEnvironmentFile(strings.TrimSpace(name)) {
			return paperboatdRefusal(fmt.Sprintf("%s sets %s, which would change how root loads programs: remove it, then run sudo systemctl restart paperboatd", path, strings.TrimSpace(name)))
		}
	}
	return nil
}

// childEnvironment is the whole environment of every child (host, sessions, userdir; the worker inherits the host
// child's), built fresh from the account record so no root variable (SUDO_*, the enrollment credential, a state
// path override) reaches the login user. From paperboatd's own environment it takes only LANG, adminEnvironment and,
// in user mode, the directories user mode places state by. TestChildEnvironmentCarriesWhatEveryChildReads lists who
// reads each variable.
func (p *unixPlatform) childEnvironment(account childAccount, record statedir.Install, extra map[string]string) []string {
	path := record.Path
	if p.container {
		path = os.Getenv("PATH") // the deployment's (a container) or the login user's own (user mode)
	}
	environment := []string{
		"HOME=" + account.Home, "USER=" + account.Name, "LOGNAME=" + account.Name, "SHELL=" + account.Shell,
		"PAPERBOAT_SHELL=" + account.Shell, "PATH=" + childPath(path, account.UID), ControlURLEnv + "=" + record.ControlURL,
		LoginUserEnv + "=" + record.LoginUser, SupervisedEnv + "=1",
	}
	for _, name := range append([]string{"LANG"}, adminEnvironment...) {
		if value := os.Getenv(name); value != "" && !strings.ContainsAny(value, "\x00\n") {
			environment = append(environment, name+"="+value)
		}
	}
	if !p.root {
		environment = append(environment, usermode.Env+"=1") // the child resolves the same statedir.Base
		// User mode places state and sockets by these (statedir.userBase, usermode.RuntimeDir): a child without them
		// would split from paperboatd's. Same account, so nothing crosses a privilege boundary.
		for _, name := range usermode.DirectoryVariables {
			if value := os.Getenv(name); filepath.IsAbs(value) {
				environment = append(environment, name+"="+value)
			}
		}
	}
	environment = append(environment, machineguard.CABundleEnvironment()...)
	for key, value := range extra {
		environment = append(environment, key+"="+value)
	}
	return environment
}
