package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// errForegroundDaemonIsPID1 refuses an uninstall in a container whose main process is pb: stopping it ends the
// container, and the files are the image's.
var errForegroundDaemonIsPID1 = errors.New("pb is this container's main process; stop the container or remove pb from the image instead")

// foregroundDaemon is a running `pb daemon --foreground` of this user: one the user (or a harness) started in a
// terminal, which nothing else records. A running daemon rewrites its state while uninstall removes it.
type foregroundDaemon struct{ pid, pgid int }

// isForegroundDaemon reports whether a process's command line is `pb daemon --foreground`.
func isForegroundDaemon(cmdline []byte) bool {
	arguments := bytes.Split(bytes.TrimRight(cmdline, "\x00"), []byte{0})
	if len(arguments) < 2 || filepath.Base(string(arguments[0])) != "pb" || string(arguments[1]) != "daemon" {
		return false
	}
	for _, argument := range arguments[2:] {
		if string(argument) == "--foreground" {
			return true
		}
	}
	return false
}

// listForegroundDaemons finds this user's `pb daemon --foreground` processes, other than this one.
var listForegroundDaemons = func() []foregroundDaemon {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	uid, self := os.Getuid(), os.Getpid()
	var found []foregroundDaemon
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self {
			continue
		}
		info, err := os.Stat(filepath.Join("/proc", entry.Name()))
		if err != nil {
			continue
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != uid {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil || !isForegroundDaemon(cmdline) {
			continue
		}
		pgid, err := syscall.Getpgid(pid)
		if err != nil {
			continue
		}
		found = append(found, foregroundDaemon{pid: pid, pgid: pgid})
	}
	return found
}

// foregroundDaemonStopLimit bounds waiting for a stopped daemon's process group.
var foregroundDaemonStopLimit = 10 * time.Second

// refuseForegroundDaemonAsPID1 is checked before anything is removed.
func refuseForegroundDaemonAsPID1() error {
	for _, daemon := range listForegroundDaemons() {
		if daemon.pid == 1 {
			return errForegroundDaemonIsPID1
		}
	}
	return nil
}

// stopForegroundDaemons stops every running `pb daemon --foreground` of this user with its process group (hostd, its
// worker, the session owner), SIGTERM first and SIGKILL after the bound.
func stopForegroundDaemons(ctx context.Context) error {
	ownGroup := syscall.Getpgrp()
	for _, daemon := range listForegroundDaemons() {
		target := -daemon.pgid
		if daemon.pgid == ownGroup || daemon.pgid <= 1 {
			target = daemon.pid // never signal this command's own group
		}
		if err := syscall.Kill(target, syscall.SIGTERM); errors.Is(err, syscall.ESRCH) {
			continue
		}
		deadline := time.Now().Add(foregroundDaemonStopLimit)
		for time.Now().Before(deadline) && !errors.Is(syscall.Kill(target, 0), syscall.ESRCH) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
		if !errors.Is(syscall.Kill(target, 0), syscall.ESRCH) {
			_ = syscall.Kill(target, syscall.SIGKILL)
		}
	}
	return nil
}
