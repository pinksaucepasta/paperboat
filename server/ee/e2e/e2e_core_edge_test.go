package e2e

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// The edge half of TestE2ECore: a self-hosted installation (relay/selfhost, the supervisor pbh runs) with the real
// paperboat-edge and paperboat-relay, claimed by the operator as a managed edge, so temporary tunnels, tunnels, sends and
// relayed native traffic go through it; certificates come from Pebble (Let’s Encrypt's test CA, validation off).

const e2ePebbleImage = "ghcr.io/letsencrypt/pebble:2.7.0"

// e2ePorts are the host ports of Pebble and the edge, each free when allocated (see freePort). The edge's public
// HTTPS and HTTP listeners stay on 443 and 80: production's names carry no port, and the server dials 443.
type e2ePorts struct{ acme, pebbleManagement, listen, tunnelTCP, tunnelQUIC, relayTCP, relayQUIC string }

func allocateE2EPorts(t *testing.T, host string, taken ...string) e2ePorts {
	used := map[string]bool{}
	for _, port := range taken {
		used[port] = true
	}
	next := func() string {
		for {
			port := freePort(t, host)
			if !used[port] {
				used[port] = true
				return port
			}
		}
	}
	return e2ePorts{acme: next(), pebbleManagement: next(), listen: strconv.Itoa(edgeports.Claim), tunnelTCP: next(), tunnelQUIC: next(), relayTCP: next(), relayQUIC: next()}
}

// buildEdge builds the edge and relay binaries and the installation supervisor (relay/selfhost TestE2ESelfhostNode).
func (e *e2eCore) buildEdge() error {
	bin := filepath.Join(e.work, "bin")
	for _, build := range [][]string{
		{"edge", "build", "-trimpath", "-o", filepath.Join(bin, "paperboat-edge"), "./cmd/paperboat-edge"},
		{"relay", "build", "-trimpath", "-o", filepath.Join(bin, "paperboat-relay"), "./cmd/paperboat-relay"},
		{"relay", "test", "-c", "-o", filepath.Join(e.work, "selfhost-node.test"), "./selfhost"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		cmd := exec.CommandContext(ctx, "go", build[1:]...)
		cmd.Dir, cmd.Env = filepath.Join(e.root, build[0]), append(os.Environ(), "CGO_ENABLED=0")
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			return fmt.Errorf("go %s in %s: %w: %s", build[1], build[0], err, lastBytes(string(out), 2000))
		}
	}
	if e.previous != "" {
		for _, name := range []string{"bin/paperboat-edge", "bin/paperboat-relay", "selfhost-node.test"} {
			if err := e.usePrevious(name, filepath.Base(name)); err != nil {
				return err
			}
		}
	}
	return nil
}

// startPebble runs Pebble with validation off and keeps its TLS root for the server's ACME client.
func (e *e2eCore) startPebble() error {
	if _, err := e.run(5*time.Minute, "docker", "run", "-d", "--name", e.pebble(), "-p", "127.0.0.1:"+e.ports.acme+":14000", "-p", "127.0.0.1:"+e.ports.pebbleManagement+":15000",
		"-e", "PEBBLE_VA_ALWAYS_VALID=1", "-e", "PEBBLE_VA_NOSLEEP=1", e2ePebbleImage); err != nil {
		return err
	}
	if _, err := e.run(time.Minute, "docker", "cp", e.pebble()+":/test/certs/pebble.minica.pem", filepath.Join(e.work, "pebble.pem")); err != nil {
		return err
	}
	client, err := e.clientTrusting(filepath.Join(e.work, "pebble.pem"), nil)
	if err != nil {
		return err
	}
	return waitFor(time.Minute, func() error { return getOK(client, e.acmeDirectory()) })
}

func (e *e2eCore) acmeDirectory() string { return "https://localhost:" + e.ports.acme + "/dir" }

func atoi(port string) int {
	n, _ := strconv.Atoi(port) // allocated by freePort: always a number
	return n
}

// startCAAResolver answers every DNS question with NXDOMAIN: no CAA record, so any issuer may issue.
func (e *e2eCore) startCAAResolver() error {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	server := &dns.Server{PacketConn: conn, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetRcode(r, dns.RcodeNameError)
		_ = w.WriteMsg(m)
	})}
	go func() { _ = server.ActivateAndServe() }()
	e.t.Cleanup(func() { _ = server.Shutdown() })
	e.caaResolver = conn.LocalAddr().String()
	return nil
}

// startEdge runs the installation supervisor; the first start writes claim.json, a restart serves the claimed edge.
func (e *e2eCore) startEdge() error {
	config, err := json.Marshal(map[string]any{
		"name": "e2e-edge", "endpoint_host": e.gateway, "listen": net.JoinHostPort(e.gateway, e.ports.listen),
		"components": []map[string]any{
			{"capability": "tunnel", "tcp_port": atoi(e.ports.tunnelTCP), "quic_port": atoi(e.ports.tunnelQUIC), "region": "e2e", "failure_domain": "e2e"},
			{"capability": "relay", "tcp_port": atoi(e.ports.relayTCP), "quic_port": atoi(e.ports.relayQUIC), "region": "e2e", "failure_domain": "e2e"},
		},
		"tunnel_domain": "public.example.test", "runtime_domain": "runtime.example.test",
		"browser_access": true, // pbh install's default: sign-ins and access keys
		"control_ca":     filepath.Join(e.work, "ca.pem"),
	})
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(e.work, "edge.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(filepath.Join(e.work, "selfhost-node.test"), "-test.run", "^TestE2ESelfhostNode$", "-test.v", "-test.timeout", "60m") // as long as TestE2ECore may (tools/ci-job.sh)
	cmd.Env = append(os.Environ(), "PAPERBOAT_E2E_SELFHOST_DIR="+filepath.Join(e.work, "edge"),
		"PAPERBOAT_E2E_SELFHOST_BINARIES="+filepath.Join(e.work, "bin"), "PAPERBOAT_E2E_SELFHOST_CONFIG="+string(config))
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	e.edge, e.edgeDone = cmd, done
	return nil
}

func (e *e2eCore) stopEdge() error {
	if e.edge == nil {
		return nil
	}
	_ = e.edge.Process.Signal(syscall.SIGTERM)
	defer func() { e.edge = nil }()
	select {
	case err := <-e.edgeDone:
		return err
	case <-time.After(60 * time.Second):
		_ = e.edge.Process.Kill()
		<-e.edgeDone // reap it: its exit releases the ports
		return errors.New("edge did not stop within 60 s of SIGTERM")
	}
}

// claimEdge adds the installation as an admin does (admin panel, Regions, Add node): with the token of an install line, which pbh sends with
// its address and code. It waits until both of its components report ready to the server.
func (e *e2eCore) claimEdge() error {
	var claim struct{ Code, Address string }
	if err := waitFor(time.Minute, func() error {
		raw, err := os.ReadFile(filepath.Join(e.work, "edge", "claim.json"))
		if err == nil {
			err = json.Unmarshal(raw, &claim)
		}
		return err
	}); err != nil {
		return err
	}
	if _, err := e.operator(http.MethodPost, "/v1/admin/regions/e2e/create", `{"revision":0,"display_name":"E2E"}`, "e2e"); err != nil {
		return err
	}
	raw, err := e.operator(http.MethodPost, "/v1/admin/selfhost/joins", `{"region":"e2e","node_id":"1","name":"e2e-edge"}`, "e2e")
	if err != nil {
		return err
	}
	var line struct{ Data struct{ Command string } }
	if err := json.Unmarshal(raw, &line); err != nil {
		return err
	}
	token := regexp.MustCompile(`PAPERBOAT_JOIN=(\S+)`).FindStringSubmatch(line.Data.Command)
	if token == nil {
		return errors.New("the install command carries no token")
	}
	body, _ := json.Marshal(map[string]string{"token": token[1], "address": claim.Address, "code": claim.Code})
	if _, err := e.operator(http.MethodPost, "/v1/selfhost/join", string(body), ""); err != nil {
		return err
	}
	return e.awaitEdgeReady()
}

func (e *e2eCore) awaitEdgeReady() error {
	return waitFor(2*time.Minute, func() error {
		raw, err := e.operator(http.MethodGet, "/v1/admin/selfhost/servers", "", "")
		if err != nil {
			return err
		}
		var out struct {
			Data struct {
				Items []struct{ Tunnels, Relay struct{ Ready bool } }
			}
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return err
		}
		if len(out.Data.Items) != 1 || !out.Data.Items[0].Tunnels.Ready || !out.Data.Items[0].Relay.Ready {
			return fmt.Errorf("the edge's node: %s", lastBytes(string(raw), 400))
		}
		return nil
	})
}

// edgeServesWithin bounds how long a restarted edge may take to complete a TLS handshake after it reports ready. It
// serves the certificates its previous process persisted (edge/internal/tlscert/persist.go) while the server
// stages the new epoch's, so a deploy is not a TLS outage (it was 18 to 109 s when certificates were memory-only,
// run 43078027365). The server's tunnel dispatch gives a handshake 10 s.
const edgeServesWithin = 5 * time.Second

// awaitEdgeServes waits until the edge completes a TLS handshake for a runtime name, which needs the platform
// wildcard certificate. "Ready" alone says the node reported in, not that it can serve. Tailscale's
// tstest/integration AwaitRunning gates on the data path the same way.
func (e *e2eCore) awaitEdgeServes() error {
	raw, err := os.ReadFile(filepath.Join(e.work, "pebble-roots.pem"))
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(raw)
	started := time.Now()
	err = waitFor(edgeServesWithin, func() error {
		dialer := &tls.Dialer{NetDialer: &net.Dialer{Timeout: time.Second}, Config: &tls.Config{RootCAs: roots, ServerName: "probe.runtime.example.test"}}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(e.gateway, "443"))
		if err == nil {
			_ = conn.Close()
		}
		return err
	})
	e.t.Logf("edge served a TLS handshake %s after it was ready (err=%v)", time.Since(started).Round(time.Millisecond), err)
	if err != nil {
		return fmt.Errorf("the restarted edge served no TLS within %s of being ready: %w", edgeServesWithin, err)
	}
	return nil
}

var restoredCertificates = regexp.MustCompile(`persisted certificates restored=(\d+)`)

// requireRestoredCertificates checks the restarted edge served from the files its previous process wrote, not from a
// fast redelivery by the server: the last restore line of the edge's log must count at least one certificate.
func (e *e2eCore) requireRestoredCertificates() error {
	raw, err := os.ReadFile(filepath.Join(e.work, "edge.log"))
	if err != nil {
		return err
	}
	matches := restoredCertificates.FindAllStringSubmatch(string(raw), -1)
	if len(matches) < 2 { // the first start restores nothing; the restart must have logged its own line
		return fmt.Errorf("the restarted edge logged no certificate restore (%d lines)", len(matches))
	}
	if last := matches[len(matches)-1][1]; last == "0" {
		return errors.New("the restarted edge restored no persisted certificate")
	}
	return nil
}

// operator calls the server as the seeded operator through the TLS front; a write confirms its target, as the
// operator console does (Operator-Target, Operator-Reason, Idempotency-Key).
func (e *e2eCore) operator(method, path, body, target string) ([]byte, error) {
	request, err := http.NewRequest(method, "https://"+e.host+":"+e.port+path, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.AddCookie(&http.Cookie{Name: "pb-operator-session", Value: e.who.Operator.Session})
	request.Header.Set("X-CSRF-Token", e.who.Operator.CSRF)
	request.Header.Set("Origin", e.serverURL()) // the admin panel's address (AdminOrigin)
	request.Header.Set("Content-Type", "application/json")
	if method != http.MethodGet {
		request.Header.Set("Operator-Target", target)
		request.Header.Set("Operator-Reason", "e2e-core")
		request.Header.Set("Idempotency-Key", "e2e-core-"+strings.NewReplacer(":", "-", ".", "-").Replace(target))
	}
	response, err := e.serverClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if response.StatusCode >= 300 {
		return raw, fmt.Errorf("%s %s: %s: %s", method, path, response.Status, lastBytes(string(raw), 400))
	}
	return raw, nil
}

// assertEdge is every path through the edge: a file send (the runtime route), a public temporary tunnel fetched through the
// edge's HTTPS listener from outside, another made permanent while it is fetched, and a public UDP tunnel.
func (e *e2eCore) assertEdge(phase string) {
	a, b := e.machines[0], e.machines[1]
	e.step(fmt.Sprintf("%s: send %s -> %s", phase, a, b), func() error {
		content := "send-ok " + phase
		file := "/home/pbt/e2e-" + strings.ReplaceAll(phase, " ", "-") + ".txt"
		if _, err := e.docker(a, "bash", "-c", fmt.Sprintf("printf %%s %q >%s", content, file)); err != nil {
			return err
		}
		if err := waitFor(90*time.Second, func() error { _, err := e.pb(a, "send", file, "--to", b); return err }); err != nil {
			return err
		}
		inbox, err := e.pb(b, "inbox", "path")
		if err != nil {
			return err
		}
		return waitFor(30*time.Second, func() error { _, err := e.docker(b, "grep", "-rqF", content, strings.TrimSpace(inbox)); return err })
	})
	e.step(fmt.Sprintf("%s: temporary tunnel of %s fetched through the edge", phase, b), func() error {
		return e.publication(phase, b, "tunnel", "8080", "--background", "--ttl", "30m", "--json")
	})
	e.step(fmt.Sprintf("%s: temporary tunnel of %s made permanent answers throughout", phase, b), func() error {
		return e.permanentLease(phase, b)
	})
	e.assertUDP(phase)
}

// permanentLease makes a live temporary tunnel permanent and fetches its link all along: every request is answered with the
// app's page while the tunnel takes over, and the tunnel has the same address.
func (e *e2eCore) permanentLease(phase, machine string) error {
	marker := "permanent-ok " + phase
	if err := e.serveMarker(machine, "8081", marker); err != nil {
		return err
	}
	out, err := e.createPublication(machine, []string{"tunnel", "8081", "--background", "--ttl", "30m", "--json"})
	if err != nil {
		return err
	}
	if err := e.fetchThroughEdge("tunnel", out, marker, false); err != nil {
		return err
	}
	var lease struct{ ID string }
	if err := json.Unmarshal([]byte(out), &lease); err != nil || lease.ID == "" {
		return fmt.Errorf("pb tunnel printed no id: %v: %s", err, lastBytes(out, 400))
	}
	host := publicHostname(out)
	client, err := e.clientTrusting(filepath.Join(e.work, "pebble-roots.pem"), func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(e.gateway, "443"))
	})
	if err != nil {
		return err
	}
	made := make(chan error, 1)
	go func() {
		out, err := e.pb(machine, "tunnel", "make-permanent", lease.ID, "--json")
		if err == nil && publicHostname(out) != host {
			err = fmt.Errorf("the tunnel is at %q, the temporary tunnel was at %q", publicHostname(out), host)
		}
		made <- err
	}()
	// 15 seconds after the change: the edges take the tunnel's route within that time.
	var after time.Time
	for requests := 1; after.IsZero() || time.Since(after) < 15*time.Second; requests++ {
		response, err := client.Get("https://" + host + "/")
		if err != nil {
			return fmt.Errorf("request %d: %w", requests, err)
		}
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		response.Body.Close()
		if response.StatusCode != http.StatusOK || !strings.Contains(string(raw), marker) {
			return fmt.Errorf("request %d while the temporary tunnel became a tunnel: %s: %s", requests, response.Status, lastBytes(string(raw), 200))
		}
		select {
		case err := <-made:
			if err != nil {
				return err
			}
			after = time.Now()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

// publication serves a marker over HTTP on port in machine, publishes it with pb <kind> and fetches it through
// the edge's public HTTPS listener with the name the server assigned.
func (e *e2eCore) publication(phase, machine, kind, port string, args ...string) error {
	return e.publish(phase, machine, kind, port, false, args...)
}

// publish is publication; gated (a --team publication) wants the edge's sign-in gate for the name (a redirect or
// 401/403, never the page), which proves the server routed the name to that machine's publication.
func (e *e2eCore) publish(phase, machine, kind, port string, gated bool, args ...string) error {
	marker := kind + "-ok " + phase
	if err := e.serveMarker(machine, port, marker); err != nil {
		return err
	}
	out, err := e.createPublication(machine, append([]string{kind, port}, args...))
	if err != nil {
		return err
	}
	return e.fetchThroughEdge(kind, out, marker, gated)
}

// routeNotReady matches pb's --json refusal of a create that never reached the machine because its route is not up:
// after an edge restart the machine's carrier takes a moment to attach to the new process
// (GetActiveHelperRouteForMachine), which awaitEdgeReady and awaitEdgeServes do not cover.
var routeNotReady = regexp.MustCompile(`"code":\s*"(machine_unavailable|machine_route_moving)"`)

// routeReturnsWithin bounds that wait.
const routeReturnsWithin = time.Minute

// createPublication runs the pb command that publishes, again while the machine's route is not up yet; each run is a
// new create with its own Idempotency-Key. Any other failure returns at once.
func (e *e2eCore) createPublication(machine string, args []string) (string, error) {
	var out string
	err := waitFor(routeReturnsWithin, func() error {
		var err error
		out, err = e.pb(machine, args...)
		if err == nil {
			return nil
		}
		if !routeNotReady.MatchString(out) {
			return backoffStop{err}
		}
		e.t.Logf("%s on %s: the route is not up yet, creating again: %v", args[0], machine, err)
		return err
	})
	return out, err
}

// serveMarker serves marker over HTTP on port in machine. It binds 127.0.0.1, the temporary tunnel's target: pb's own local-name listeners hold 127.100.0.x on the same port
// (another machine's temporary tunnel of that port), and a wildcard bind then fails with EADDRINUSE in the background.
func (e *e2eCore) serveMarker(machine, port, marker string) error {
	serve := fmt.Sprintf("mkdir -p /tmp/%[1]s && printf %%s %[2]q >/tmp/%[1]s/index.html && cd /tmp/%[1]s && (setsid python3 -m http.server %[1]s --bind 127.0.0.1 >/dev/null 2>&1 &)", port, marker)
	_, err := e.run(time.Minute, "docker", "exec", "-u", "pbt", e.ctr(machine), "bash", "-c", serve)
	return err
}

// fetchThroughEdge fetches the public name in pb's output through the edge's HTTPS listener.
func (e *e2eCore) fetchThroughEdge(kind, out, marker string, gated bool) error {
	hostname := publicHostname(out)
	if hostname == "" {
		return fmt.Errorf("pb %s printed no public URL: %s", kind, lastBytes(out, 400))
	}
	client, err := e.clientTrusting(filepath.Join(e.work, "pebble-roots.pem"), func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(e.gateway, "443"))
	})
	if err != nil {
		return err
	}
	if gated {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return waitFor(2*time.Minute, func() error {
		request, err := http.NewRequest(http.MethodGet, "https://"+hostname+"/", nil)
		if err != nil {
			return err
		}
		if gated { // only a page load is sent to sign in
			request.Header.Set("Sec-Fetch-Mode", "navigate")
			request.Header.Set("Sec-Fetch-Dest", "document")
		}
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		if gated {
			if s := response.StatusCode; strings.Contains(string(raw), marker) || !(s >= 300 && s < 400 || s == http.StatusUnauthorized || s == http.StatusForbidden) {
				return fmt.Errorf("GET https://%s/ without a sign-in: %s, want the sign-in gate: %s", hostname, response.Status, lastBytes(string(raw), 200))
			}
			return nil
		}
		if response.StatusCode != http.StatusOK || !strings.Contains(string(raw), marker) {
			return fmt.Errorf("GET https://%s/: %s: %s", hostname, response.Status, lastBytes(string(raw), 200))
		}
		return nil
	})
}

// publicHostname finds the first https URL (or bare hostname, as tunnel create prints) under the test domains in
// pb's JSON output.
func publicHostname(out string) string {
	for _, field := range strings.FieldsFunc(out, func(r rune) bool { return r == '"' || r == ' ' || r == '\n' }) {
		if host := strings.TrimPrefix(field, "https://"); strings.Contains(host, ".public.example.test") {
			return strings.TrimRight(strings.SplitN(host, "/", 2)[0], ",")
		}
	}
	return ""
}

// pebbleRoots saves the root Pebble issues leaf certificates under (it changes every Pebble start).
func (e *e2eCore) pebbleRoots() error {
	client, err := e.clientTrusting(filepath.Join(e.work, "pebble.pem"), nil)
	if err != nil {
		return err
	}
	response, err := client.Get("https://localhost:" + e.ports.pebbleManagement + "/roots/0")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("pebble roots: %s", response.Status)
	}
	if err := os.WriteFile(filepath.Join(e.work, "pebble-roots.pem"), raw, 0o600); err != nil {
		return err
	}
	// Trust both Pebble's API and issuance roots, plus the fixture's public ingress CA.
	var roots []byte
	for _, name := range []string{"pebble.pem", "pebble-roots.pem", "ca.pem"} {
		pem, err := os.ReadFile(filepath.Join(e.work, name))
		if err != nil {
			return err
		}
		roots = append(append(roots, pem...), '\n')
	}
	return os.WriteFile(filepath.Join(e.work, "server-roots.pem"), roots, 0o600)
}

// blockDirect drops traffic between every pair of machines, so native connections must go through the relay. All UDP but a
// name lookup and what goes to the relay, the edge and a published LAN: a direct path was still found over an address
// other than the machine's own one (2026-12-24: pb ping said direct with only those blocked).
func (e *e2eCore) blockDirect() error { return e.directRules("-I") }

// unblockDirect removes blockDirect's rules.
func (e *e2eCore) unblockDirect() error { return e.directRules("-D") }

func (e *e2eCore) directRules(action string) error {
	addresses := map[string]string{}
	for _, name := range e.machines {
		out, err := e.run(time.Minute, "docker", "inspect", "-f", "{{.NetworkSettings.Networks.bridge.IPAddress}}", e.ctr(name)) // Docker 29 dropped the top-level field
		if err != nil {
			return err
		}
		addresses[name] = strings.TrimSpace(out)
	}
	for _, machine := range e.machines {
		allowed := []string{"53", e.ports.relayQUIC, e.ports.tunnelQUIC, fmt.Sprintf("%d:%d", edgeports.NodeMin, edgeports.NodeMax)}
		rules := [][]string{{"ip6tables", action, "OUTPUT", "!", "-o", "lo", "-p", "udp", "-j", "DROP"}, {"iptables", action, "OUTPUT", "!", "-o", "lo", "-p", "udp", "-j", "DROP"}}
		for _, port := range allowed { // inserted later, so before the drop
			rules = append(rules, []string{"iptables", action, "OUTPUT", "-p", "udp", "--dport", port, "-j", "ACCEPT"})
		}
		// The publisher's own LAN stays: no other machine has a way there, so it is no direct path.
		rules = append(rules, []string{"iptables", action, "OUTPUT", "-p", "udp", "-d", lanSubnet, "-j", "ACCEPT"})
		for _, rule := range rules {
			if _, err := e.docker(machine, rule...); err != nil {
				return err
			}
		}
		for _, other := range e.machines {
			if other == machine {
				continue
			}
			if _, err := e.docker(machine, "iptables", action, "OUTPUT", "-d", addresses[other], "-j", "DROP"); err != nil {
				return err
			}
		}
	}
	return nil
}

// clientTrusting is an HTTPS client that trusts only the roots in pemFile, optionally dialing through dial.
func (e *e2eCore) clientTrusting(pemFile string, dial func(context.Context, string, string) (net.Conn, error)) (*http.Client, error) {
	raw, err := os.ReadFile(pemFile)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(raw) {
		return nil, fmt.Errorf("%s holds no certificate", pemFile)
	}
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}, DialContext: dial}}, nil
}

func getOK(client *http.Client, url string) error {
	response, err := client.Get(url)
	if err != nil {
		return err
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, response.Status)
	}
	return nil
}
