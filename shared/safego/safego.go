// Package safego gets a panic in a long-lived goroutine to the process's error reporter before the panic takes the
// process down, which it still does: the same panic value, the stack of the panic, exit status 2.
//
// A goroutine opts in with `defer safego.Report()` as its first statement. A process opts in with SetReporter, and
// its main calls Hold before it exits. Without a reporter, Report leaves a panic untouched.
package safego

import (
	"context"
	"sync/atomic"
	"time"
)

// flushLimit bounds how long reporting may delay the crash.
const flushLimit = 2 * time.Second

type hooks struct {
	capture func()
	flush   func(context.Context)
}

var (
	installed atomic.Pointer[hooks]
	crashing  atomic.Bool
)

// SetReporter installs the process's reporter. capture records the panic; it runs on the panicking goroutine, so the
// stack it takes is the panic's, and it is not given the panic value. flush sends what was captured before ctx ends.
func SetReporter(capture func(), flush func(ctx context.Context)) {
	installed.Store(&hooks{capture: capture, flush: flush})
}

// Report must itself be the deferred call. It reports the goroutine's panic and panics again with the same value.
func Report() {
	hook := installed.Load()
	if hook == nil {
		return // no recover: the panic goes on exactly as it would have
	}
	value := recover()
	if value == nil {
		return
	}
	crashing.Store(true)
	report(hook, value)
	panic(value)
}

func report(hook *hooks, value any) {
	// A reporter that hangs must not keep a broken process running.
	watchdog := time.AfterFunc(flushLimit+time.Second, func() { panic(value) })
	defer watchdog.Stop()
	quietly(hook.capture)
	ctx, cancel := context.WithTimeout(context.Background(), flushLimit)
	defer cancel()
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		quietly(func() { hook.flush(ctx) })
	}()
	select {
	case <-flushed:
	case <-ctx.Done():
	}
}

// quietly runs a reporter step; a reporter that panics must not replace the panic being reported.
func quietly(step func()) {
	defer func() { _ = recover() }()
	step()
}

// Hold never returns while a panic is being reported. The panicking goroutine has run its own deferred calls by
// then, which may have told the rest of the process that it finished: without Hold, main could exit successfully
// before the panic is raised again.
func Hold() {
	if crashing.Load() {
		select {}
	}
}
