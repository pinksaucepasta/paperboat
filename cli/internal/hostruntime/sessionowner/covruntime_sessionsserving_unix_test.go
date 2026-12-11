//go:build linux || darwin

package sessionowner

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

func covRuntimeSessionsDescriptor(t *testing.T, generation, endpoint string) Descriptor {
	t.Helper()
	descriptor := Descriptor{
		Schema:     Schema,
		Generation: generation,
		Instance:   "router-test-account",
		Source: installsource.Source{
			Version:      "test",
			Platform:     runtime.GOOS,
			Architecture: runtime.GOARCH,
			SHA256:       strings.Repeat("a", 64),
			Length:       1,
			Distribution: installsource.Custom,
		},
		Executable:  "/bin/sh",
		RuntimeRoot: t.TempDir(),
		Endpoint:    endpoint,
		UID:         os.Geteuid(),
		GID:         os.Getegid(),
		Workspace:   t.TempDir(),
		Shell:       "/bin/sh",
	}
	if err := descriptor.Validate(); err != nil {
		t.Fatalf("test descriptor: %v", err)
	}
	return descriptor
}

func TestCovRuntimeSessionsServingReportsOnlyALiveEndpoint(t *testing.T) {
	withSessionsState(t)
	generation := strings.Repeat("5", 32)
	endpoint := filepath.Join("/tmp", "pb-covserv-"+generation[:8]+".sock")
	_ = os.Remove(endpoint)
	t.Cleanup(func() { _ = os.Remove(endpoint) })

	if SessionsServing() {
		t.Fatal("no catalog reported serving")
	}

	descriptor := covRuntimeSessionsDescriptor(t, generation, endpoint)
	data, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(SessionsCatalogRoot(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(SessionsDescriptorPath(generation), data, 0o600); err != nil {
		t.Fatal(err)
	}

	listener, err := net.Listen("unix", endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if !SessionsServing() {
		_ = listener.Close()
		t.Fatal("published descriptor with a listening endpoint did not report serving")
	}
	unixListener, ok := listener.(*net.UnixListener)
	if !ok {
		_ = listener.Close()
		t.Fatalf("listener type %T, want *net.UnixListener", listener)
	}
	unixListener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(endpoint); err != nil {
		t.Fatalf("stale socket file missing after listener close: %v", err)
	}
	if SessionsServing() {
		t.Fatal("stale socket file of a dead owner reported serving")
	}

	// A descriptor under a non-generation catalog name is not an owner, even with a live endpoint.
	if err := os.Remove(SessionsDescriptorPath(generation)); err != nil {
		t.Fatal(err)
	}
	bogus := strings.Repeat("z", 32)
	if err := os.WriteFile(SessionsDescriptorPath(bogus), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(endpoint); err != nil {
		t.Fatal(err)
	}
	again, err := net.Listen("unix", endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if SessionsServing() {
		t.Fatal("descriptor under a non-generation name reported serving")
	}
}
