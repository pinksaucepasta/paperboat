package daemoncmd

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/cli/internal/testcert"
)

// The names of an offline machine answer over HTTPS that it is offline, instead of a broken handshake, also when no other
// machine is routed; a name nobody has still gets no certificate.
func TestCoordinatorSaysAMachineIsOffline(t *testing.T) {
	shorttemp.LocalRoot(t)
	ca, err := testcert.New()
	if err != nil {
		t.Fatal(err)
	}
	names := &coordinatorNameClient{domain: testBrowserDomain}
	lan := lanroute.NewRouter(nil)
	lan.SetRefused(map[string]string{"attic." + testBrowserDomain: "attic"}, nil, nil)
	lan.SetOfflinePorts(map[string]string{"wiki." + testBrowserDomain: "attic"})
	c, err := NewCoordinator(CoordinatorConfig{NameClient: names, LAN: lan, DialMachine: func(context.Context, string, int) (net.Conn, error) {
		return nil, errors.New("an offline name dialed a machine")
	}, IssueCertificate: func(_ context.Context, name, _ string, _ int) (tls.Certificate, error) {
		if !names.aliasesReplaced.Load() {
			return tls.Certificate{}, errors.New("certificate for a name the guard does not know yet")
		}
		_, above, _ := strings.Cut(name, ".")
		cert, key, err := ca.IssueCertificate([]string{name, "*." + name, "*." + above}) // as the guard: one for all names of a machine or device
		if err != nil {
			return tls.Certificate{}, err
		}
		return tls.X509KeyPair(cert, key)
	}})
	if err != nil {
		t.Fatal(err)
	}
	c.ctx = t.Context()
	defer c.Stop()
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca.CertPEM())
	get := func(host string) (int, string, error) {
		transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: host, MinVersion: tls.VersionTLS12}}
		defer transport.CloseIdleConnections()
		request, _ := http.NewRequest(http.MethodGet, "https://"+names.addresses[443]+"/", nil)
		request.Host = host
		response, err := (&http.Client{Transport: transport}).Do(request)
		if err != nil {
			return 0, "", err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		return response.StatusCode, string(body), err
	}
	laptop := []*daemonrpc.PeerUpdate{{PeerId: "first", Alias: "laptop", AssignedIp: "127.100.1.4", Approved: true, Online: true, ExportedPorts: []int32{6767}}}
	for _, peers := range [][]*daemonrpc.PeerUpdate{nil, laptop} {
		if err := c.replaceGuardedRoutes(t.Context(), peers); err != nil {
			t.Fatal(err)
		}
		for _, label := range []string{"attic", "8000.attic", "notes.attic", "17000.nas.attic", "notes.pc.attic", "wiki"} {
			if status, body, err := get(label + "." + testBrowserDomain); err != nil || status != http.StatusServiceUnavailable || !strings.Contains(body, "attic is offline") {
				t.Errorf("%s with %d other machines: %d %v\n%s", label, len(peers), status, err, body)
			}
		}
		if _, _, err := get("nobody." + testBrowserDomain); err == nil {
			t.Error("a name nobody has got a certificate")
		}
	}
	// A guard that refuses an offline name keeps the names of the machine that is online.
	refusing := &offlineRefusingClient{coordinatorNameClient: names}
	if err := c.replaceAliases(t.Context(), refusing, map[string]string{"6767.laptop." + testBrowserDomain: splitdns.BrowserGatewayHostname, "443.attic." + testBrowserDomain: splitdns.BrowserGatewayHostname}); err != nil || len(refusing.kept) != 1 {
		t.Errorf("one refused offline name: %v, kept %v", err, refusing.kept)
	}
	lan.SetRefused(nil, nil, nil)
	lan.SetOfflinePorts(nil)
	if err := c.replaceGuardedRoutes(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if c.webRoutes[splitdns.BrowserGatewayHostname].proxy != nil {
		t.Error("the gateway stays without anything to say")
	}
}

type offlineRefusingClient struct {
	*coordinatorNameClient
	kept map[string]string
}

func (c *offlineRefusingClient) ReplaceAliases(_ context.Context, aliases map[string]string) error {
	for name := range aliases {
		if strings.Contains(name, "attic") {
			return errors.New("browser alias belongs to another connection")
		}
	}
	c.kept = aliases
	return nil
}
