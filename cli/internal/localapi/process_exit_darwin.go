//go:build darwin

package localapi

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

const darwinProcessZombie = 5

// watchProcessExit closes the returned channel once pid exits (or is already gone). The kernel reports the exit
// through a kqueue EVFILT_PROC/NOTE_EXIT event, so a dead client is noticed at once rather than at the next sysctl
// poll; the poll is kept only as a fallback when kqueue cannot be used.
func watchProcessExit(pid int) (<-chan struct{}, func()) {
	done := make(chan struct{})
	if pid <= 0 {
		return done, func() {}
	}
	process, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		close(done)
		return done, func() {}
	}
	started := process.Proc.P_starttime
	kq, err := unix.Kqueue()
	if err == nil {
		unix.CloseOnExec(kq)
		changes := []unix.Kevent_t{
			{Ident: uint64(pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD | unix.EV_ONESHOT, Fflags: unix.NOTE_EXIT},
			{Ident: 0, Filter: unix.EVFILT_USER, Flags: unix.EV_ADD | unix.EV_CLEAR},
		}
		if _, err = keventRetry(kq, changes, nil); errors.Is(err, unix.ESRCH) {
			unix.Close(kq)
			close(done)
			return done, func() {}
		}
		if err != nil {
			unix.Close(kq)
		}
	}
	// The registration (or the poll's first tick) is checked against the snapshot: a process that became a zombie
	// before NOTE_EXIT was registered, or a PID reused by another process, counts as exited.
	if processGone(pid, started) {
		if err == nil {
			unix.Close(kq)
		}
		close(done)
		return done, func() {}
	}
	if err != nil {
		return pollProcessExit(pid, started, done)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		events := make([]unix.Kevent_t, 1)
		for {
			count, waitErr := keventRetry(kq, nil, events)
			if waitErr != nil {
				// Unexpected: keep watching by polling rather than ending a live client's stream.
				pollUntil(ctx, pid, started, done)
				return
			}
			if count == 0 {
				continue
			}
			if events[0].Filter == unix.EVFILT_USER {
				return
			}
			if events[0].Filter == unix.EVFILT_PROC {
				close(done)
				return
			}
		}
	}()
	return done, func() {
		cancel()
		trigger := []unix.Kevent_t{{Ident: 0, Filter: unix.EVFILT_USER, Fflags: unix.NOTE_TRIGGER}}
		_, _ = keventRetry(kq, trigger, nil)
		<-stopped
		// Closed only here, after the goroutine stopped: the trigger above never reaches a reused descriptor.
		unix.Close(kq)
	}
}

func keventRetry(kq int, changes, events []unix.Kevent_t) (int, error) {
	for {
		count, err := unix.Kevent(kq, changes, events, nil)
		if !errors.Is(err, unix.EINTR) {
			return count, err
		}
	}
}

func processGone(pid int, started unix.Timeval) bool {
	current, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err != nil || current.Proc.P_starttime != started || current.Proc.P_stat == darwinProcessZombie
}

func pollProcessExit(pid int, started unix.Timeval, done chan struct{}) (<-chan struct{}, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		pollUntil(ctx, pid, started, done)
	}()
	return done, func() { cancel(); <-stopped }
}

func pollUntil(ctx context.Context, pid int, started unix.Timeval, done chan struct{}) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if processGone(pid, started) {
				close(done)
				return
			}
		}
	}
}
