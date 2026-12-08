//go:build darwin || linux

package hostruntimecmd

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

type discardCloser struct{ io.Writer }

func (discardCloser) Close() error { return nil }

// GO-4D: a worker that dies between ready and active left hostd with a bare "runtime worker activation failed: EOF";
// the captured stderr tail must travel with it.
func TestActivateEOFCarriesWorkerStderr(t *testing.T) {
	stderr := &tailBuffer{limit: 2048}
	exited := make(chan struct{})
	// The stderr copy finishes only when the process is reaped, after stdout already reported EOF.
	go func() {
		time.Sleep(100 * time.Millisecond)
		stderr.Write([]byte("heartbeat refused: marker-4d\n"))
		close(exited)
	}()
	worker := &execWorker{control: discardCloser{io.Discard}, lines: bufio.NewReader(strings.NewReader("")), stderr: stderr, exited: exited, ready: hostdproto.Status{Epoch: 1, APIVersion: 1}}
	_, err := worker.Activate(t.Context())
	if !errors.Is(err, io.EOF) || !strings.Contains(err.Error(), "marker-4d") {
		t.Fatalf("Activate error = %v", err)
	}
}
