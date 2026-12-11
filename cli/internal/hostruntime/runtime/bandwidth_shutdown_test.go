package runtime

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/bandwidth"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

type refusingUsageSink struct{ err error }

func (refusingUsageSink) ReportNativeFlows(context.Context, nativeflow.Batch) (nativeflow.Receipt, error) {
	return nativeflow.Receipt{}, nil
}

func (s refusingUsageSink) ReportNativeUsage(context.Context, []api.NativeUsageReport, int64, int64, bool) error {
	return s.err
}

// GO-51/GO-4H: the final eager report failing on the network (socket refused, control-plane deadline) lost nothing
// (counters persist first) but failed daemon shutdown and became a Sentry error.
func TestHostBandwidthShutdownIgnoresControlRequestFailure(t *testing.T) {
	for _, cause := range []error{&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("forbidden")}, context.DeadlineExceeded} {
		recorder, err := bandwidth.Open(filepath.Join(t.TempDir(), "usage.json"), refusingUsageSink{cause}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := (&hostBandwidthService{recorder: recorder}).Shutdown(t.Context()); err != nil {
			t.Fatalf("shutdown with %v: %v", cause, err)
		}
	}
}

// Storage failures are real faults and still fail shutdown.
func TestHostBandwidthShutdownKeepsStorageFailure(t *testing.T) {
	dir := t.TempDir()
	recorder, err := bandwidth.Open(filepath.Join(dir, "usage.json"), refusingUsageSink{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := (&hostBandwidthService{recorder: recorder}).Shutdown(t.Context()); err == nil {
		t.Fatal("a storage failure was swallowed")
	}
}
