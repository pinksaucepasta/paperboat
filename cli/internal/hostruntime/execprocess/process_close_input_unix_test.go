//go:build darwin || linux

package execprocess

import (
	"context"
	"testing"
)

// `pb exec -- true` can exit before the client's stdin EOF arrives; os/exec's Wait has then already
// closed the stdin pipe, and a failing second Close must not end the exec stream,
// so the CLI reattached and the call took 1.3 s more.
func TestPipeProcessCloseInputAfterExitSucceeds(t *testing.T) {
	process, err := newProcess(processConfig{Request: Request{Argv: []string{"true"}, CWD: t.TempDir()}, BaseEnvironment: []string{"PATH=/usr/bin:/bin"}, ChunkBytes: 1024, Output: func(string, []byte) {}})
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := process.CloseInput(); err != nil {
		t.Fatalf("CloseInput after exit = %v, want nil", err)
	}
}
