//go:build linux

package hostruntimecmd

import (
	"bufio"
	"path/filepath"
	"strconv"

	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownerpath"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"syscall"
	"time"
)

// A container has no init to run sshd, and stock images ship without it, so pb ssh found nothing to reach. Before
// hostd starts, the supervisor installs openssh-server with the distribution's package manager when it is
// missing, creates host keys and runs sshd for as long as the container runs. Root and user mode share this one
// path, parameterized by sshdTarget: root uses :22 and the system keys; a non-root user its own sshd on
// usermode.UserSSHPort (loopback) with host keys and config under its state, installing through sudo -n. hostd (unprivileged) keeps
// doing the rest: probing the port, publishing the host keys and writing the per-user certificate trust. Set
// PAPERBOAT_SSHD=off to leave SSH alone.
const foregroundSSHDInstallLimit = 5 * time.Minute

// Variables so tests choose the answers without a package manager or root.
var (
	foregroundSSHListening = func(port uint16) bool {
		for _, address := range []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))), net.JoinHostPort("::1", strconv.Itoa(int(port)))} {
			if connection, err := net.DialTimeout("tcp", address, time.Second); err == nil {
				connection.Close()
				return true
			}
		}
		return false
	}
	foregroundLookSSHD = func() (string, error) {
		if path, err := systemCommand("sshd"); err == nil {
			return path, nil
		}
		return "", errors.New("sshd is not installed")
	}
	foregroundRun = func(ctx context.Context, environment []string, name string, args ...string) error {
		path, err := systemCommand(name)
		if err != nil {
			return err
		}
		command := exec.CommandContext(ctx, path, args...)
		command.Env = append(withoutEnrollment(os.Environ()), "PATH="+strings.Join(systemCommandDirs, ":"))
		command.Env = append(command.Env, environment...)
		command.Stdin = nil // never wait on a prompt: there is no terminal in a container
		output, err := command.CombinedOutput()
		if err != nil {
			text := strings.TrimSpace(string(output))
			if len(text) > 400 {
				text = text[len(text)-400:]
			}
			return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, text)
		}
		return nil
	}
	foregroundOSRelease        = "/etc/os-release"
	foregroundSSHDRestartDelay = 5 * time.Second
	foregroundSudoWorks        = func(ctx context.Context) bool {
		return foregroundRun(ctx, nil, "sudo", "-n", "true") == nil
	}
)

// sshdTarget is what differs between root and user mode; everything else is one code path.
type sshdTarget struct {
	port      uint16
	keyDir    string // "" = the system keys in /etc/ssh, created with ssh-keygen -A
	privilege bool   // the caller is root and installs packages directly
}

// foregroundSSHDTarget is root's :22 with the system keys, or the invoking user's own sshd.
func foregroundSSHDTarget() sshdTarget {
	if sshdEUID() == 0 {
		return sshdTarget{port: 22, privilege: true}
	}
	return sshdTarget{port: usermode.UserSSHPort, keyDir: filepath.Join(statedir.UserDir(), "sshd")}
}

// sshdEUID is paperboatd's effective uid; tests replace it.
var sshdEUID = os.Geteuid

// startContainerSSHD runs sshd in a container (no systemd) and returns what the host child must know about it.
func startContainerSSHD(ctx context.Context, container bool, stderr io.Writer) map[string]string {
	if !container || !NoSystemd() {
		return nil
	}
	target := foregroundSSHDTarget()
	startForegroundSSHD(ctx, target, stderr)
	if target.keyDir == "" {
		return nil
	}
	return map[string]string{usermode.SSHHostKeyEnv: target.keyDir}
}

// sshServerInstallCommands is the non-interactive install of openssh-server for this distribution. It waits for the
// package manager's lock (dnf does by itself): at a first start the machine guard installs its certificate tools at the
// same moment, and the container's own setup may be installing too.
func sshServerInstallCommands(ids []string) ([][]string, []string, error) {
	for _, id := range ids {
		switch strings.ToLower(id) {
		case "debian", "ubuntu", "linuxmint", "pop", "raspbian":
			return [][]string{{"apt-get", "update", "-qq"}, {"apt-get", "-o", "DPkg::Lock::Timeout=120", "install", "-y", "-qq", "--no-install-recommends", "openssh-server"}},
				[]string{"DEBIAN_FRONTEND=noninteractive"}, nil
		case "alpine":
			return [][]string{{"apk", "add", "--no-cache", "openssh-server", "openssh-keygen"}}, nil, nil
		case "fedora", "rhel", "centos", "rocky", "almalinux", "amzn", "amazon":
			return [][]string{{"dnf", "install", "-y", "-q", "openssh-server"}}, nil, nil
		case "opensuse", "opensuse-leap", "opensuse-tumbleweed", "sles", "suse":
			return [][]string{{"zypper", "--non-interactive", "install", "openssh"}}, []string{"ZYPP_LOCK_TIMEOUT=120"}, nil
		case "arch", "archlinux", "manjaro":
			return [][]string{{"pacman", "--noconfirm", "--needed", "-S", "openssh"}}, nil, nil
		}
	}
	return nil, nil, fmt.Errorf("installing sshd is not supported on this distribution (%s); install openssh-server in the image", strings.Join(ids, ", "))
}

func osReleaseIDs(path string) []string {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	var ids []string
	scanner := bufio.NewScanner(io.LimitReader(file, 64<<10))
	for scanner.Scan() {
		key, value, ok := strings.Cut(strings.TrimSpace(scanner.Text()), "=")
		if !ok || key != "ID" && key != "ID_LIKE" {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		if key == "ID" {
			ids = append([]string{value}, ids...)
		} else {
			ids = append(ids, strings.Fields(value)...)
		}
	}
	return ids
}

// prepareForegroundSSHD returns the sshd to run, installing it first when it is missing. "" means sshd is already
// listening (the image runs its own) or SSH was turned off.
func prepareForegroundSSHD(ctx context.Context, target sshdTarget, stderr io.Writer) ([]string, error) {
	if strings.EqualFold(os.Getenv("PAPERBOAT_SSHD"), "off") || foregroundSSHListening(target.port) {
		return nil, nil
	}
	if _, err := user.LookupId(strconv.Itoa(sshdEUID())); err != nil && !target.privilege {
		return nil, fmt.Errorf("OpenSSH serves only user ids with an account, and %d has none in /etc/passwd: add one to the image (pb connect and pb exec work without it)", sshdEUID())
	}
	sshd, err := foregroundLookSSHD()
	if err != nil {
		commands, environment, planErr := sshServerInstallCommands(osReleaseIDs(foregroundOSRelease))
		if planErr != nil {
			return nil, planErr
		}
		installCtx, cancel := context.WithTimeout(ctx, foregroundSSHDInstallLimit)
		defer cancel()
		if !target.privilege {
			// A non-root user installs only through passwordless sudo; otherwise it says the one command to run.
			if !foregroundSudoWorks(installCtx) {
				lines := make([]string, len(commands))
				for i, command := range commands {
					lines[i] = strings.TrimSpace(strings.Join(environment, " ") + " " + strings.Join(command, " "))
				}
				return nil, errors.New("sshd is not installed and this user cannot install it; as root run: " + strings.Join(lines, " && "))
			}
			for i, command := range commands {
				commands[i] = append(append([]string{"sudo", "-n"}, environment...), command...)
			}
			environment = nil
		}
		installing := newPairStep(stderr, "paperboat container: installing openssh-server so pb ssh can reach this container (PAPERBOAT_SSHD=off skips this)...")
		installing.spin()
		for _, command := range commands {
			if err := foregroundRun(installCtx, environment, command[0], command[1:]...); err != nil {
				installing.end(false)
				return nil, fmt.Errorf("installing openssh-server failed: %w", err)
			}
		}
		installing.end(true)
		if sshd, err = foregroundLookSSHD(); err != nil {
			return nil, errors.New("openssh-server installed without an sshd executable")
		}
	}
	if target.keyDir == "" {
		if err := os.MkdirAll("/run/sshd", 0o755); err != nil { // privilege-separation directory Debian's sshd requires
			return nil, err
		}
		if err := foregroundRun(ctx, nil, "ssh-keygen", "-A"); err != nil {
			return nil, fmt.Errorf("creating SSH host keys failed: %w", err)
		}
		// UsePAM=no: the runtime account a container creates has no shadow entry, which PAM's account stage refuses
		// ("Access denied ... by PAM account configuration"); key and certificate checks stay sshd's own.
		return []string{sshd, "-D", "-e", "-o", "UsePAM=no"}, nil
	}
	config, err := prepareUserSSHD(ctx, target)
	if err != nil {
		return nil, err
	}
	return []string{sshd, "-D", "-e", "-f", config}, nil
}

// plainConfigWord is what sshd_config takes as one word without quoting.
var plainConfigWord = lazyre.New(`^[A-Za-z0-9/._+-]+$`)

// containerVolume is ownerpath.ContainerVolume; a variable for tests.
var containerVolume = ownerpath.ContainerVolume

// prepareUserSSHD gives a non-root user's sshd its own host key and config: loopback only (hostd bridges to it),
// no PAM (it cannot switch users anyway), the same per-user authorized_keys trust hostd writes.
func prepareUserSSHD(ctx context.Context, target sshdTarget) (string, error) {
	if err := ensurePlainDir(target.keyDir, 0o700, os.Geteuid(), os.Getegid()); err != nil {
		return "", err
	}
	key := filepath.Join(target.keyDir, "ssh_host_ed25519_key")
	if _, err := os.Lstat(key); errors.Is(err, os.ErrNotExist) {
		if err := foregroundRun(ctx, nil, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", key); err != nil {
			return "", fmt.Errorf("creating SSH host keys failed: %w", err)
		}
	}
	port := strconv.Itoa(int(target.port))
	config := strings.Join([]string{
		"Port " + port, "ListenAddress 127.0.0.1", "ListenAddress ::1", "HostKey " + key,
		"PidFile " + filepath.Join(target.keyDir, "sshd.pid"), "UsePAM no", "PasswordAuthentication no",
		"KbdInteractiveAuthentication no", "PubkeyAuthentication yes", "AuthorizedKeysFile .ssh/authorized_keys",
		"Subsystem sftp internal-sftp", // scp and sftp need it; a config of our own has none of the distribution's
	}, "\n") + "\n"
	// sshd refuses every key file below a home others can write, and the home of a runAsNonRoot pod with a read-only
	// root file system can only be a volume its runtime made so (ownerpath.ContainerVolume). There sshd asks pb, which
	// gives the keys only from a .ssh that is this user's and closed to others; StrictModes stays on.
	if account, err := user.LookupId(strconv.Itoa(os.Geteuid())); err == nil && containerVolume(account.HomeDir) {
		self, err := os.Executable()
		if err != nil {
			return "", err
		}
		if !plainConfigWord.MatchString(self) || !plainConfigWord.MatchString(account.Username) {
			return "", fmt.Errorf("sshd cannot be told to run %q as %q: use a path and a user name of plain letters", self, account.Username)
		}
		if err := onlyOwnExecutable(self); err != nil {
			return "", err
		}
		// Through env: sshd runs only a program root owns (safe_path in OpenSSH's misc.c subprocess), and pb may be the
		// user's own, in ~/.local/bin. onlyOwnExecutable is that check for the user this sshd runs as.
		config = strings.Replace(config, "AuthorizedKeysFile .ssh/authorized_keys", "AuthorizedKeysFile none\nAuthorizedKeysCommand /usr/bin/env "+self+" daemon __userdir authorized-keys\nAuthorizedKeysCommandUser "+account.Username, 1)
	}
	path := filepath.Join(target.keyDir, "sshd_config")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		return "", err
	}
	return path, os.Chmod(path, 0o600)
}

// onlyOwnExecutable reports an error unless path is a program that only this user or root can replace.
func onlyOwnExecutable(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || stat.Uid != 0 && stat.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("another account can change %s (owner %d, mode %s): make it this user's or root's, and writable by nobody else", path, stat.Uid, info.Mode())
	}
	if err := ownerpath.CheckAncestors(path, os.Geteuid()); err != nil {
		return fmt.Errorf("sshd cannot ask pb for the keys: %w", err)
	}
	return nil
}

// superviseForegroundSSHD runs sshd in the foreground of this supervisor (-D) and starts it again if it exits, until
// ctx ends. Its own log goes to the container's stderr (-e), like any service in a container.
func superviseForegroundSSHD(ctx context.Context, argv []string, stderr io.Writer) {
	for ctx.Err() == nil {
		command := exec.CommandContext(ctx, argv[0], argv[1:]...)
		command.Stdout, command.Stderr = stderr, stderr
		err := command.Run()
		if ctx.Err() != nil {
			return
		}
		fmt.Fprintf(stderr, "paperboat container: sshd exited (%v); starting it again in %s\n", err, foregroundSSHDRestartDelay)
		select {
		case <-ctx.Done():
		case <-time.After(foregroundSSHDRestartDelay):
		}
	}
}

// startForegroundSSHD brings sshd up when the container has none; a failure only costs pb ssh, never the machine.
func startForegroundSSHD(ctx context.Context, target sshdTarget, stderr io.Writer) {
	argv, err := prepareForegroundSSHD(ctx, target, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "paperboat container: pb ssh will not reach this container: "+err.Error())
		return
	}
	if argv == nil {
		return
	}
	go superviseForegroundSSHD(ctx, argv, stderr)
	// hostd probes the port once it starts: give sshd a moment to listen first.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && ctx.Err() == nil; {
		if foregroundSSHListening(target.port) {
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// withoutEnrollment drops the one-shot enrollment credential from package-manager, sshd and keygen environments.
func withoutEnrollment(environ []string) []string {
	kept := environ[:0:0]
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "PAPERBOAT_ENROLLMENT_CREDENTIAL=") {
			kept = append(kept, entry)
		}
	}
	return kept
}

// systemCommandDirs is where root's container tools (sshd, ssh-keygen, the package managers, sudo) are found: never
// the inherited PATH.
var systemCommandDirs = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// systemCommand resolves name in systemCommandDirs only.
func systemCommand(name string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	for _, directory := range systemCommandDirs {
		path := filepath.Join(directory, name)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path, nil
		}
	}
	return "", fmt.Errorf("%s is not installed in %s", name, strings.Join(systemCommandDirs, ", "))
}
