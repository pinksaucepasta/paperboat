//go:build windows

package hostinstall

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// The service-start wait that ends without paperboatd answering names the Paperboat service, how long
// it waited and what to run, not a bare deadline.
func TestWaitWindowsLocalDaemonReadyNamesAMissingDaemon(t *testing.T) {
	probe, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, err := adminapi.Call(probe, adminapi.Request{Op: adminapi.OpStatus})
	cancel()
	if err == nil {
		t.Skip("a Paperboat service answers on this computer")
	}
	if !errors.Is(err, adminapi.ErrUnavailable) {
		t.Fatalf("probing the Paperboat service failed unexpectedly: %v", err)
	}
	started := time.Now()
	err = waitServiceAnswers(context.Background(), 1500*time.Millisecond)
	if err == nil || !errors.Is(err, adminapi.ErrUnavailable) ||
		!strings.Contains(err.Error(), "the Paperboat service did not answer within") ||
		!strings.Contains(err.Error(), "run `pb doctor`") {
		t.Fatalf("wait error does not name the missing service: %v", err)
	}
	if time.Since(started) > 10*time.Second {
		t.Fatalf("the wait ran %v past its 1.5 s bound", time.Since(started))
	}
}
