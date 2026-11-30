package hostruntimecmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"
)

// A container has no init to run sshd, and stock images ship without it, so pb ssh found nothing to reach. Before
// hostd starts, the root supervisor installs openssh-server with the distribution's package manager when it is
// missing, creates host keys and runs sshd on :22 for as long as the container runs. hostd (unprivileged) keeps
// doing the rest: probing the port, publishing the host keys and writing the per-user certificate trust. Set
// PAPERBOAT_SSHD=off to leave SSH alone.
const (
	foregroundSSHDInstallLimit = 5 * time.Minute
	foregroundSSHDRestartDelay = 5 * time.Second
)

// Variables so tests choose the answers without a package manager or root.
var (
	foregroundSSHListening = func() bool {
		for _, address := range []string{"127.0.0.1:22", "[::1]:22"} {
			if connection, err := net.DialTimeout("tcp", address, time.Second); err == nil {
				connection.Close()
				return true
			}
		}
		return false
	}
	foregroundLookSSHD = func() (string, error) {
		if path, err := exec.LookPath("sshd"); err == nil {
			return path, nil
		}
		for _, path := range []string{"/usr/sbin/sshd", "/usr/bin/sshd", "/sbin/sshd"} {
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				return path, nil
			}
		}
		return "", errors.New("sshd is not installed")
	}
	foregroundRun = func(ctx context.Context, environment []string, name string, args ...string) error {
		command := exec.CommandContext(ctx, name, args...)
		command.Env = append(os.Environ(), environment...)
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
	foregroundOSRelease = "/etc/os-release"
)

// sshServerInstallCommands is the non-interactive install of openssh-server for this distribution.
func sshServerInstallCommands(ids []string) ([][]string, []string, error) {
	for _, id := range ids {
		switch strings.ToLower(id) {
		case "debian", "ubuntu", "linuxmint", "pop", "raspbian":
			return [][]string{{"apt-get", "update", "-qq"}, {"apt-get", "install", "-y", "-qq", "--no-install-recommends", "openssh-server"}},
				[]string{"DEBIAN_FRONTEND=noninteractive"}, nil
		case "alpine":
			return [][]string{{"apk", "add", "--no-cache", "openssh-server", "openssh-keygen"}}, nil, nil
		case "fedora", "rhel", "centos", "rocky", "almalinux", "amzn", "amazon":
			return [][]string{{"dnf", "install", "-y", "-q", "openssh-server"}}, nil, nil
		case "opensuse", "opensuse-leap", "opensuse-tumbleweed", "sles", "suse":
			return [][]string{{"zypper", "--non-interactive", "install", "openssh"}}, nil, nil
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
func prepareForegroundSSHD(ctx context.Context, stderr io.Writer) (string, error) {
	if strings.EqualFold(os.Getenv("PAPERBOAT_SSHD"), "off") || foregroundSSHListening() {
		return "", nil
	}
	sshd, err := foregroundLookSSHD()
	if err != nil {
		commands, environment, planErr := sshServerInstallCommands(osReleaseIDs(foregroundOSRelease))
		if planErr != nil {
			return "", planErr
		}
		fmt.Fprintln(stderr, "paperboat container: installing openssh-server so pb ssh can reach this container (PAPERBOAT_SSHD=off skips this)...")
		installCtx, cancel := context.WithTimeout(ctx, foregroundSSHDInstallLimit)
		defer cancel()
		for _, command := range commands {
			if err := foregroundRun(installCtx, environment, command[0], command[1:]...); err != nil {
				return "", fmt.Errorf("installing openssh-server failed: %w", err)
			}
		}
		if sshd, err = foregroundLookSSHD(); err != nil {
			return "", errors.New("openssh-server installed without an sshd executable")
		}
	}
	if err := os.MkdirAll("/run/sshd", 0o755); err != nil { // privilege-separation directory Debian's sshd requires
		return "", err
	}
	if err := foregroundRun(ctx, nil, "ssh-keygen", "-A"); err != nil {
		return "", fmt.Errorf("creating SSH host keys failed: %w", err)
	}
	return sshd, nil
}

// superviseForegroundSSHD runs sshd in the foreground of this supervisor (-D) and starts it again if it exits, until
// ctx ends. Its own log goes to the container's stderr (-e), like any service in a container.
func superviseForegroundSSHD(ctx context.Context, sshd string, stderr io.Writer) {
	for ctx.Err() == nil {
		command := exec.CommandContext(ctx, sshd, "-D", "-e")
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
func startForegroundSSHD(ctx context.Context, stderr io.Writer) {
	sshd, err := prepareForegroundSSHD(ctx, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "paperboat container: pb ssh will not reach this container: "+err.Error())
		return
	}
	if sshd == "" {
		return
	}
	go superviseForegroundSSHD(ctx, sshd, stderr)
	// hostd probes the port once it starts: give sshd a moment to listen first.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && ctx.Err() == nil; time.Sleep(100 * time.Millisecond) {
		if foregroundSSHListening() {
			return
		}
	}
}
