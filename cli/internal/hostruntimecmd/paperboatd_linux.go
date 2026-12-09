//go:build linux

package hostruntimecmd

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const isDarwin = false

// systemdRunDir exists only while systemd runs as init (sd_booted(3)); a variable for tests.
var systemdRunDir = "/run/systemd/system"

// NoSystemd reports a Linux machine that cannot run Paperboat as a service, typically a container. It is a
// variable so tests choose the answer.
var NoSystemd = func() bool {
	_, err := os.Stat(systemdRunDir)
	return err != nil
}

// noServiceManager: paperboatd runs as a container's main command (no systemd).
func noServiceManager() bool { return NoSystemd() }

// passwdFile is the account database loginShell reads; a variable for tests.
var passwdFile = "/etc/passwd"

// loginShell is the account's shell from the account database, or /bin/sh.
func loginShell(name string) string {
	shell := "/bin/sh"
	if _, err := os.Stat("/bin/bash"); err == nil {
		shell = "/bin/bash"
	}
	file, err := os.Open(passwdFile)
	if err != nil {
		return shell
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Split(scanner.Text(), ":")
		if len(fields) == 7 && fields[0] == name && filepath.IsAbs(fields[6]) {
			return fields[6]
		}
	}
	return shell
}

// ensurePlainDir creates or checks path as a plain directory with this owner and mode; a link or another owner is
// refused, never followed.
func ensurePlainDir(path string, mode os.FileMode, uid, gid int) error {
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return paperboatdRefusal("unsafe path " + path + ": it must be a plain directory")
		}
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("creating %s failed: %w", path, err)
		}
		if err := os.Mkdir(path, mode); err != nil {
			return fmt.Errorf("creating %s failed: %w", path, err)
		}
	default:
		return fmt.Errorf("checking %s failed: %w", path, err)
	}
	if err := errors.Join(os.Lchown(path, uid, gid), os.Chmod(path, mode)); err != nil {
		return fmt.Errorf("securing %s failed: %w", path, err)
	}
	info, err = os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm() != mode {
		return paperboatdRefusal("unsafe path " + path + ": wrong owner or mode")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != uid || int(stat.Gid) != gid {
		return paperboatdRefusal("unsafe path " + path + ": wrong owner or mode")
	}
	return nil
}
