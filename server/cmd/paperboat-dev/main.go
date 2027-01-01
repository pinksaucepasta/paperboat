// Command paperboat-dev is `make dev`: it starts everything a self-hosted Paperboat has on this computer (PostgreSQL, the
// server without server/ee, console, admin panel, one node, file storage, error tracker, watcher), rebuilds what changes, and stops it all with Ctrl+C. It is in no release.
//
// `make start` is the same without development mode: console and admin panel are built, and nothing watches the source.
//
// Prior art: coder scripts/develop (one Go program that builds, starts and seeds the parts), headscale cmd/dev.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

func main() {
	err := run(os.Args[1:])
	safego.Hold()
	if err != nil {
		fmt.Fprintln(os.Stderr, "\n"+err.Error())
		os.Exit(1)
	}
}

func run(args []string) error {
	ends := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // nohup keeps it running after the terminal closes
		ends = append(ends, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), ends...)
	defer stop()
	if len(args) != 1 {
		return errors.New("usage: paperboat-dev up|start|info|code|reset (make dev, make start, make dev-info, make dev-code, make dev-reset)")
	}
	if args[0] == "server" { // started by up
		return runServer(ctx)
	}
	root, err := checkout()
	if err != nil {
		return err
	}
	dir := filepath.Join(root, ".dev")
	switch args[0] {
	case "up":
		return up(ctx, root, dir, false)
	case "start":
		return up(ctx, root, dir, true)
	case "info":
		raw, err := os.ReadFile(infoPath(dir))
		if err != nil {
			return errors.New("there is nothing to tell yet: run make dev or make start first")
		}
		fmt.Print(string(raw))
		return nil
	case "code":
		a, err := readAccounts(dir)
		if err != nil {
			return err
		}
		code, err := a.code()
		fmt.Println(code)
		return err
	case "reset":
		return reset(ctx, dir)
	}
	return fmt.Errorf("unknown command %q", args[0])
}

// checkout is the directory of go.work, here or above.
func checkout() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for ; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			return dir, nil
		}
		if dir == filepath.Dir(dir) {
			return "", errors.New("run make dev in a checkout of Paperboat")
		}
	}
}

// code is what the authenticator of the admin shows now.
func (a accounts) code() (string, error) {
	if a.TOTPSecret == "" {
		return "", errors.New("the first start did not finish: there is no authenticator yet")
	}
	return credentials.TOTPCode(a.TOTPSecret, time.Now())
}

// hold keeps everything else out of dir while the make target name works in it. A second `make start` takes over from the first.
func hold(ctx context.Context, dir, name string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	asked := 0
	for deadline := time.Now().Add(3 * time.Minute); syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil; {
		var running string
		var pid int
		raw, _ := os.ReadFile(file.Name())
		_, _ = fmt.Sscan(string(raw), &running, &pid)
		if name != "start" || running != name || pid <= 0 || time.Now().After(deadline) {
			_ = file.Close()
			return nil, fmt.Errorf("make %s is running in this checkout (%s): stop it first with Ctrl+C", running, dir)
		}
		if pid != asked {
			say("dev", "stopping the make start that runs")
			asked = pid
			_ = syscall.Kill(pid, syscall.SIGTERM) // one that does not stop meets the deadline
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	if err := os.WriteFile(file.Name(), []byte(fmt.Sprintln(name, os.Getpid())), 0o600); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// reset deletes the data. The certificates stay: whoever trusts the development authority goes on doing so, and a public
// issuer gives only a few certificates a week for the same names.
func reset(ctx context.Context, dir string) error {
	lock, err := hold(ctx, dir, "dev-reset")
	if err != nil {
		return err
	}
	defer lock.Close()
	removeContainers(ctx, dir)
	if err := closeWay(ctx, dir); err != nil {
		return err
	}
	if a, err := readAccounts(dir); err == nil && a.Database != "" {
		store, err := db.Open(databaseConfig(a.Database))
		if err != nil {
			return err
		}
		defer store.Close()
		if _, err := store.SQL().ExecContext(ctx, `DROP SCHEMA IF EXISTS paperboat CASCADE`); err != nil {
			return fmt.Errorf("empty the database of PAPERBOAT_DEV_DATABASE: %w", err)
		}
		if err := dropTrackerDatabase(ctx, store); err != nil {
			return fmt.Errorf("delete the error tracker's database beside PAPERBOAT_DEV_DATABASE: %w", err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != "certificates" && entry.Name() != "lock" {
			if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	fmt.Println("The development data is gone. make dev or make start starts anew.")
	return nil
}

// lines calls each for every line of file; a file that is not there has none.
func lines(path string, each func(string)) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	for scanner := bufio.NewScanner(file); scanner.Scan(); {
		each(scanner.Text())
	}
}
