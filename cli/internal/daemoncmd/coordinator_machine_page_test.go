package daemoncmd

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/pinksaucepasta/paperboat/cli/internal/testcert"
)

type noPathDial struct{}

func (noPathDial) Error() string           { return "no path" }
func (noPathDial) DiagnosticReach() string { return "no_path" }

// The laptop's machine page checks its machine through the coordinator's own DialMachine, the one its ports use,
// and still lists the ports when that fails.
func TestCoordinatorMachinePageChecksTheMachineOverItsDialer(t *testing.T) {
	shorttemp.LocalRoot(t)
	ca, err := testcert.New()
	if err != nil {
		t.Fatal(err)
	}
	names := &coordinatorNameClient{}
	dialed := make(chan string, 1)
	var dialErr error
	coordinator, err := NewCoordinator(CoordinatorConfig{
		NameClient: names, IssueCertificate: func(_ context.Context, hostname, _ string, _ int) (tls.Certificate, error) {
			certPEM, keyPEM, issueErr := ca.IssueCertificate([]string{hostname})
			if issueErr != nil {
				return tls.Certificate{}, issueErr
			}
			return tls.X509KeyPair(certPEM, keyPEM)
		},
		DialMachine: func(_ context.Context, machineID string, port int) (net.Conn, error) {
			dialed <- machineID + ":" + strconv.Itoa(port)
			if dialErr != nil {
				return nil, dialErr
			}
			client, server := net.Pipe()
			_ = server.Close()
			return client, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	coordinator.ctx = t.Context()
	peer := &daemonrpc.PeerUpdate{PeerId: "peer", Alias: "studio", AssignedIp: "127.100.1.22", Approved: true, Online: true, ExportedPorts: []int32{3000}}
	if err := coordinator.replaceGuardedRoutes(t.Context(), []*daemonrpc.PeerUpdate{peer}); err != nil {
		t.Fatal(err)
	}
	names.mu.Lock()
	address := names.addresses[443]
	names.mu.Unlock()
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca.CertPEM())
	host := strings.TrimPrefix(testBrowserHostname(t, "studio", 3000), "3000.")
	machinePage := func(query string) string {
		transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: host, MinVersion: tls.VersionTLS12}}
		defer transport.CloseIdleConnections()
		req, _ := http.NewRequest(http.MethodGet, "https://"+address+"/"+query, nil)
		req.Host = host
		response, err := (&http.Client{Transport: transport}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, _ := io.ReadAll(response.Body)
		return string(body)
	}
	if body := machinePage(""); <-dialed != "peer:3000" || !strings.Contains(body, "Connected.") {
		t.Fatalf("a reachable machine's page:\n%s", body)
	}
	dialErr = noPathDial{}
	body := machinePage("?retry=1")
	<-dialed
	for _, want := range []string{"Can't reach studio right now", "There is no direct or relay path", "Retry", "Port 3000"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q:\n%s", want, body)
		}
	}
	coordinator.resetNameGenerationLocked(coordinator.ctx)
}
