//go:build darwin || linux

package hostruntimecmd

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
)

const (
	// daemonUnit is the routing daemon's system unit.
	daemonUnit = "paperboatd.service"
	// handoverReadyWait bounds the custody holder's export of the running daemon's vaults.
	handoverReadyWait = 15 * time.Second
	// handoverStopWait bounds the daemon's graceful stop: its forward drain (10 s) and cleanup (~16 s).
	handoverStopWait = 45 * time.Second
	// handoverHoldLimit ends a custody holder that was never released (the updater died): a whole update
	// (guard, carrier handover, hostd) finishes well inside it.
	handoverHoldLimit = 15 * time.Minute
	// handoverImportWait bounds the wait for the holder to give the vaults to the started daemon.
	handoverImportWait = 40 * time.Second
)

// handoverSystemctl runs one systemctl command; a variable for tests.
var handoverSystemctl = func(ctx context.Context, args ...string) error {
	_, err := service.ExecRunner{}.Output(ctx, "systemctl", args...)
	return err
}

// handoverSupported reports whether this updater can keep the daemon's unit stopped across the guard restart:
// root on systemd. Elsewhere the daemon is restarted as before.
var handoverSupported = func() bool {
	return runtime.GOOS == "linux" && os.Geteuid() == 0
}

// Drain hands the running routing daemon over before the machine guard restarts. A custody holder, run as the
// enrolled user, exports the daemon's unlocked vaults; then the unit is stopped (SIGTERM: the daemon lets open
// local forwards finish, bounded, and exits 0). The returned handover starts it again and gives the vaults back.
func (p *unixUpdateParticipants) Drain(ctx context.Context) (updated.UnixDaemonHandover, error) {
	if !handoverSupported() {
		return nil, nil
	}
	activeCtx, cancel := context.WithTimeout(ctx, updateProbeTimeout)
	active := handoverSystemctl(activeCtx, "is-active", "--quiet", daemonUnit) == nil
	cancel()
	if !active {
		return nil, nil
	}
	// The holder outlives this call (it gives the vaults to the started daemon), so it has its own lifetime.
	holdCtx, release := context.WithTimeout(context.WithoutCancel(ctx), handoverHoldLimit)
	command, err := p.command(holdCtx, "--hold-custody")
	if err != nil {
		release()
		return nil, err
	}
	stdin, err := command.StdinPipe()
	if err != nil {
		release()
		return nil, err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		release()
		return nil, err
	}
	command.Stderr = io.Discard
	if err := command.Start(); err != nil {
		release()
		return nil, err
	}
	handover := &unixDaemonHandover{stdin: stdin, release: release, done: make(chan error, 1)}
	ready := make(chan bool, 1)
	go func() {
		line, _ := bufio.NewReader(io.LimitReader(stdout, 64)).ReadString('\n')
		ready <- strings.TrimSpace(line) == "ready"
		_, _ = io.Copy(io.Discard, io.LimitReader(stdout, 4<<10))
		handover.done <- command.Wait()
	}()
	select {
	case ok := <-ready:
		if !ok {
			return nil, errors.Join(errors.New("the daemon's vault custody holder did not start"), handover.abort())
		}
	case <-time.After(handoverReadyWait):
		return nil, errors.Join(errors.New("the daemon's vault custody holder did not answer"), handover.abort())
	case <-ctx.Done():
		return nil, errors.Join(ctx.Err(), handover.abort())
	}
	stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), handoverStopWait)
	defer cancelStop()
	if err := handoverSystemctl(stopCtx, "stop", daemonUnit); err != nil {
		// The daemon may still run: the holder gives the vaults back to it, and the update restarts it later as
		// before.
		return nil, errors.Join(errors.New("the Paperboat daemon could not be stopped for the update"), err, handover.finish(context.WithoutCancel(ctx)))
	}
	return handover, nil
}

type unixDaemonHandover struct {
	once    sync.Once
	stdin   io.WriteCloser
	release context.CancelFunc
	done    chan error
	err     error
}

// Start starts the daemon unit (on the binary installed by now) and releases the holder, which gives the held
// vaults to it. Later calls return the first result.
func (h *unixDaemonHandover) Start(ctx context.Context) error {
	h.once.Do(func() {
		startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), handoverStopWait)
		defer cancel()
		startErr := handoverSystemctl(startCtx, "start", daemonUnit)
		if startErr != nil {
			startErr = errors.Join(errors.New("the Paperboat daemon could not be started after the update handover; run sudo pb service start"), startErr)
		}
		h.err = errors.Join(startErr, h.finish(ctx))
	})
	return h.err
}

// finish closes the holder's input (it then imports into the running daemon) and waits for it, bounded. The
// holder's own failure only loses the vault unlocks, as a restart without a handover does, so it is not an error.
func (h *unixDaemonHandover) finish(context.Context) error {
	_ = h.stdin.Close()
	select {
	case <-h.done:
	case <-time.After(handoverImportWait):
	}
	h.release()
	return nil
}

// abort ends a holder that never got to hold anything.
func (h *unixDaemonHandover) abort() error {
	h.release()
	_ = h.stdin.Close()
	select {
	case <-h.done:
	case <-time.After(time.Second):
	}
	return nil
}
