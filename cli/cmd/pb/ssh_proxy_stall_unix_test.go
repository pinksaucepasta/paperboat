//go:build !windows

package main

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

type stallTestConn struct{ net.Conn }

func (stallTestConn) Resize(uint16, uint16) error { return nil }
func (stallTestConn) Wait() (int, error)          { return 0, nil }

// stallingLocalAPI serves peer-stream requests on a Unix socket. The first answered request number is answerFrom;
// every request before it is read and then left without any reply, as the daemon did while a stalled native runtime
// rebuild held the open (G-13).
func stallingLocalAPI(t *testing.T, answerFrom int64) (*localapi.Client, *atomic.Int64) {
	t.Helper()
	dir, err := os.MkdirTemp("", "pbssh")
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
	var requests atomic.Int64
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = connection.Close() })
			go func() {
				request, err := http.ReadRequest(bufio.NewReader(connection))
				if err != nil || request.URL.Path != "/v1/peer-streams" {
					return
				}
				if requests.Add(1) < answerFrom || answerFrom == 0 {
					return // accepted, never answered
				}
				_, _ = connection.Write([]byte("HTTP/1.1 200 OK\r\nX-Paperboat-Protocol: " + localapi.ProtocolV1 + "\r\nConnection: close\r\n\r\n"))
			}()
		}
	}()
	client, err := localapi.NewClient(socket, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return client, &requests
}

func stallTestBudget(t *testing.T, budget time.Duration) {
	previous := sshConnectBudget
	sshConnectBudget = budget
	t.Cleanup(func() { sshConnectBudget = previous })
}

func sshStallTestDial(client *localapi.Client) func(context.Context) (tunnel.Conn, error) {
	return func(ctx context.Context) (tunnel.Conn, error) {
		request := localapi.PeerStreamRequest{Workspace: "personal", Schema: localapi.PeerStreamSchemaV1, MachineID: "machine_1", EnvironmentID: "environment_1", MachineGeneration: 1, Consumer: "ssh", OperationID: "operation_1", Credential: "credential", Deadline: time.Now().Add(time.Minute), MaximumBytes: 1024}
		connection, err := client.OpenPeerStream(ctx, request)
		if err != nil {
			return nil, err
		}
		return stallTestConn{connection}, nil
	}
}

// A first stream open that the local service accepts and never answers is abandoned at half the connection deadline
// and redialed: the SSH connection is made inside the one deadline instead of failing.
func TestSSHProxyRedialsAStalledStreamOpenAndConnects(t *testing.T) {
	stallTestBudget(t, 1200*time.Millisecond)
	client, requests := stallingLocalAPI(t, 2)
	setupCtx, cancel := context.WithTimeout(t.Context(), sshConnectBudget)
	defer cancel()
	started := time.Now()
	connection, err := openSSHStream(setupCtx, sshStallTestDial(client))
	if err != nil {
		t.Fatalf("stalled first open was not redialed: %v", err)
	}
	_ = connection.Close()
	if got := requests.Load(); got != 2 {
		t.Fatalf("stream requests = %d, want the stalled one and one redial", got)
	}
	// Restored tight bound from 5de27f71b6 (took > 2s failed): with the merged single budget the deadline
	// check below is the tighter one, and the 2s bound keeps a future budget widening from loosening it.
	if took := time.Since(started); took >= sshConnectBudget || took > 2*time.Second {
		t.Fatalf("connected after %s, want inside the %s connection deadline and about one attempt bound", took, sshConnectBudget)
	}
}

// A local service that never answers any open ends with pb's named step inside the setup budget, not OpenSSH's
// "timed out during banner exchange".
func TestSSHProxyNamesOpenStreamWhenTheLocalServiceNeverAnswers(t *testing.T) {
	stallTestBudget(t, 1500*time.Millisecond)
	client, requests := stallingLocalAPI(t, 0)
	setupCtx, cancel := context.WithTimeout(t.Context(), sshConnectBudget)
	defer cancel()
	started := time.Now()
	_, err := openSSHStream(setupCtx, sshStallTestDial(client))
	err = sshSetupStepError(setupCtx, t.Context(), "dev.pb", "open stream", err)
	took := time.Since(started)
	if err == nil || !strings.Contains(err.Error(), "(step: open stream)") {
		t.Fatalf("err = %v, want the named open stream step", err)
	}
	var dial *sshDialError
	if !errors.As(err, &dial) {
		t.Fatalf("err = %T, want *sshDialError", err)
	}
	if took > sshConnectBudget+time.Second {
		t.Fatalf("failed after %s, want within the %s connection deadline", took, sshConnectBudget)
	}
	if got := requests.Load(); got < 2 {
		t.Fatalf("stream requests = %d, want stalled attempts to be redialed", got)
	}
}
