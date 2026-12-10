package runtime

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/bandwidth"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

type shutdownUsageSink struct {
	release chan struct{}
	mu      sync.Mutex
	reports []api.NativeUsageReport
}

func (*shutdownUsageSink) ReportNativeFlows(context.Context, nativeflow.Batch) (nativeflow.Receipt, error) {
	return nativeflow.Receipt{}, nil
}

func (s *shutdownUsageSink) ReportNativeUsage(ctx context.Context, reports []api.NativeUsageReport, _ int64, _ int64, _ bool) error {
	if s.release != nil {
		select {
		case <-s.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reports = append(s.reports, reports...)
	return nil
}
func TestCarrierShutdownCheckpointsUsageWithoutWaitingForControlPlane(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	sink := &shutdownUsageSink{release: make(chan struct{})}
	recorder, err := bandwidth.Open(path, sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	left, right := net.Pipe()
	metered := recorder.Wrap(left, bandwidth.Binding{AccessSessionID: "access", StreamID: "stream", Consumer: "terminal"}, func(string) bandwidth.Path { return bandwidth.Path{Mode: "direct"} })
	sent := make(chan error, 1)
	go func() { _, err := metered.Write([]byte("counted")); sent <- err }()
	if _, err := io.ReadFull(right, make([]byte, 7)); err != nil {
		t.Fatal(err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	metered.Close()
	right.Close()
	carrier := &ProductionCarrier{serving: &servingCarrier{peer: &productionNativePeerService{}, authorization: serviceGroup{}, usage: &hostBandwidthService{recorder: recorder}, unlock: func() error { return nil }}}
	done := make(chan error, 1)
	go func() { done <- carrier.Shutdown(t.Context()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
		close(sink.release)
	case <-time.After(500 * time.Millisecond):
		close(sink.release)
		<-done
		t.Fatal("carrier shutdown waited for control-plane usage upload")
	}
	// The next carrier must deliver the exact final bytes without marking a clean
	// restart incomplete, even though the old carrier did not wait for the server.
	nextSink := &shutdownUsageSink{}
	next, err := bandwidth.Open(path, nextSink, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Snapshot().Incomplete {
		t.Fatal("clean checkpoint was reported incomplete")
	}
	if err := next.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, r := range nextSink.reports {
		total += r.UploadBytes + r.DownloadBytes
	}
	if total != 7 {
		t.Fatalf("checkpoint lost final usage: bytes=%d", total)
	}
}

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
