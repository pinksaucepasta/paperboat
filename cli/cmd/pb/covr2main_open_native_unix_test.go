//go:build !windows

package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

// covR2MainFakeTransferDaemon serves file-transfer leases on a Unix socket: it records each lease
// request, answers with a lease handle, and reports when the client closes the control connection.
func covR2MainFakeTransferDaemon(t *testing.T) (*localapi.Client, <-chan localapi.FileTransferRequest, <-chan struct{}) {
	t.Helper()
	dir, err := os.MkdirTemp("", "covr2main")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	captured := make(chan localapi.FileTransferRequest, 4)
	controlClosed := make(chan struct{}, 1)
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go func(connection net.Conn) {
				defer connection.Close()
				_ = connection.SetDeadline(time.Now().Add(30 * time.Second))
				reader := bufio.NewReader(connection)
				request, err := http.ReadRequest(reader)
				if err != nil {
					return
				}
				body, err := io.ReadAll(io.LimitReader(request.Body, 1<<20))
				_ = request.Body.Close()
				if err != nil {
					return
				}
				var leaseRequest localapi.FileTransferRequest
				if json.Unmarshal(body, &leaseRequest) != nil {
					return
				}
				captured <- leaseRequest
				_, _ = io.WriteString(connection, "HTTP/1.1 200 OK\r\nX-Paperboat-Protocol: "+localapi.ProtocolV1+"\r\nX-Paperboat-Transfer-Handle: handle_test\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
				_, _ = io.Copy(io.Discard, reader)
				select {
				case controlClosed <- struct{}{}:
				default:
				}
			}(connection)
		}
	}()
	client, err := localapi.NewClient(socket, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return client, captured, controlClosed
}

// openNativeFileTransfer leases through the daemon, then builds the native client: a constructor
// refusal (bad endpoint path) closes the lease's control connection, and the policy's delivery
// timeout reaches the client, with the lease request carrying the caller's binding exactly.
func TestCovR2MainOpenNativeFileTransferClosesLeaseAndSetsDeliveryTimeout(t *testing.T) {
	expiry := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	target := func(endpoint string) *resolver.FileTransferTarget {
		return &resolver.FileTransferTarget{
			Endpoint:             endpoint,
			SourceMachineID:      "machine_source",
			DestinationMachineID: "machine_host",
			InitiatingUserID:     "user_1",
			Auth:                 resolver.AuthTarget{Token: "transfer-token", ResourceID: "access_1", ExpiresAt: expiry.Format(time.RFC3339)},
			Policy:               api.FileTransferPolicy{AutomaticMaxBatchBytes: api.AutomaticTransferLimit, DeliveryTimeoutSeconds: 7},
		}
	}

	t.Run("constructor refusal closes the lease", func(t *testing.T) {
		client, _, controlClosed := covR2MainFakeTransferDaemon(t)
		got, lease, err := openNativeFileTransfer(t.Context(), client, "machine_host", "environment_host", 1, target("https://machine.example.test/wrong"), "operation_1")
		if got != nil || lease != nil {
			t.Fatalf("client=%v lease=%v, want both nil when the constructor refuses", got, lease)
		}
		if err == nil || !strings.Contains(err.Error(), "endpoint path must be") {
			t.Fatalf("err=%v, want the native client endpoint-path refusal", err)
		}
		select {
		case <-controlClosed:
		case <-time.After(10 * time.Second):
			t.Fatal("the lease control connection stayed open after the constructor error: the lease was not closed")
		}
	})

	t.Run("valid endpoint sets the delivery timeout and lease binding", func(t *testing.T) {
		client, captured, _ := covR2MainFakeTransferDaemon(t)
		got, lease, err := openNativeFileTransfer(t.Context(), client, "machine_host", "environment_host", 1, target("https://machine.example.test/v1/file-transfers"), "operation_1")
		if err != nil {
			t.Fatalf("openNativeFileTransfer: %v", err)
		}
		if got == nil || lease == nil {
			t.Fatalf("client=%v lease=%v, want both built", got, lease)
		}
		defer lease.Close()
		if lease.Handle != "handle_test" {
			t.Fatalf("lease handle=%q, want the daemon's handle_test", lease.Handle)
		}
		if got.DeliveryTimeout != 7*time.Second {
			t.Fatalf("delivery timeout=%v, want the policy's 7s (the client default is 10 minutes)", got.DeliveryTimeout)
		}
		var request localapi.FileTransferRequest
		select {
		case request = <-captured:
		case <-time.After(10 * time.Second):
			t.Fatal("the daemon never saw a lease request")
		}
		if request.Schema != localapi.FileTransferSchemaV1 || request.MachineID != "machine_host" || request.EnvironmentID != "environment_host" ||
			request.MachineGeneration != 1 || request.OperationID != "operation_1" || request.Credential != "transfer-token" || request.AccessSessionID != "access_1" {
			t.Fatalf("lease request=%+v, want the caller's machine/environment/generation/operation/credential/access binding", request)
		}
		if !request.Deadline.Equal(expiry) {
			t.Fatalf("deadline=%v, want the auth expiry %v", request.Deadline, expiry)
		}
		if want := uint64(api.AutomaticTransferLimit) + 1<<20; request.MaximumBytes != want {
			t.Fatalf("maximum bytes=%d, want the policy bound plus framing room (%d)", request.MaximumBytes, want)
		}
	})
}
