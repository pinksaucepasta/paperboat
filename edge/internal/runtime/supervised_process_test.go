package runtime

import (
	"context"
	"os"
	"testing"
	"time"
)

// newTestSupervisedProcess builds a SupervisedProcess directly (its
// constructor was deleted as dead) with the same spec validation.
func newTestSupervisedProcess(t *testing.T, spec ProcessSpec) *SupervisedProcess {
	t.Helper()
	if _, err := NewProcess(spec); err != nil {
		t.Fatal(err)
	}
	if spec.RestartLimit > 0 && (spec.RestartBackoff <= 0 || spec.RestartMaxWait < spec.RestartBackoff) {
		t.Fatal(ErrProcessInvalid)
	}
	return &SupervisedProcess{spec: spec, done: make(chan struct{}), wake: make(chan struct{})}
}

// supervisedRunning mirrors the deleted SupervisedProcess.Running via its fields.
func supervisedRunning(p *SupervisedProcess) bool {
	select {
	case <-p.Done():
		return false
	default:
	}
	p.mu.Lock()
	child, stopping := p.current, p.stopping
	p.mu.Unlock()
	return !stopping && child != nil && processRunning(child)
}

func supervisedErr(p *SupervisedProcess) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

func TestSupervisedProcessRestartsThenRecovers(t *testing.T) {
	marker := t.TempDir() + "/started"
	process := newTestSupervisedProcess(t, ProcessSpec{
		Name: "recover", Path: os.Args[0], Args: []string{"-test.run=TestProcessHelper", "--", "recover"},
		Env:            append(os.Environ(), "PAPERBOAT_PROCESS_HELPER=1", "PAPERBOAT_RECOVERY_MARKER="+marker),
		MaxOutputBytes: 1024, RestartLimit: 2, RestartBackoff: 10 * time.Millisecond, RestartMaxWait: 20 * time.Millisecond,
	})
	if err := process.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !supervisedRunning(process) || func() bool { _, err := os.Stat(marker); return err != nil }() {
		if time.Now().After(deadline) {
			t.Fatal("replacement child did not become healthy")
		}
		time.Sleep(10 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := process.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestSupervisedProcessExhaustsBoundedRestarts(t *testing.T) {
	process := newTestSupervisedProcess(t, ProcessSpec{
		Name: "exit", Path: os.Args[0], Args: []string{"-test.run=TestProcessHelper", "--", "exit"},
		Env: append(os.Environ(), "PAPERBOAT_PROCESS_HELPER=1"), MaxOutputBytes: 1024,
		RestartLimit: 2, RestartBackoff: time.Millisecond, RestartMaxWait: 2 * time.Millisecond,
	})
	if err := process.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-process.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("restart budget did not terminate")
	}
	if supervisedErr(process) == nil {
		t.Fatal("restart exhaustion did not surface an error")
	}
}

func TestSupervisedProcessShutdownDuringRestartBackoff(t *testing.T) {
	process := newTestSupervisedProcess(t, ProcessSpec{
		Name: "exit", Path: os.Args[0], Args: []string{"-test.run=TestProcessHelper", "--", "exit"},
		Env: append(os.Environ(), "PAPERBOAT_PROCESS_HELPER=1"), MaxOutputBytes: 1024,
		RestartLimit: 3, RestartBackoff: time.Hour, RestartMaxWait: time.Hour,
	})
	if err := process.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for supervisedRunning(process) {
		if time.Now().After(deadline) {
			t.Fatal("child did not exit")
		}
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := process.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-process.Done():
	default:
		t.Fatal("shutdown returned before supervisor stopped")
	}
}
