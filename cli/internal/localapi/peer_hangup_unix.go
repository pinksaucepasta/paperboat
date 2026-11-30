//go:build darwin || linux

package localapi

import (
	"context"
	"errors"
	"net"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"golang.org/x/sys/unix"
)

// A Unix socket is half-closed instead: the end of one direction is passed on (CloseWrite) and the other keeps
// flowing; watchPeerHangup's poll sees the full close.
const localCannotHalfClose = false

func watchPeerHangup(ctx context.Context, connection net.Conn, peer Peer, cancel context.CancelFunc) {
	systemConnection, ok := connection.(syscall.Conn)
	if !ok {
		cancel()
		errorreport.Current().ObserveFailure(ctx, "paperboatd", "peer_stream", "local_gateway", "local_gateway_failed", ErrInvalidConfig)
		return
	}
	raw, err := systemConnection.SyscallConn()
	if err != nil {
		cancel()
		errorreport.Current().ObserveFailure(ctx, "paperboatd", "peer_stream", "local_gateway", "local_gateway_failed", err)
		return
	}
	processExit, closeProcessExit := watchProcessExit(peer.PID)
	defer closeProcessExit()
	// The socket poll below also waits on this pipe, which becomes readable when the client process exits, so a
	// dead client ends its stream at once instead of after the current 250 ms poll.
	wakeFD, closeWake := processExitWakeFD(processExit)
	defer closeWake()
	for ctx.Err() == nil {
		select {
		case <-processExit:
			cancel()
			return
		default:
		}
		var count int
		var pollErr error
		var events int16
		controlErr := raw.Control(func(value uintptr) {
			// Retain the descriptor borrow throughout the bounded poll. A closed
			// descriptor cannot be reused by another connection during this wait.
			poll := []unix.PollFd{{Fd: int32(value), Events: unix.POLLHUP | unix.POLLERR}, {Fd: int32(wakeFD), Events: unix.POLLIN}}
			if wakeFD < 0 {
				poll = poll[:1]
			}
			count, pollErr = unix.Poll(poll, 250)
			events = poll[0].Revents
		})
		if controlErr != nil {
			cancel()
			if !normalPeerStreamTermination(controlErr) {
				errorreport.Current().ObserveFailure(ctx, "paperboatd", "peer_stream", "local_gateway", "local_gateway_failed", controlErr)
			}
			return
		}
		if errors.Is(pollErr, unix.EINTR) {
			continue
		}
		if pollErr != nil {
			cancel()
			errorreport.Current().ObserveFailure(ctx, "paperboatd", "peer_stream", "local_gateway", "local_gateway_failed", pollErr)
			return
		}
		if count > 0 && events&unix.POLLNVAL != 0 {
			cancel()
			errorreport.Current().ObserveFailure(ctx, "paperboatd", "peer_stream", "local_gateway", "local_gateway_failed", unix.EBADF)
			return
		}
		if count > 0 && events&(unix.POLLHUP|unix.POLLERR) != 0 {
			// macOS reports POLLHUP as soon as the client half-closes (shutdown(SHUT_WR) after its request): its
			// poll maps the read side's EOF to POLLHUP. The reply still has to flow back, so only a closed send side
			// (the client closed the whole socket) ends the stream. Linux reports POLLHUP only for that full close.
			hungUp, probeErr := sendSideClosed(raw)
			if probeErr != nil {
				cancel()
				if !normalPeerStreamTermination(probeErr) {
					errorreport.Current().ObserveFailure(ctx, "paperboatd", "peer_stream", "local_gateway", "local_gateway_failed", probeErr)
				}
				return
			}
			if hungUp {
				cancel()
				return
			}
			// Half-closed: the read-side poll now returns at once, so wait and probe the send side instead.
			for ctx.Err() == nil {
				select {
				case <-processExit:
					cancel()
					return
				case <-ctx.Done():
					return
				case <-time.After(250 * time.Millisecond):
				}
				if hungUp, probeErr = sendSideClosed(raw); probeErr != nil || hungUp {
					cancel()
					if probeErr != nil && !normalPeerStreamTermination(probeErr) {
						errorreport.Current().ObserveFailure(ctx, "paperboatd", "peer_stream", "local_gateway", "local_gateway_failed", probeErr)
					}
					return
				}
			}
			return
		}
	}
}

// sendSideClosed reports, without waiting, whether the socket can no longer be written: the peer closed the whole
// connection, not just its send side. Polling for POLLOUT alone registers only the send side on macOS.
func sendSideClosed(raw syscall.RawConn) (bool, error) {
	var events int16
	var pollErr error
	controlErr := raw.Control(func(value uintptr) {
		for {
			poll := []unix.PollFd{{Fd: int32(value), Events: unix.POLLOUT}}
			_, pollErr = unix.Poll(poll, 0)
			if !errors.Is(pollErr, unix.EINTR) {
				events = poll[0].Revents
				return
			}
		}
	})
	if controlErr != nil {
		return false, controlErr
	}
	if pollErr != nil {
		return false, pollErr
	}
	if events&unix.POLLNVAL != 0 {
		return false, unix.EBADF
	}
	return events&(unix.POLLHUP|unix.POLLERR) != 0, nil
}

// processExitWakeFD returns the read end of a pipe that becomes readable once processExit is closed, or -1 (and
// the caller relies on the channel alone) when no pipe can be made.
func processExitWakeFD(processExit <-chan struct{}) (int, func()) {
	var fds [2]int
	syscall.ForkLock.RLock()
	err := unix.Pipe(fds[:])
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return -1, func() {}
	}
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-processExit:
			_, _ = unix.Write(fds[1], []byte{0})
		case <-stop:
		}
	}()
	return fds[0], func() {
		close(stop)
		<-stopped
		unix.Close(fds[0])
		unix.Close(fds[1])
	}
}

func watchControlHangup(ctx context.Context, connection net.Conn, peer Peer, cancel context.CancelFunc) {
	watchPeerHangup(ctx, connection, peer, cancel)
}
