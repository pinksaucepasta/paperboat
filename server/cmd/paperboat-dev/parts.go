package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// output puts the part's name in front of every line and keeps the lines of the parts whole.
type output struct {
	mu   sync.Mutex
	name string
	rest []byte
}

var terminal sync.Mutex

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.rest = append(o.rest, p...)
	for {
		line, rest, found := bytes.Cut(o.rest, []byte("\n"))
		if !found {
			return len(p), nil
		}
		terminal.Lock()
		fmt.Printf("%-8s | %s\n", o.name, line)
		terminal.Unlock()
		o.rest = rest
	}
}

func say(name, format string, values ...any) {
	fmt.Fprintf(&output{name: name}, format+"\n", values...)
}

// part is one running program. It is started again when it ends by itself, with growing pauses.
type part struct {
	name    string
	command func() *exec.Cmd
	ending  syscall.Signal // what asks it to stop
	cancel  context.CancelFunc
	again   chan struct{}
	done    chan struct{}
}

// stopWithin is how long a part may take to stop before it is killed.
const stopWithin = 20 * time.Second

func start(ctx context.Context, name string, ending syscall.Signal, command func() *exec.Cmd) *part {
	ctx, cancel := context.WithCancel(ctx)
	p := &part{name: name, command: command, ending: ending, cancel: cancel, again: make(chan struct{}, 1), done: make(chan struct{})}
	go func() { defer safego.Report(); defer close(p.done); p.run(ctx) }()
	return p
}

// restart runs the part's program anew, also one that waits after it ended.
func (p *part) restart() {
	select {
	case p.again <- struct{}{}:
	default:
	}
}

func (p *part) stop() {
	p.cancel()
	<-p.done
}

func (p *part) run(ctx context.Context) {
	out := &output{name: p.name}
	for pause := time.Second; ctx.Err() == nil; {
		cmd := p.command()
		cmd.Stdout, cmd.Stderr = out, out
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // Ctrl+C reaches only us; we stop the parts in order
		cmd.WaitDelay = time.Second
		began, exited := time.Now(), make(chan error, 1)
		err := cmd.Start()
		if err == nil {
			go func() { defer safego.Report(); exited <- cmd.Wait() }()
			select {
			case err = <-exited:
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // what it left behind
			case <-p.again:
				p.end(cmd, exited)
				continue
			case <-ctx.Done():
				p.end(cmd, exited)
				return
			}
		}
		if time.Since(began) > time.Minute {
			pause = time.Second
		}
		fmt.Fprintf(out, "ended (%v), starting again in %s\n", err, pause)
		select {
		case <-ctx.Done():
		case <-p.again:
		case <-time.After(pause):
		}
		pause = min(2*pause, 30*time.Second)
	}
}

func (p *part) end(cmd *exec.Cmd, exited <-chan error) {
	_ = syscall.Kill(-cmd.Process.Pid, p.ending)
	select {
	case <-exited:
	case <-time.After(stopWithin):
		say(p.name, "did not stop within %s and is killed", stopWithin)
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// await calls try until it succeeds, for at most bound.
func await(ctx context.Context, bound time.Duration, what string, try func() error) error {
	for deadline := time.Now().Add(bound); ; {
		err := try()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: not within %s: %w", what, bound, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// container is the name of this checkout's container for a part.
func container(dir, name string) string {
	sum := sha256.Sum256([]byte(dir))
	return "paperboat-dev-" + hex.EncodeToString(sum[:4]) + "-" + name
}

func removeContainers(ctx context.Context, dir string) {
	if _, err := exec.LookPath("docker"); err != nil {
		return
	}
	removeServices(ctx, dir)
	for _, name := range []string{"node", "database"} {
		// Its only failure that matters, a container that stays, shows up as a taken port.
		_ = exec.CommandContext(ctx, "docker", "rm", "-f", container(dir, name)).Run()
	}
}

// fingerprint of a program's file; empty when there is none.
func fingerprint(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return ""
	}
	return hex.EncodeToString(sum.Sum(nil))
}
