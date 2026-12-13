//go:build darwin || linux

package localapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// A Run that cannot bind its socket fails with the listen cause preserved
// through Unwrap, classified as listener_bind / local_gateway_failed for
// fault projection.
func TestCovR2LocalapiServerRunListenerFailureClassifiesAsListenerBind(t *testing.T) {
	socket := filepath.Join(localAPITestDir(t), "api.sock")
	occupier, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = occupier.Close() })
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Timeout: time.Second, Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil })})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = server.Run(ctx)
	if err == nil {
		t.Fatal("Run succeeded on an occupied socket path")
	}
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("Run error %v does not unwrap to ErrAlreadyRunning", err)
	}
	var failure localListenerFailure
	if !errors.As(err, &failure) {
		t.Fatalf("Run error %T is not a localListenerFailure", err)
	}
	if !errors.Is(failure.cause, ErrAlreadyRunning) {
		t.Fatalf("listener failure cause=%v, want ErrAlreadyRunning", failure.cause)
	}
	staged, ok := err.(interface{ DiagnosticStage() string })
	if !ok {
		t.Fatalf("Run error %T has no DiagnosticStage", err)
	}
	if got := staged.DiagnosticStage(); got != "listener_bind" {
		t.Fatalf("DiagnosticStage()=%q, want %q", got, "listener_bind")
	}
	coded, ok := err.(interface{ DiagnosticCode() string })
	if !ok {
		t.Fatalf("Run error %T has no DiagnosticCode", err)
	}
	if got := coded.DiagnosticCode(); got != "local_gateway_failed" {
		t.Fatalf("DiagnosticCode()=%q, want %q", got, "local_gateway_failed")
	}
}

// The http.Server error log records one fixed local_gateway_failed fault and
// never the (possibly private) log content it was handed.
func TestCovR2LocalapiLocalServerLogWriteReportsAFixedFaultWithoutTheLogContent(t *testing.T) {
	var faults []errorreport.Fault
	restore := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) { faults = append(faults, fault) })
	defer restore()
	secret := "timeout invalid connection refused"
	content := []byte("http: panic serving " + secret + " private-request-data\n")
	writer := localServerLog{ctx: context.Background()}
	n, err := writer.Write(content)
	if err != nil {
		t.Fatalf("Write err=%v, want nil", err)
	}
	if n != len(content) {
		t.Fatalf("Write n=%d, want %d", n, len(content))
	}
	if len(faults) != 1 {
		t.Fatalf("faults=%#v, want exactly one fault", faults)
	}
	fault := faults[0]
	if fault.Code != "local_gateway_failed" || fault.Stage != "local_gateway" || fault.Component != "paperboat-daemon" || fault.Operation != "diagnostic" {
		t.Fatalf("fault=%#v", fault)
	}
	if fault.ErrorMessage != "local HTTP server failure" {
		t.Fatalf("fault ErrorMessage=%q, want the fixed server failure text", fault.ErrorMessage)
	}
	if rendered := fmt.Sprintf("%#v", faults); strings.Contains(rendered, secret) {
		t.Fatalf("fault contains the log content: %#v", faults)
	}
}
