package database

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
)

type command struct {
	user  string // run as this user; "" is pbh's own (root)
	idle  bool   // at low processor and disk priority: the database goes first
	stdin string
	env   []string  // added to the fixed short environment
	log   io.Writer // gets everything it prints, as it comes; nil: nobody
}

// commandError is a program that ended with an error. line is the last one it printed.
type commandError struct {
	program, line string
	code          int // -1 when it did not run or was stopped by a signal
}

func (e *commandError) Error() string { return e.program + ": " + e.line }

// lastError is the last line of what program printed, without the program's name. psql puts a hint behind a tab under its
// error ("Is the server running..."): the line above says what failed.
func lastError(program, printed string) string {
	line := printed
	for {
		at := strings.LastIndexByte(line, '\n')
		if at < 0 || line[at+1] != '\t' {
			return strings.TrimPrefix(strings.TrimSpace(line[at+1:]), program+": ")
		}
		line = strings.TrimRight(line[:at], "\n")
	}
}

// tail keeps the end of what a program prints.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if extra := len(t.b) - 16<<10; extra > 0 {
		t.b = t.b[extra:]
	}
	return len(p), nil
}

// lockedWriter lets a program's two outputs share one writer.
type lockedWriter struct {
	mu sync.Mutex
	to io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.to.Write(p)
}

// run runs a program with a short fixed environment and returns its stdout. The error holds the last line the program
// printed, so callers must not pass secrets as arguments or in SQL a program echoes. When ctx ends, the program and all it
// started are stopped.
func run(ctx context.Context, c command, name string, args ...string) (string, error) {
	program := name
	if c.idle {
		args, name = append([]string{"-n", "10", "ionice", "-c", "3", name}, args...), "nice"
	}
	if c.user != "" {
		args, name = append([]string{"-u", c.user, "--", name}, args...), "runuser"
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append([]string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", "HOME=/root"}, c.env...)
	for _, name := range []string{"http_proxy", "https_proxy", "no_proxy"} { // pbh's own, from the settings file; apt reads these
		if value := os.Getenv(name); value != "" {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.Dir = "/"
	cmd.Stdin = strings.NewReader(c.stdin)
	var out bytes.Buffer
	last := &tail{}
	cmd.Stdout, cmd.Stderr = &out, last
	if c.log != nil {
		log := &lockedWriter{to: c.log}
		cmd.Stdout, cmd.Stderr = io.MultiWriter(&out, log), io.MultiWriter(last, log)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 30 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			if cmd.Process != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // whatever did not stop when asked
			}
			return "", fmt.Errorf("%s did not finish: %w", filepath.Base(program), ctx.Err())
		}
		line := strings.TrimSpace(string(last.b))
		if line == "" { // pgBackRest says on stdout what went wrong
			line = strings.TrimSpace(out.String())
		}
		line = lastError(filepath.Base(program), line)
		if line == "" {
			line = err.Error()
		}
		failed := &commandError{program: filepath.Base(program), line: line, code: -1}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			failed.code = exit.ExitCode()
		}
		return "", failed
	}
	return out.String(), nil
}

const (
	pgdgScript  = "/usr/share/postgresql-common/pgdg/apt.postgresql.org.sh"
	aptSources  = "/etc/apt/sources.list.d/pgdg"
	clusterDrop = "/etc/postgresql-common/createcluster.d/paperboat.conf"
)

// ensurePackages installs the missing packages from the official PostgreSQL (PGDG) repository, which the distribution's
// own postgresql-common adds with its own key. openssh-client is the distribution's.
func ensurePackages(ctx context.Context, out io.Writer, names ...string) error {
	if out == nil {
		out = io.Discard
	}
	var missing []string
	for _, name := range names {
		state, err := run(ctx, command{}, "dpkg-query", "-W", "-f=${db:Status-Status}", name)
		if err != nil || state != "installed" {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	apt := func(args ...string) error {
		_, err := run(ctx, command{env: []string{"DEBIAN_FRONTEND=noninteractive"}}, "apt-get",
			append([]string{"-o", "DPkg::Lock::Timeout=300"}, args...)...)
		return err
	}
	steps.Say(out, "Installing "+strings.Join(missing, ", "))
	if err := apt("update", "-q"); err != nil {
		return fmt.Errorf("read the package lists: %w", err)
	}
	if err := apt("install", "-y", "-q", "--no-install-recommends", "postgresql-common", "ca-certificates"); err != nil {
		return fmt.Errorf("install postgresql-common: %w", err)
	}
	// No "main" cluster appears beside ours when the server package is installed.
	if _, err := writeFile(clusterDrop, []byte("create_main_cluster = false\n"), 0o644, 0, 0); err != nil {
		return err
	}
	if !exists(aptSources+".sources") && !exists(aptSources+".list") {
		if _, err := run(ctx, command{env: []string{"DEBIAN_FRONTEND=noninteractive"}}, pgdgScript, "-y"); err != nil {
			return fmt.Errorf("add the PostgreSQL package repository: %w", err)
		}
	}
	if err := apt(append([]string{"install", "-y", "-q", "--no-install-recommends"}, missing...)...); err != nil {
		return fmt.Errorf("install %s: %w", strings.Join(missing, ", "), err)
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// writeFile puts data at path with this mode and owner and reports whether anything changed. The write is atomic.
func writeFile(path string, data []byte, mode os.FileMode, uid, gid int) (bool, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm() == mode {
		st, ok := info.Sys().(*syscall.Stat_t)
		if now, err := os.ReadFile(path); err == nil && ok && int(st.Uid) == uid && int(st.Gid) == gid && bytes.Equal(now, data) {
			return false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".paperboat-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	err = errors.Join(err, file.Chown(uid, gid), file.Chmod(mode), file.Sync(), file.Close())
	if err != nil {
		return false, err
	}
	return true, os.Rename(file.Name(), path)
}

func ensureDir(path string, mode os.FileMode, uid, gid int) error {
	if err := os.MkdirAll(path, mode); err != nil {
		return err
	}
	return errors.Join(os.Chown(path, uid, gid), os.Chmod(path, mode))
}

// diskSize is the size of the filesystem of path, or of its first parent that exists, and the free space on it.
func diskSize(path string) (total, free uint64, err error) {
	for !exists(path) && path != "/" {
		path = filepath.Dir(path)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return uint64(st.Blocks) * uint64(st.Bsize), uint64(st.Bavail) * uint64(st.Bsize), nil
}
