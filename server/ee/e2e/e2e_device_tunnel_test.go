package e2e

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// e2eOwnDomain is a verified domain of the owner's personal workspace (seedE2EAccounts).
const e2eOwnDomain = "home.example.test"

// echoNames answers over HTTPS with the Host header and the TLS server name it was asked for.
const echoNames = `import http.server,ssl
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body=(self.headers["Host"]+" "+str(getattr(self.connection,"name",None))).encode()
        self.send_response(200); self.send_header("Content-Length",str(len(body))); self.end_headers(); self.wfile.write(body)
def named(sock,name,_): sock.name=name
c=ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); c.load_cert_chain("/tmp/echo.pem"); c.sni_callback=named
s=http.server.ThreadingHTTPServer(("",443),H); s.socket=c.wrap_socket(s.socket,server_side=True,do_handshake_on_connect=False); s.serve_forever()
`

// TestE2EDeviceTunnel is a reverse proxy at home behind Paperboat, as with a Cloudflare tunnel: a device without pb, with a
// certificate it made itself, published by a machine as "home". One tunnel sends *.domain and the domain itself to it, once;
// every name under them then reaches it with its own Host and TLS server name, with a certificate visitors trust.
func TestE2EDeviceTunnel(t *testing.T) {
	const user, publisher = "e2e-a", "e2e-b"
	e := startE2E(t, []string{user, publisher})
	owner := &mxAuth{session: e2eSession, csrf: e2eCSRF}
	e.startLAN(user, publisher, map[string]string{"e2e-nas": lanNAS, "e2e-print": lanPrint})

	var pin string
	e.step("the device answers over HTTPS with a certificate it made itself", func() error {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return err
		}
		template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "device"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
		der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
		if err != nil {
			return err
		}
		private, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return err
		}
		pin = fmt.Sprintf("sha256:%x", sha256.Sum256(der))
		both := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})) + string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
		if _, err := e.run(time.Minute, "docker", "exec", "-u", "root", "-e", "PEM="+both, "-e", "ECHO="+echoNames, e.ctr("e2e-nas"), "bash", "-c",
			`printf %s "$PEM" >/tmp/echo.pem && printf %s "$ECHO" >/tmp/echo.py && (setsid python3 /tmp/echo.py >/tmp/echo.log 2>&1 &)`); err != nil {
			return err
		}
		return waitFor(30*time.Second, func() error {
			_, err := e.docker(publisher, "curl", "-fsSk", "-m", "5", "https://"+lanNAS+"/")
			return err
		})
	})
	var home struct{ ID string }
	e.step("publish it as home", func() error {
		return waitFor(90*time.Second, func() error { return e.pbJSON(&home, user, "service", "publish", publisher, lanNAS, "--name", "home") })
	})

	// call is the console's request; it wants a 2xx and returns the id of what it made.
	call := func(path string, body map[string]any) (string, error) {
		raw, err := json.Marshal(body)
		if err != nil {
			return "", err
		}
		var id string
		err = waitFor(routeReturnsWithin, func() error {
			status, data, code, message, err := e.consoleJSON(owner, http.MethodPost, path, raw)
			if err != nil {
				return err
			}
			if code == "machine_offline" || code == "machine_unavailable" {
				return fmt.Errorf("%s: %s", code, message)
			}
			if status >= 300 {
				return backoffStop{fmt.Errorf("POST %s: status %d %s: %s", path, status, code, message)}
			}
			if id, _ = data["resource_id"].(string); id == "" {
				id, _ = data["id"].(string)
			}
			return nil
		})
		return id, err
	}
	service := map[string]any{"id": home.ID, "port": 443}
	var tunnel string
	e.step("create a tunnel to home:443 from the console", func() error {
		var listed struct {
			Machines []struct{ ID, Alias string }
		}
		if err := e.pbJSON(&listed, user, "machine", "list"); err != nil {
			return err
		}
		for _, machine := range listed.Machines {
			if machine.Alias != publisher {
				continue
			}
			var err error
			tunnel, err = call("/v1/machines/"+machine.ID+"/tunnels", map[string]any{"workspace": "personal", "name": "home", "access_mode": "public",
				"service": service, "origin": map[string]any{"scheme": "https"}})
			return err
		}
		return fmt.Errorf("%s is not listed", publisher)
	})
	origin := map[string]any{"scheme": "https", "address": "", "service": service, "preserve_host": true, "tls": map[string]any{"verification": "pinned", "pin": pin}}
	for name, match := range map[string]map[string]any{
		"wildcard": {"type": "one_label_wildcard", "hostname": "*." + e2eOwnDomain, "wildcard_labels": 1},
		"apex":     {"type": "exact", "hostname": e2eOwnDomain},
		"ours":     {"type": "managed_exact", "hostname": "e2e-jellyfin.public.example.test"},
	} {
		e.step("add the hostname "+match["hostname"].(string), func() error {
			route, err := call("/v1/tunnels/"+tunnel+"/routes", map[string]any{"name": name, "protocol": "http", "host_match": match, "path_prefix": nil, "origin": origin})
			if err != nil || name == "ours" {
				return err
			}
			_, err = call("/v1/tunnels/"+tunnel+"/domains", map[string]any{"hostname": match["hostname"], "route_id": route})
			return err
		})
	}

	client, err := e.clientTrusting(filepath.Join(e.work, "pebble-roots.pem"), func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(e.gateway, "443"))
	})
	if err != nil {
		t.Fatal(err)
	}
	// The last one was named nowhere before it is opened: an app added to the proxy later.
	for _, host := range []string{"coolify." + e2eOwnDomain, e2eOwnDomain, "e2e-jellyfin.public.example.test", "later." + e2eOwnDomain} {
		e.step("open https://"+host, func() error {
			return waitFor(3*time.Minute, func() error {
				response, err := client.Get("https://" + host + "/")
				if err != nil {
					return err
				}
				defer response.Body.Close()
				raw, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
				if want := host + " " + host; response.StatusCode != http.StatusOK || string(raw) != want {
					return fmt.Errorf("%s: %q, want the device to hear %q", response.Status, lastBytes(string(raw), 200), want)
				}
				return nil
			})
		})
	}
	e.step("the tunnel is said to lead to home:443, never to the device's address", func() error {
		_, data, _, _, err := e.consoleJSON(owner, http.MethodGet, "/v1/tunnels/"+tunnel+"/routes", nil)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(data)
		if err != nil || strings.Contains(string(raw), lanNAS) || strings.Count(string(raw), `"address":"home:443"`) != 4 {
			return fmt.Errorf("routes: %s, %v", lastBytes(string(raw), 1500), err)
		}
		return nil
	})
}
