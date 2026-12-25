package selfhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// RuntimeLauncher runs exactly one selected component until it exits or ctx is
// canceled. Implementations own readiness and bounded cleanup of their runtime
// (including containers); they must finish cleanup before Run returns. Generated
// state paths must be mounted at the same absolute paths inside containers.
// The installation remains the sole enrollment and certificate owner.
type RuntimeLauncher interface {
	Validate(context.Context, string, string) error
	Run(context.Context, string, string, io.Writer) error
}

// RunWithLauncher lets pbh use its Docker lifecycle without a second supervisor.
// All components are validated before any is launched; crashes and certificate
// replacement use the same cancellation, drain and restart path. roles says
// that SetRoles changed what the installation runs (nil: it never does).
func RunWithLauncher(ctx context.Context, dir string, launcher RuntimeLauncher, output io.Writer, roles <-chan struct{}, observe func(context.Context, string, error)) error {
	if launcher == nil {
		return errors.New("runtime launcher is required")
	}
	ticker := time.NewTicker(certificateCheckInterval)
	defer ticker.Stop()
	return runWithLauncher(ctx, dir, launcher, output, ticker.C, roles, listenTCP, observe)
}

// children are the running components of one installation, by state directory.
type children struct {
	launcher RuntimeLauncher
	output   io.Writer
	observe  func(context.Context, string, error)
	running  map[string]*child
}

type child struct {
	cancel context.CancelFunc
	done   chan struct{}
	args   string // the runtime arguments and the usage key it was started with
}

// follow makes the running components the ones the installation runs now. A component whose arguments or usage key changed is restarted,
// with all of them every one is. What ends has ended before anything starts: the edge and the relay take public 443 over
// from each other.
func (c *children) follow(ctx context.Context, dir string, all bool) error {
	ready, err := RuntimeReady(dir)
	if err != nil || !ready {
		return err
	}
	dirs, err := ComponentDirectories(dir)
	if err != nil {
		return err
	}
	want := map[string]string{}
	for _, componentDir := range dirs {
		args, err := os.ReadFile(filepath.Join(componentDir, "runtime.args"))
		if err == nil {
			var usageKey []byte // the edge reads it once, at its start; a relay has none
			if usageKey, err = os.ReadFile(filepath.Join(componentDir, "usage.key")); errors.Is(err, os.ErrNotExist) {
				err = nil
			}
			args = append(args, usageKey...)
		}
		if err == nil {
			err = c.launcher.Validate(ctx, filepath.Base(componentDir), componentDir)
		}
		if err != nil {
			return fmt.Errorf("prepare %s runtime: %w", filepath.Base(componentDir), err)
		}
		want[componentDir] = string(args)
	}
	c.stop(func(componentDir string, running *child) bool {
		args, wanted := want[componentDir]
		return all || !wanted || args != running.args
	})
	for _, componentDir := range dirs {
		if c.running[componentDir] != nil {
			continue
		}
		childContext, cancel := context.WithCancel(ctx)
		started := &child{cancel: cancel, done: make(chan struct{}), args: want[componentDir]}
		c.running[componentDir] = started
		go func() {
			defer safego.Report()
			defer close(started.done)
			supervise(childContext, c.launcher, filepath.Base(componentDir), componentDir, c.output, c.observe)
		}()
	}
	return nil
}

// stop ends the components that ending picks and waits for them.
func (c *children) stop(ending func(dir string, running *child) bool) {
	var stopped []*child
	for dir, running := range c.running {
		if ending(dir, running) {
			running.cancel()
			stopped = append(stopped, running)
			delete(c.running, dir)
		}
	}
	for _, running := range stopped {
		<-running.done
	}
}

func runWithLauncher(ctx context.Context, dir string, launcher RuntimeLauncher, output io.Writer, renewals <-chan time.Time, roles <-chan struct{}, listen func(string) (net.Listener, error), observe func(context.Context, string, error)) error {
	components := &children{launcher: launcher, output: &synchronizedWriter{writer: output}, observe: observe, running: map[string]*child{}}
	output = components.output
	defer components.stop(func(string, *child) bool { return true })
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // before the wait above
	wake := make(chan struct{}, 1)
	notify := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	if _, err := RenewCertificate(dir, time.Now()); err != nil {
		return fmt.Errorf("prepare installation TLS certificate: %w", err)
	}
	// renewAll renews the installation's own certificate when due and restarts the components so they load it; a
	// failed renewal keeps the current certificate and is retried at the next check.
	renewAll := func(now time.Time) error {
		renewed, err := RenewCertificate(dir, now)
		if err != nil {
			if observe != nil {
				observe(ctx, "selfhost_certificate", err)
			}
			fmt.Fprintln(output, "Infrastructure certificate renewal unavailable; existing certificate retained; retry scheduled.")
		}
		if !renewed {
			return nil
		}
		fmt.Fprintln(output, "Infrastructure certificate renewed; runtime components restarted with the same TLS identity.")
		return components.follow(ctx, dir, true)
	}
	serverDone := make(chan error, 1)
	go func() { defer safego.Report(); serverDone <- serve(ctx, dir, listen, notify, observe) }()
	for {
		var err error
		select {
		case err := <-serverDone:
			return err
		case <-wake:
			// The claim, or a claim retry that rebuilt the runtime on rotated trust documents: run every component on it.
			err = components.follow(ctx, dir, true)
		case <-roles:
			err = components.follow(ctx, dir, false)
		case now := <-renewals:
			err = renewAll(now)
		case <-ctx.Done():
			return <-serverDone
		}
		if err != nil {
			cancel()
			<-serverDone
			return err
		}
	}
}
func supervise(ctx context.Context, launcher RuntimeLauncher, capability, dir string, output io.Writer, observe func(context.Context, string, error)) {
	delay := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		// A child up for a minute ends its failure streak (observe with no error); an exit after that starts a new one.
		var up *time.Timer
		if observe != nil {
			up = time.AfterFunc(time.Minute, func() {
				if ctx.Err() == nil {
					observe(ctx, "selfhost_child", nil)
				}
			})
		}
		err := launcher.Run(ctx, capability, dir, output)
		if up != nil {
			up.Stop()
		}
		if ctx.Err() != nil {
			return
		}
		fmt.Fprintf(output, "%s stopped; restarting in %s\n", capability, delay)
		if observe != nil && err != nil {
			observe(ctx, "selfhost_child", err)
		}
		if time.Since(started) > time.Minute {
			delay = time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if delay < 30*time.Second {
			delay *= 2
			if delay > 30*time.Second {
				delay = 30 * time.Second
			}
		}
	}
}

// Component stdout/stderr may be copied concurrently by os/exec.
type synchronizedWriter struct {
	mutex  sync.Mutex
	writer io.Writer
}

func (w *synchronizedWriter) Write(p []byte) (int, error) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	return w.writer.Write(p)
}
