package tailnet

import (
	"errors"
	"fmt"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestRelayRefusedReadCauseReachesTelemetryNotErrorsIs(t *testing.T) {
	cause := fmt.Errorf("relay read: %w", syscall.ECONNREFUSED)
	err := error(relayRefusedRead{cause: cause})
	if errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatal("magicsock must not see the cause through errors.Is")
	}
	if got := reporting.Project(err, reporting.Options{}); got.Cause != "connection_refused" {
		t.Fatalf("Project = %+v, want connection_refused", got)
	}
	if (relayRefusedRead{}).Error() == "" {
		t.Fatal("nil cause must not panic")
	}
}
